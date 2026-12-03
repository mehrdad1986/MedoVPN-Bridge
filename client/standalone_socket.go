package main

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Standalone mode has no Apps Script dependency. Keep the upgrade and both
// byte streams on the same fronted TLS socket, including negotiated extensions.
func (p *proxyApp) openStandaloneSocket(r *http.Request, target string) (net.Conn, *bufio.Reader, http.Header, error) {
	if err := validateSocketHandshake(r); err != nil {
		return nil, nil, nil, err
	}
	if p.engine == nil || p.engine.isBlackout() {
		return nil, nil, nil, errors.New("standalone sockets require an unrestricted fronting connection")
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return nil, nil, nil, errors.New("standalone sockets require an HTTPS destination on port 443")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if p.baseCtx != nil {
		stop := context.AfterFunc(p.baseCtx, cancel)
		defer stop()
	}
	front := p.engine.frontFor(u.Hostname())
	conn, err := p.engine.dialFront(ctx, &front, u.Hostname(), u.Hostname(), "http/1.1")
	if err != nil {
		return nil, nil, nil, err
	}
	stopContext := context.AfterFunc(ctx, func() { conn.Close() })
	defer stopContext()
	ok := false
	defer func() {
		if !ok {
			conn.Close()
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	request := r.Clone(ctx)
	request.URL = u
	request.RequestURI = ""
	request.Host = u.Host
	request.Header = r.Header.Clone()
	request.Header.Del("Proxy-Authorization")
	request.Header.Del("Proxy-Connection")
	request.Body = nil
	request.ContentLength = 0
	if err := request.Write(conn); err != nil {
		return nil, nil, nil, err
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, request)
	if err != nil {
		return nil, nil, nil, err
	}
	sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	if response.StatusCode != 101 || !connectionTokens(response.Header)["upgrade"] || !strings.EqualFold(response.Header.Get("Upgrade"), "websocket") || response.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]) {
		return nil, nil, nil, fmt.Errorf("standalone WebSocket handshake rejected (HTTP %d)", response.StatusCode)
	}
	if protocol := response.Header.Get("Sec-WebSocket-Protocol"); protocol != "" {
		// Share the relay handshake's offered-protocol validation before
		// committing an upstream 101 to the browser.
		if err := socketHandshake(io.Discard, r, protocol); err != nil {
			return nil, nil, nil, err
		}
	}
	response.Header.Del("Alt-Svc")
	response.Header.Del("Content-Length")
	_ = conn.SetDeadline(time.Time{})
	ok = true
	return conn, reader, response.Header, nil
}

func writeStandaloneUpgrade(w io.Writer, headers http.Header) error {
	if _, err := io.WriteString(w, "HTTP/1.1 101 Switching Protocols\r\n"); err != nil {
		return err
	}
	if err := headers.Write(w); err != nil {
		return err
	}
	_, err := io.WriteString(w, "\r\n")
	return err
}

func (p *proxyApp) standaloneSocketHTTP(w http.ResponseWriter, r *http.Request, target string) {
	upstream, reader, headers, err := p.openStandaloneSocket(r, target)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	defer upstream.Close()
	h, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "HTTP hijacking unavailable", 500)
		return
	}
	conn, rw, err := h.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	if !p.trackConnection(conn) {
		return
	}
	defer p.untrackConnection(conn)
	if writeStandaloneUpgrade(rw.Writer, headers) != nil || rw.Flush() != nil {
		return
	}
	p.bridgeStandaloneSocket(conn, rw.Reader, upstream, reader)
}

func (p *proxyApp) standaloneSocketTunnel(conn net.Conn, browserReader *bufio.Reader, r *http.Request, target string) {
	upstream, reader, headers, err := p.openStandaloneSocket(r, target)
	if err != nil {
		_ = writeErrorResponse(conn, 502, err.Error())
		return
	}
	defer upstream.Close()
	if writeStandaloneUpgrade(conn, headers) != nil {
		return
	}
	p.bridgeStandaloneSocket(conn, browserReader, upstream, reader)
}

func (p *proxyApp) bridgeStandaloneSocket(browser net.Conn, browserReader *bufio.Reader, upstream net.Conn, upstreamReader *bufio.Reader) {
	base := p.baseCtx
	if base == nil {
		base = context.Background()
	}
	stop := context.AfterFunc(base, func() { browser.Close(); upstream.Close() })
	defer stop()
	done := make(chan struct{})
	go func() { defer close(done); _, _ = io.Copy(upstream, browserReader); upstream.Close(); browser.Close() }()
	_, _ = io.Copy(browser, upstreamReader)
	browser.Close()
	upstream.Close()
	<-done
}
