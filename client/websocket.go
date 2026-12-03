package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const maxSocketMessage = 1 << 20

type socketEnvelope struct {
	Key      string            `json:"k"`
	URL      string            `json:"u"`
	Action   string            `json:"a"`
	Headers  map[string]string `json:"h,omitempty"`
	Session  string            `json:"sid,omitempty"`
	Ack      int64             `json:"ack,omitempty"`
	Sequence int64             `json:"seq,omitempty"`
	Data     string            `json:"data,omitempty"`
	Type     string            `json:"type,omitempty"`
}
type socketEvent struct {
	Sequence int64  `json:"seq"`
	Type     string `json:"type"`
	Data     string `json:"data"`
}
type socketReply struct {
	Session  string        `json:"sid"`
	Protocol string        `json:"protocol"`
	Events   []socketEvent `json:"events"`
	Closed   bool          `json:"closed"`
	Code     int           `json:"code"`
	Error    string        `json:"error"`
}

func (p *proxyApp) socketCall(ctx context.Context, input socketEnvelope) (socketReply, error) {
	var reply socketReply
	ctx, cancel := p.requestContext(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return reply, err
	}
	input.Key = p.key
	body, err := json.Marshal(input)
	if err != nil {
		return reply, err
	}
	r, err := http.NewRequestWithContext(ctx, "POST", p.scriptURL, bytes.NewReader(body))
	if err != nil {
		return reply, err
	}
	r.Header.Set("Content-Type", "application/json")
	resp, err := p.http.Do(r)
	if err != nil {
		return reply, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return reply, fmt.Errorf("Apps Script WebSocket request returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 3<<20))
	if err != nil {
		return reply, err
	}
	var envelope relayResponse
	if json.Unmarshal(data, &envelope) != nil {
		return reply, fmt.Errorf("WebSocket relay returned non-JSON HTTP %d", resp.StatusCode)
	}
	if envelope.Error != "" {
		return reply, errors.New(envelope.Error)
	}
	if envelope.Status < 200 || envelope.Status >= 300 {
		return reply, fmt.Errorf("Worker WebSocket action returned HTTP %d", envelope.Status)
	}
	decoded, err := base64.StdEncoding.DecodeString(envelope.Body)
	if err != nil {
		return reply, err
	}
	if err = json.Unmarshal(decoded, &reply); err != nil {
		return reply, errors.New("Worker lacks the WebSocket polling protocol; deploy the updated Worker with WS_SESSIONS binding")
	}
	if reply.Error != "" {
		return reply, errors.New(reply.Error)
	}
	p.usage.record("worker")
	return reply, nil
}
func validateSocketHandshake(r *http.Request) error {
	if r.Method != "GET" || !connectionTokens(r.Header)["upgrade"] || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || r.Header.Get("Sec-WebSocket-Version") != "13" {
		return errors.New("expected an RFC6455 WebSocket version 13 GET")
	}
	key, err := base64.StdEncoding.DecodeString(r.Header.Get("Sec-WebSocket-Key"))
	if err != nil || len(key) != 16 {
		return errors.New("invalid WebSocket key")
	}
	return nil
}
func (p *proxyApp) openSocket(r *http.Request, target string) (socketReply, error) {
	if err := validateSocketHandshake(r); err != nil {
		return socketReply{}, err
	}
	headers := map[string]string{}
	hdr := r.Header.Clone()
	stripHopByHop(hdr)
	for name, values := range hdr {
		lower := strings.ToLower(name)
		if hopByHop[lower] || strings.HasPrefix(lower, "sec-websocket-") || lower == "host" {
			continue
		}
		separator := ", "
		if lower == "cookie" {
			separator = "; "
		}
		headers[name] = strings.Join(values, separator)
	}
	if v := hdr.Get("Sec-WebSocket-Protocol"); v != "" {
		headers["Sec-WebSocket-Protocol"] = v
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	reply, err := p.socketCall(ctx, socketEnvelope{URL: target, Action: "ws-open", Headers: headers})
	if err == nil && reply.Session == "" {
		return reply, errors.New("Worker did not create a WebSocket session; deploy code.gs and worker.js version 4")
	}
	return reply, err
}
func socketHandshake(w io.Writer, r *http.Request, protocol string) error {
	sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	line := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + base64.StdEncoding.EncodeToString(sum[:]) + "\r\n"
	if protocol != "" {
		allowed := false
		for _, offered := range strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
			if strings.TrimSpace(offered) == protocol {
				allowed = true
			}
		}
		if !allowed || strings.ContainsAny(protocol, "\r\n") {
			return errors.New("upstream selected an unoffered WebSocket subprotocol")
		}
		line += "Sec-WebSocket-Protocol: " + protocol + "\r\n"
	}
	_, err := io.WriteString(w, line+"\r\n")
	return err
}
func (p *proxyApp) handleSocketHTTP(w http.ResponseWriter, r *http.Request, target string) {
	if p.standalone {
		p.standaloneSocketHTTP(w, r, target)
		return
	}
	reply, err := p.openSocket(r, target)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	handedOff := false
	defer func() {
		if !handedOff {
			p.closeSocketSession(target, reply.Session, 0)
		}
	}()
	h, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "HTTP hijacking unavailable", 500)
		return
	}
	conn, rw, err := h.Hijack()
	if err != nil {
		return
	}
	if !p.trackConnection(conn) {
		conn.Close()
		return
	}
	defer p.untrackConnection(conn)
	defer conn.Close()
	if err = socketHandshake(rw.Writer, r, reply.Protocol); err != nil {
		return
	}
	if rw.Flush() != nil {
		return
	}
	handedOff = true
	p.socketLoop(conn, rw.Reader, r, target, reply)
}
func (p *proxyApp) serveSocketTunnel(conn net.Conn, reader *bufio.Reader, r *http.Request, target string) {
	if p.standalone {
		p.standaloneSocketTunnel(conn, reader, r, target)
		return
	}
	reply, err := p.openSocket(r, target)
	if err != nil {
		_ = writeErrorResponse(conn, 502, err.Error())
		return
	}
	if socketHandshake(conn, r, reply.Protocol) != nil {
		p.closeSocketSession(target, reply.Session, 0)
		return
	}
	p.socketLoop(conn, reader, r, target, reply)
}
func readSocketFrame(r io.Reader) (byte, bool, []byte, error) {
	var head [2]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, false, nil, err
	}
	fin := head[0]&0x80 != 0
	opcode := head[0] & 15
	if opcode != 0 && opcode != 1 && opcode != 2 && opcode != 8 && opcode != 9 && opcode != 10 {
		return 0, false, nil, errors.New("reserved WebSocket opcode")
	}
	if head[0]&0x70 != 0 || head[1]&0x80 == 0 {
		return 0, false, nil, errors.New("invalid or unmasked browser WebSocket frame")
	}
	length := uint64(head[1] & 127)
	if length == 126 {
		var b [2]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, false, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(b[:]))
		if length < 126 {
			return 0, false, nil, errors.New("noncanonical WebSocket length")
		}
	} else if length == 127 {
		var b [8]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, false, nil, err
		}
		length = binary.BigEndian.Uint64(b[:])
		if length < 65536 {
			return 0, false, nil, errors.New("noncanonical WebSocket length")
		}
	}
	if length > maxSocketMessage || (opcode >= 8 && (!fin || length > 125)) {
		return 0, false, nil, errors.New("WebSocket frame exceeds relay limit")
	}
	var mask [4]byte
	if _, err := io.ReadFull(r, mask[:]); err != nil {
		return 0, false, nil, err
	}
	data := make([]byte, int(length))
	if _, err := io.ReadFull(r, data); err != nil {
		return 0, false, nil, err
	}
	for i := range data {
		data[i] ^= mask[i%4]
	}
	return opcode, fin, data, nil
}
func writeSocketFrame(w io.Writer, opcode byte, data []byte) error {
	head := []byte{0x80 | opcode}
	n := len(data)
	if n < 126 {
		head = append(head, byte(n))
	} else if n <= 65535 {
		head = append(head, 126, byte(n>>8), byte(n))
	} else {
		head = append(head, 127, 0, 0, 0, 0, byte(uint64(n)>>24), byte(uint64(n)>>16), byte(uint64(n)>>8), byte(n))
	}
	if _, err := w.Write(head); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}
func (p *proxyApp) socketLoop(conn net.Conn, reader *bufio.Reader, r *http.Request, target string, opened socketReply) {
	base := p.baseCtx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	defer cancel()
	defer conn.Close()
	stopWatch := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopWatch()
	var writeMu sync.Mutex
	write := func(opcode byte, data []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
		return writeSocketFrame(conn, opcode, data)
	}
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		if socketHeartbeat(ctx, 45*time.Second, write) != nil {
			cancel()
		}
	}()
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		defer cancel()
		var fragment []byte
		var fragmentType byte
		var sequence int64
		for {
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Minute))
			op, fin, data, err := readSocketFrame(reader)
			if err != nil {
				return
			}
			p.lastBrowserSeen.Store(time.Now().UnixMilli())
			switch op {
			case 8:
				if !validSocketClose(data) {
					_ = write(8, []byte{3, 234})
					return
				}
				_ = write(8, data)
				return
			case 9:
				if write(10, data) != nil {
					return
				}
				continue
			case 10:
				continue
			case 1, 2:
				if fragmentType != 0 {
					return
				}
				if !fin {
					fragmentType = op
					fragment = append(fragment, data...)
					continue
				}
			case 0:
				if fragmentType == 0 {
					return
				}
				fragment = append(fragment, data...)
				if len(fragment) > maxSocketMessage {
					return
				}
				if !fin {
					continue
				}
				op = fragmentType
				data = fragment
				fragment = nil
				fragmentType = 0
			default:
				return
			}
			sequence++
			typ := "binary"
			if op == 1 {
				if !utf8.Valid(data) {
					_ = write(8, []byte{3, 239})
					return
				}
				typ = "text"
			}
			callCtx, stop := context.WithTimeout(ctx, 30*time.Second)
			_, err = p.socketCall(callCtx, socketEnvelope{URL: target, Action: "ws-send", Session: opened.Session, Sequence: sequence, Type: typ, Data: base64.StdEncoding.EncodeToString(data)})
			stop()
			if err != nil {
				_ = write(8, append([]byte{3, 243}, []byte("relay send failed")...))
				return
			}
		}
	}()
	var ack int64
	for ctx.Err() == nil {
		callCtx, stop := context.WithTimeout(ctx, 30*time.Second)
		reply, err := p.socketCall(callCtx, socketEnvelope{URL: target, Action: "ws-poll", Session: opened.Session, Ack: ack})
		stop()
		if err != nil {
			_ = write(8, append([]byte{3, 243}, []byte("relay polling failed")...))
			break
		}
		for _, event := range reply.Events {
			if event.Sequence <= ack {
				continue
			}
			data, err := base64.StdEncoding.DecodeString(event.Data)
			if err != nil || len(data) > maxSocketMessage || (event.Type != "text" && event.Type != "binary") || (event.Type == "text" && !utf8.Valid(data)) {
				cancel()
				break
			}
			opcode := byte(2)
			if event.Type == "text" {
				opcode = 1
			}
			if write(opcode, data) != nil {
				cancel()
				break
			}
			ack = event.Sequence
		}
		if reply.Closed {
			code := reply.Code
			if !validSocketCloseCode(code) {
				code = 1011
			}
			_ = write(8, []byte{byte(code >> 8), byte(code)})
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(250 * time.Millisecond):
		}
	}
	cancel()
	conn.Close()
	<-readDone
	<-heartbeatDone
	p.closeSocketSession(target, opened.Session, ack)
}
func (p *proxyApp) closeSocketSession(target, session string, ack int64) {
	closeCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	_, _ = p.socketCall(closeCtx, socketEnvelope{URL: target, Action: "ws-close", Session: session, Ack: ack})
}
func validSocketCloseCode(code int) bool {
	return code >= 3000 && code <= 4999 || code >= 1000 && code <= 1014 && code != 1004 && code != 1005 && code != 1006
}
func validSocketClose(data []byte) bool {
	return len(data) == 0 || len(data) >= 2 && validSocketCloseCode(int(binary.BigEndian.Uint16(data[:2]))) && utf8.Valid(data[2:])
}
func socketHeartbeat(ctx context.Context, interval time.Duration, write func(byte, []byte) error) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := write(9, nil); err != nil {
				return err
			}
		}
	}
}
