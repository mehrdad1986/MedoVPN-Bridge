// MedoFront Bridge - local MITM relay proxy.
//
// The browser talks plain HTTP/CONNECT to this proxy. HTTPS tunnels are
// terminated with a leaf certificate signed by the local MedoFront CA,
// re-issued as a single relayed request to Apps Script (which forwards it to
// the Cloudflare Worker), and the reply is written back. The Apps Script hop
// now travels over the embedded domain fronting transport instead of an
// external V2RayNG inbound.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	mathrand "math/rand"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxRequestBody = 32 << 20
	maxRelayJSON   = 64 << 20
	// Documented Apps Script limits; exceeding them only warns because Google
	// sign-in URLs are longer and must still be attempted.
	maxGASURLBytes     = 2 << 10
	maxGASHeaderBytes  = 8 << 10
	maxParallelRelays  = 12
	maxParallelUploads = 4
)

type relayRequest struct {
	Key     string            `json:"k"`
	URL     string            `json:"u"`
	Method  string            `json:"m"`
	Headers map[string]string `json:"h"`
	Body    string            `json:"b"`
	// Redirect=false asks Code.gs / the Worker not to follow 3xx upstream,
	// because Google sign-in is a chain of 302s that each set cookies.
	Redirect bool `json:"r"`
}

type relayResponse struct {
	Status  int          `json:"s"`
	Headers relayHeaders `json:"h"`
	Body    string       `json:"b"`
	Error   string       `json:"e"`
}

type proxyApp struct {
	scriptURL         string
	key               string
	caCert            *x509.Certificate
	caKey             crypto.PrivateKey
	http              *http.Client
	engine            *frontEngine
	dashboardPort     int
	dashboardHandler  http.Handler
	browserProbeToken string
	lastBrowserSeen   atomic.Int64
	sentRequests      atomic.Uint64
	sentBytes         atomic.Uint64
	receivedResponses atomic.Uint64
	receivedBytes     atomic.Uint64
	frontedRequests   atomic.Uint64
	directRequests    atomic.Uint64
	blockedRequests   atomic.Uint64
	certCache         sync.Map // host -> hostCertEntry
	certMu            sync.Mutex
	activeMu          sync.Mutex
	activeClosed      bool
	activeConns       map[net.Conn]struct{}
	metrics           *relayMetrics
	onResult          func(bool, string)
	baseCtx           context.Context
	cancelAll         context.CancelFunc
	relaySlots        chan struct{}
	uploadSlots       chan struct{}
	certCount         atomic.Uint64
	memBudget         *byteBudget
	retries           atomic.Uint64
	queueWaitMS       atomic.Uint64
	certRejects       atomic.Uint64
	rejectMu          sync.Mutex
	rejectLogged      map[string]time.Time
	standalone        bool
	usage             *usageLedger
	lastDestination   atomic.Value
}

// ---------------------------------------------------------------------------
// Entry point for every browser connection
// ---------------------------------------------------------------------------

func (p *proxyApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.isBrowserProbe(r) {
		p.lastBrowserSeen.Store(time.Now().UnixMilli())
		w.Header().Set("Content-Type", "image/gif")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;"))
		return
	}
	if p.isDashboardRequest(r) && p.dashboardHandler != nil {
		p.dashboardHandler.ServeHTTP(w, r)
		return
	}
	p.lastBrowserSeen.Store(time.Now().UnixMilli())
	ctx, release := p.requestContext(r.Context())
	defer release()
	r = r.WithContext(ctx)
	// Closing net/http's request body alone cannot interrupt a blocked Read:
	// its Close waits for that Read's mutex. Expire the socket read instead.
	responseControl := http.NewResponseController(w)
	stopRead := context.AfterFunc(ctx, func() {
		_ = responseControl.SetReadDeadline(time.Now())
	})
	defer stopRead()
	if requestHasBody(r) {
		r.Body = &idleHTTPBody{ReadCloser: r.Body, ctx: ctx, control: responseControl}
	}
	if p.engine != nil && p.engine.isBlackout() && r.Method != http.MethodConnect && r.URL.IsAbs() {
		target, redirect, err := validateBlackoutRequest(r.Method, r.URL.String())
		if err != nil {
			p.blockedRequests.Add(1)
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		if redirect {
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		r.URL, _ = url.Parse(target)
	}
	if p.engine != nil {
		if host := strings.ToLower(r.Host); host != "" {
			if h, _, splitErr := net.SplitHostPort(host); splitErr == nil {
				host = h
			}
			if p.engine.isBlocked(host) {
				p.blockedRequests.Add(1)
				http.Error(w, "blocked by the MedoFront ad/tracker filter", http.StatusForbidden)
				return
			}
		}
	}
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	target := r.URL.String()
	if !r.URL.IsAbs() || (r.URL.Scheme != "http" && r.URL.Scheme != "https") {
		http.Error(w, "proxy expects an absolute http:// or https:// URL", http.StatusBadRequest)
		return
	}
	if isUpgradeRequest(r) {
		p.handleSocketHTTP(w, r, target)
		return
	}
	response, err := p.relay(r, target)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Printf("relay %s %s: %s", r.Method, safeURLLog(target), safeErrorMessage(err))
		}
		status, message := relayFailure(err)
		// A rejected upload may still have an unread body. Do not try to
		// interpret it as another keep-alive request or wait to drain it.
		w.Header().Set("Connection", "close")
		http.Error(w, message, status)
		return
	}
	copyHeaders(w.Header(), response.Header)
	w.WriteHeader(response.StatusCode)
	var output io.Writer = w
	if response.ContentLength < 0 || strings.HasPrefix(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
		if err := responseControl.Flush(); err != nil {
			response.Body.Close()
			panic(http.ErrAbortHandler)
		}
		output = flushingHTTPWriter{writer: w, control: responseControl}
	}
	_, copyErr := io.Copy(output, response.Body)
	response.Body.Close()
	if copyErr != nil {
		// Headers may already be committed. Ending the handler normally would
		// write a successful chunk terminator for an incomplete upstream body.
		panic(http.ErrAbortHandler)
	}
}

func (p *proxyApp) isBrowserProbe(r *http.Request) bool {
	if r.Method != http.MethodGet || p.browserProbeToken == "" {
		return false
	}
	host := ""
	if r.URL.IsAbs() {
		host = r.URL.Hostname()
	} else {
		host = r.Host
		if parsedHost, _, err := net.SplitHostPort(host); err == nil {
			host = parsedHost
		}
	}
	return strings.EqualFold(host, "medofront-check.invalid") && r.URL.Path == "/"+p.browserProbeToken
}

func (p *proxyApp) isDashboardRequest(r *http.Request) bool {
	if r.Method == http.MethodConnect || !r.URL.IsAbs() || r.URL.Scheme != "http" {
		return false
	}
	host := strings.ToLower(r.URL.Hostname())
	if host != "localhost" && net.ParseIP(host) == nil {
		return false
	}
	if ip := net.ParseIP(host); ip != nil && !ip.IsLoopback() {
		return false
	}
	port := r.URL.Port()
	if port == "" {
		port = "80"
	}
	return p.dashboardPort > 0 && port == strconv.Itoa(p.dashboardPort)
}

// ---------------------------------------------------------------------------
// CONNECT handling: MITM only when the browser will speak TLS with us
// ---------------------------------------------------------------------------

func (p *proxyApp) handleConnect(w http.ResponseWriter, r *http.Request) {
	authority := r.Host
	host := authority
	if h, _, err := net.SplitHostPort(authority); err == nil {
		host = h
	}
	if host == "" {
		http.Error(w, "missing CONNECT host", http.StatusBadRequest)
		return
	}
	if p.engine != nil && p.engine.isBlackout() && !blackoutHostAllowed(host) {
		p.blockedRequests.Add(1)
		http.Error(w, "invalid CONNECT host", http.StatusForbidden)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "HTTP hijacking is unavailable", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		return
	}
	if !p.trackConnection(conn) {
		_ = conn.Close()
		return
	}
	defer p.untrackConnection(conn)
	defer conn.Close()
	_, _ = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
	if err := rw.Flush(); err != nil {
		return
	}
	buffered := &bufferedConn{Conn: conn, reader: rw.Reader}
	// 0x16 marks a TLS handshake. Anything else is a plain request tunnelled
	// through CONNECT (port 80 etc.) or a browser "preconnect" tunnel.
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	first, err := rw.Reader.Peek(1)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return
	}
	if first[0] != 0x16 {
		p.serveTunnelRequests(buffered, authority, "http")
		return
	}
	leaf, err := p.issueHostCert(host)
	if err != nil {
		log.Printf("certificate for %s: %v", host, err)
		return
	}
	tlsConn := tls.Server(buffered, &tls.Config{
		Certificates: []tls.Certificate{leaf},
		MinVersion:   tls.VersionTLS12,
	})
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := tlsConn.Handshake(); err != nil {
		lowerErr := strings.ToLower(err.Error())
		if strings.Contains(lowerErr, "unknown certificate") || strings.Contains(lowerErr, "bad certificate") || strings.Contains(lowerErr, "unknown ca") {
			p.noteCertRejection(host)
			return
		}
		if !isBenignTunnelErr(err) {
			log.Printf("TLS from browser for %s: %v", host, err)
		}
		return
	}
	_ = conn.SetDeadline(time.Time{})
	p.serveTunnelRequests(tlsConn, authority, "https")
}

func (p *proxyApp) noteCertRejection(host string) {
	p.certRejects.Add(1)
	p.rejectMu.Lock()
	defer p.rejectMu.Unlock()
	if p.rejectLogged == nil || len(p.rejectLogged) > 1000 {
		p.rejectLogged = make(map[string]time.Time)
	}
	if last, ok := p.rejectLogged[host]; ok && time.Since(last) < 5*time.Minute {
		return
	}
	p.rejectLogged[host] = time.Now()
	log.Printf("browser rejected MedoFront's certificate for %s; install the MedoFront CA", host)
}

// ---------------------------------------------------------------------------
// Request loop inside a tunnel
// ---------------------------------------------------------------------------

func (p *proxyApp) serveTunnelRequests(conn net.Conn, connectAuthority, scheme string) {
	defer conn.Close()
	base := p.baseCtx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	defer cancel()
	reader := bufio.NewReader(conn)
	for {
		_ = conn.SetWriteDeadline(time.Time{})
		_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		req, err := http.ReadRequest(reader)
		if err != nil {
			if !isBenignTunnelErr(err) {
				log.Printf("read tunneled request: %v", err)
			}
			return
		}
		_ = conn.SetReadDeadline(time.Time{})
		if !p.serveTunnelRequest(ctx, conn, reader, req, connectAuthority, scheme) {
			return
		}
	}
}

func (p *proxyApp) serveTunnelRequest(ctx context.Context, conn net.Conn, reader *bufio.Reader, req *http.Request, connectAuthority, scheme string) bool {
	writeError := func(status int, message string) {
		_ = writeErrorResponse(deadlineWriter{conn, 30 * time.Second}, status, message)
	}
	targetHost := req.Host
	if targetHost == "" {
		targetHost = connectAuthority
	}
	if scheme == "https" {
		targetHost = strings.TrimSuffix(targetHost, ":443")
	} else {
		targetHost = strings.TrimSuffix(targetHost, ":80")
	}
	target := scheme + "://" + targetHost + req.URL.RequestURI()
	if p.engine != nil && p.engine.isBlackout() {
		canonical, redirect, routeErr := validateBlackoutRequest(req.Method, target)
		if routeErr != nil {
			p.blockedRequests.Add(1)
			writeError(http.StatusForbidden, routeErr.Error())
			return false
		}
		if redirect {
			response := &http.Response{
				StatusCode: http.StatusFound, Status: "302 Found",
				Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
				Header: http.Header{"Location": []string{canonical}},
				Body:   http.NoBody, ContentLength: 0, Request: req, Close: true,
			}
			if err := response.Write(deadlineWriter{conn, 30 * time.Second}); err != nil {
				return false
			}
			return false
		}
		target = canonical
	}

	filterHost := targetHost
	if h, _, err := net.SplitHostPort(filterHost); err == nil {
		filterHost = h
	}
	if p.engine != nil && p.engine.isBlocked(filterHost) {
		p.blockedRequests.Add(1)
		writeError(http.StatusForbidden, "blocked by the MedoFront ad/tracker filter")
		return false
	}
	if isUpgradeRequest(req) {
		p.serveSocketTunnel(conn, reader, req, target)
		return false
	}
	if req.ContentLength > maxRequestBody {
		writeError(http.StatusRequestEntityTooLarge, "request body exceeds 32 MiB limit")
		return false
	}
	ctx, releaseUpload, slotErr := p.acquireUpload(ctx, req)
	if slotErr != nil {
		return false
	}
	defer releaseUpload()

	if expect := req.Header.Get("Expect"); expect != "" {
		if !strings.EqualFold(expect, "100-continue") {
			writeError(http.StatusExpectationFailed, "expectation not supported")
			return false
		}
		if req.ContentLength != 0 {
			_, _ = io.WriteString(deadlineWriter{conn, 30 * time.Second}, "HTTP/1.1 100 Continue\r\n\r\n")
		}
	}

	data, readErr := io.ReadAll(io.LimitReader(idleReader{conn, req.Body, 60 * time.Second}, maxRequestBody+1))
	if readErr != nil {
		return false
	}
	if len(data) > maxRequestBody {
		writeError(http.StatusRequestEntityTooLarge, "request body exceeds 32 MiB limit")
		return false
	}
	_ = req.Body.Close()
	_ = conn.SetReadDeadline(time.Time{})
	req.Body = io.NopCloser(bytes.NewReader(data))
	req.ContentLength = int64(len(data))
	if len(data) == 0 {
		req.Body = http.NoBody
	}

	reqCtx, reqCancel := context.WithCancel(ctx)
	defer reqCancel()
	req = req.WithContext(reqCtx)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		if _, peekErr := reader.Peek(1); peekErr != nil && !isTimeoutErr(peekErr) {
			reqCancel()
		}
	}()
	resp, relayErr := p.relay(req, target)

	if relayErr != nil {
		_ = conn.SetReadDeadline(time.Now())
		<-watchDone
		_ = conn.SetReadDeadline(time.Time{})
		reqCancel()
		_ = req.Body.Close()
		status, message := relayFailure(relayErr)
		writeError(status, message)
		if !errors.Is(relayErr, context.Canceled) {
			log.Printf("relay %s: %s", safeURLLog(target), safeErrorMessage(relayErr))
		}
		return false
	}
	resp.Close = req.Close
	writeErr := resp.Write(deadlineWriter{conn, 2 * time.Minute})
	resp.Body.Close()
	_ = conn.SetReadDeadline(time.Now())
	<-watchDone
	_ = conn.SetReadDeadline(time.Time{})
	reqCancel()
	_ = req.Body.Close()
	if writeErr != nil || req.Close {
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// The relay itself (unchanged Apps Script wire format)
// ---------------------------------------------------------------------------

// Each operation belongs to both its caller and this running listener. Check
// an already stopped app synchronously, before reading bodies or dialing.
func (p *proxyApp) requestContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	stop := func() bool { return false }
	if p.baseCtx != nil {
		if p.baseCtx.Err() != nil {
			cancel()
		} else {
			stop = context.AfterFunc(p.baseCtx, cancel)
		}
	}
	return ctx, func() { stop(); cancel() }
}

type uploadSlotKey struct{}

// Limit uploads before buffering and JSON/base64 encoding, rather than only
// limiting outbound requests after their large input buffers already exist.
// The tunnel helper keeps its lease while relay() uses the buffered body.
func (p *proxyApp) acquireUpload(ctx context.Context, in *http.Request) (context.Context, func(), error) {
	noop := func() {}
	if err := ctx.Err(); err != nil {
		return ctx, noop, err
	}
	var appDone <-chan struct{}
	if p.baseCtx != nil {
		if err := p.baseCtx.Err(); err != nil {
			return ctx, noop, err
		}
		appDone = p.baseCtx.Done()
	}
	if p.uploadSlots == nil || !requestHasBody(in) || ctx.Value(uploadSlotKey{}) == p {
		return ctx, noop, nil
	}
	select {
	case p.uploadSlots <- struct{}{}:
		return context.WithValue(ctx, uploadSlotKey{}, p), func() { <-p.uploadSlots }, nil
	case <-ctx.Done():
		return ctx, noop, ctx.Err()
	case <-appDone:
		return ctx, noop, p.baseCtx.Err()
	}
}

func (p *proxyApp) relay(in *http.Request, target string) (*http.Response, error) {
	ctx, releaseUpload, err := p.acquireUpload(in.Context(), in)
	if err != nil {
		if in.Body != nil {
			_ = in.Body.Close()
		}
		return nil, err
	}
	defer releaseUpload()
	in = in.WithContext(ctx)
	if p.standalone {
		return p.standaloneRoundTrip(in, target)
	}
	if shouldChunkMedia(in, target) {
		return p.relayMedia(in, target)
	}
	return p.relayBuffered(in, target)
}

func (p *proxyApp) relayBuffered(in *http.Request, target string) (*http.Response, error) {
	parent, release := p.requestContext(in.Context())
	defer release()
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		if in.Body != nil {
			_ = in.Body.Close()
		}
		return nil, err
	}
	if isUpgradeRequest(in) {
		return nil, &relayStatusError{http.StatusNotImplemented, "WebSocket/Upgrade requests are not supported by the Apps Script relay"}
	}
	// The destination URL travels in JSON; Apps Script fetches the short Worker URL.
	if in.ContentLength > maxRequestBody {
		return nil, &relayStatusError{http.StatusRequestEntityTooLarge, "request body exceeds 32 MiB limit"}
	}
	var body []byte
	if in.Body != nil {
		var err error
		stopRead := context.AfterFunc(ctx, func() { _ = in.Body.Close() })
		body, err = io.ReadAll(io.LimitReader(in.Body, maxRequestBody+1))
		stopRead()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, fmt.Errorf("read request body: %w", err)
		}
	}
	if len(body) > maxRequestBody {
		return nil, &relayStatusError{http.StatusRequestEntityTooLarge, "request body exceeds 32 MiB limit"}
	}
	if in.Body != nil {
		_ = in.Body.Close()
	}
	headers := make(map[string]string)
	headerBytes := 0
	hdr := in.Header.Clone()
	stripHopByHop(hdr)
	for name, values := range hdr {
		lower := strings.ToLower(name)
		if lower == "host" || lower == "content-length" || lower == "accept-encoding" {
			continue
		}
		if len(values) > 0 {
			separator := ", "
			if lower == "cookie" {
				separator = "; " // RFC 6265
			}
			value := strings.Join(values, separator)
			headers[name] = value
			headerBytes += len(name) + len(value) + 4
		}
	}
	if headerBytes > maxGASHeaderBytes {
		log.Printf("relay warning: request headers are %d bytes (documented Apps Script limit ~%d), sending anyway (%s)", headerBytes, maxGASHeaderBytes, safeURLLog(target))
	}
	headers["Accept-Encoding"] = "identity"
	encoded, err := json.Marshal(relayRequest{
		Key: p.key, URL: target, Method: in.Method, Headers: headers,
		Body: base64.StdEncoding.EncodeToString(body), Redirect: false,
	})
	if err != nil {
		return nil, fmt.Errorf("encode relay request: %w", err)
	}
	p.sentRequests.Add(1)
	p.sentBytes.Add(uint64(len(body)))
	if strings.HasPrefix(target, "https://") && p.engine != nil {
		p.frontedRequests.Add(1)
	} else {
		p.directRequests.Add(1)
	}
	body = nil

	attempts := 1
	if isIdempotentMethod(in.Method) {
		attempts = 3 // POST is never retried
	}
	var lastErr error
retryLoop:
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			if p.engine != nil {
				p.engine.rotateEdge()
				p.http.CloseIdleConnections()
			}
			wait := (300*time.Millisecond)<<uint(attempt) + time.Duration(mathrand.Intn(300))*time.Millisecond
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				lastErr = ctx.Err()
				break retryLoop
			}
			p.retries.Add(1)
			log.Printf("relay retry %d for %s %s after: %s", attempt, in.Method, safeURLLog(target), safeErrorMessage(lastErr))
		}
		resp, times, retryable, err := p.relayOnce(ctx, in, target, encoded)
		if err == nil {
			p.recordSuccess(times.headers, times.full)
			return resp, nil
		}
		lastErr = err
		if !retryable || ctx.Err() != nil {
			break
		}
	}
	if !errors.Is(lastErr, context.Canceled) {
		p.recordFailure(lastErr.Error())
	}
	return nil, lastErr
}

type attemptTimes struct {
	headers time.Duration
	full    time.Duration
}

func (p *proxyApp) relayOnce(ctx context.Context, in *http.Request, target string, encoded []byte) (*http.Response, attemptTimes, bool, error) {
	var times attemptTimes
	fail := func(err error, retryable bool) (*http.Response, attemptTimes, bool, error) {
		if ctx.Err() != nil {
			err, retryable = ctx.Err(), false
		}
		return nil, times, retryable, err
	}
	if p.relaySlots != nil {
		waitStart := time.Now()
		select {
		case p.relaySlots <- struct{}{}:
			defer func() { <-p.relaySlots }()
			p.queueWaitMS.Add(uint64(time.Since(waitStart) / time.Millisecond))
		case <-ctx.Done():
			return fail(ctx.Err(), false)
		}
	}
	var held int64
	handedOff := false
	defer func() {
		if !handedOff && held > 0 {
			p.memBudget.release(held)
		}
	}()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.scriptURL, bytes.NewReader(encoded))
	if err != nil {
		return fail(err, false)
	}
	request.Header.Set("Content-Type", "application/json")
	startedAt := time.Now()
	gatewayResp, err := p.http.Do(request)
	if err != nil {
		return fail(fmt.Errorf("Apps Script request failed: %w", err), ctx.Err() == nil)
	}
	times.headers = time.Since(startedAt)
	defer gatewayResp.Body.Close()
	switch code := gatewayResp.StatusCode; {
	case code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusNotFound:
		return fail(fmt.Errorf("Apps Script returned HTTP %d: check that the deployment access is 'Anyone' and the URL is correct", code), false)
	case code == http.StatusTooManyRequests || code >= 500:
		return fail(fmt.Errorf("Apps Script returned HTTP %d", code), true)
	}
	if gatewayResp.ContentLength > maxRelayJSON {
		return fail(errors.New("relay JSON response exceeds 64 MiB client limit"), false)
	}
	// Unknown-length JSON can reach the full limit. Reserve for the input,
	// unmarshaled base64 string and decoded body before any of them grow.
	estimate := int64(3 * (maxRelayJSON + 1))
	if gatewayResp.ContentLength >= 0 {
		estimate = 3 * gatewayResp.ContentLength
	}
	if err := p.memBudget.acquire(ctx, estimate); err != nil {
		return fail(err, false)
	}
	held = estimate
	data, err := io.ReadAll(io.LimitReader(gatewayResp.Body, maxRelayJSON+1))
	if err != nil {
		return fail(fmt.Errorf("read Apps Script response: %w", err), true)
	}
	if len(data) > maxRelayJSON {
		return fail(errors.New("relay JSON response exceeds 64 MiB client limit"), false)
	}
	var result relayResponse
	if err := json.Unmarshal(data, &result); err != nil {
		return fail(fmt.Errorf("Apps Script returned HTTP %d instead of relay JSON: %.300s", gatewayResp.StatusCode, data), !looksPermanentHTML(data))
	}
	data = nil
	if result.Error != "" {
		return fail(errors.New(result.Error), false)
	}
	p.usage.record("worker")
	if result.Status < 100 || result.Status > 599 {
		return fail(errors.New("relay response has an invalid upstream status"), false)
	}
	decoded, err := base64.StdEncoding.DecodeString(result.Body)
	result.Body = ""
	if err != nil {
		return fail(fmt.Errorf("decode relay response body: %w", err), false)
	}
	times.full = time.Since(startedAt)
	size := int64(len(decoded))
	if held > size {
		p.memBudget.release(held - size)
	} else if size > held {
		p.memBudget.force(size - held)
	}
	held = size

	resp := &http.Response{
		StatusCode: result.Status,
		Status:     fmt.Sprintf("%d %s", result.Status, http.StatusText(result.Status)),
		Proto:      "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: make(http.Header), Request: in,
	}
	nominated := make(map[string]bool)
	for name, raw := range result.Headers {
		if strings.EqualFold(name, "connection") {
			for _, value := range result.Headers.values(name, raw) {
				for _, token := range strings.Split(value, ",") {
					if token = strings.ToLower(strings.TrimSpace(token)); token != "" {
						nominated[token] = true
					}
				}
			}
		}
	}
	originLength := int64(-1)
	for name, raw := range result.Headers {
		lower := strings.ToLower(name)
		if lower == "content-length" {
			if vals := result.Headers.values(name, raw); len(vals) > 0 {
				if n, err := strconv.ParseInt(strings.TrimSpace(vals[0]), 10, 64); err == nil && n >= 0 {
					originLength = n
				}
			}
			continue
		}
		if hopByHop[lower] || nominated[lower] || lower == "alt-svc" {
			continue
		}
		for _, value := range result.Headers.values(name, raw) {
			resp.Header.Add(name, value)
		}
	}
	noBody := in.Method == http.MethodHead || result.Status == http.StatusNoContent ||
		result.Status == http.StatusNotModified || result.Status < 200
	p.recordDestinationStatus(target, resp)
	switch {
	case in.Method == http.MethodHead && originLength >= 0 && result.Status != http.StatusNoContent && result.Status != http.StatusNotModified:
		resp.Header.Set("Content-Length", strconv.FormatInt(originLength, 10))
		resp.ContentLength = originLength
		resp.Body = http.NoBody
	case noBody:
		resp.ContentLength = 0
		resp.Body = http.NoBody
	default:
		resp.Header.Set("Content-Length", strconv.Itoa(len(decoded)))
		resp.ContentLength = int64(len(decoded))
		resp.Body = &budgetBody{
			ReadCloser: io.NopCloser(bytes.NewReader(decoded)),
			release:    func() { p.memBudget.release(size) },
		}
		handedOff = true
	}
	p.receivedResponses.Add(1)
	p.receivedBytes.Add(uint64(len(decoded)))
	return resp, times, false, nil
}

func (p *proxyApp) recordSuccess(firstByte, full time.Duration) {
	p.activeMu.Lock()
	if p.activeClosed {
		p.activeMu.Unlock()
		return
	}
	p.metrics.recordSuccess(firstByte, full)
	p.activeMu.Unlock()
	message := fmt.Sprintf("Relay responded: first byte %.0f ms, full %.0f ms.",
		float64(firstByte)/float64(time.Millisecond), float64(full)/float64(time.Millisecond))
	if p.standalone {
		message = fmt.Sprintf("Domain fronting received response headers in %.0f ms.", float64(firstByte)/float64(time.Millisecond))
	}
	if p.onResult != nil {
		p.onResult(true, message)
	}
}

func (p *proxyApp) recordFailure(message string) {
	p.activeMu.Lock()
	if p.activeClosed {
		p.activeMu.Unlock()
		return
	}
	p.metrics.recordFailure(message)
	p.activeMu.Unlock()
	if p.onResult != nil {
		p.onResult(false, message)
	}
}

// ---------------------------------------------------------------------------
// Active-connection accounting (so Stop really stops)
// ---------------------------------------------------------------------------

func (p *proxyApp) trackConnection(conn net.Conn) bool {
	p.activeMu.Lock()
	defer p.activeMu.Unlock()
	if p.activeClosed {
		return false
	}
	if p.activeConns == nil {
		p.activeConns = make(map[net.Conn]struct{})
	}
	p.activeConns[conn] = struct{}{}
	return true
}

func (p *proxyApp) untrackConnection(conn net.Conn) {
	p.activeMu.Lock()
	delete(p.activeConns, conn)
	p.activeMu.Unlock()
}

func (p *proxyApp) closeActiveConnections() {
	p.activeMu.Lock()
	p.activeClosed = true
	connections := make([]net.Conn, 0, len(p.activeConns))
	for conn := range p.activeConns {
		connections = append(connections, conn)
	}
	p.activeConns = nil
	p.activeMu.Unlock()
	for _, conn := range connections {
		_ = conn.Close()
	}
}

func (p *proxyApp) shutdownNow() {
	if p.cancelAll != nil {
		p.cancelAll()
	}
	p.closeActiveConnections()
	if p.http != nil {
		p.http.CloseIdleConnections()
	}
}

// ---------------------------------------------------------------------------
// Leaf certificates for the MITM side
// ---------------------------------------------------------------------------

type hostCertEntry struct {
	cert     tls.Certificate
	notAfter time.Time
}

const maxCachedCerts = 2000

func (p *proxyApp) issueHostCert(host string) (tls.Certificate, error) {
	const renewBefore = time.Hour
	host = strings.ToLower(host)
	now := time.Now()
	if p.caCert == nil || p.caKey == nil || now.Before(p.caCert.NotBefore) || !now.Before(p.caCert.NotAfter) {
		return tls.Certificate{}, errors.New("the HTTPS interception CA is missing or outside its validity period")
	}
	if cached, ok := p.certCache.Load(host); ok {
		entry := cached.(hostCertEntry)
		if time.Until(entry.notAfter) > renewBefore {
			return entry.cert, nil
		}
	}
	// A per-app lock has no removable-map generation gap with waiting callers,
	// and it never serializes unrelated running proxy instances.
	p.certMu.Lock()
	defer p.certMu.Unlock()
	if cached, ok := p.certCache.Load(host); ok {
		entry := cached.(hostCertEntry)
		if time.Until(entry.notAfter) > renewBefore {
			return entry.cert, nil
		}
	}
	// ECDSA P-256 leaf keys are generated in microseconds; RSA would cost
	// 100 ms to 1 s per host and pages touch dozens of hosts.
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, err
	}
	notAfter := now.Add(24 * time.Hour)
	if p.caCert.NotAfter.Before(notAfter) {
		notAfter = p.caCert.NotAfter
	}
	notBefore := now.Add(-time.Minute)
	if p.caCert.NotBefore.After(notBefore) {
		notBefore = p.caCert.NotBefore
	}
	leafTemplate := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    notBefore, NotAfter: notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip := net.ParseIP(host); ip != nil {
		leafTemplate.IPAddresses = []net.IP{ip}
	} else {
		leafTemplate.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, leafTemplate, p.caCert, &leafKey.PublicKey, p.caKey)
	if err != nil {
		return tls.Certificate{}, err
	}
	leafKeyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		return tls.Certificate{}, err
	}
	chain := append(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: p.caCert.Raw})...)
	leaf, err := tls.X509KeyPair(chain, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: leafKeyDER}))
	if err != nil {
		return tls.Certificate{}, err
	}
	if p.certCount.Add(1) > maxCachedCerts {
		p.certCache.Range(func(k, _ any) bool { p.certCache.Delete(k); return true })
		p.certCount.Store(1)
	}
	entry := hostCertEntry{cert: leaf, notAfter: notAfter}
	p.certCache.Store(host, entry)
	return entry.cert, nil
}

func fingerprintOf(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}
