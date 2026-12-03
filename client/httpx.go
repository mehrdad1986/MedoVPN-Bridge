// MedoFront Bridge - shared plumbing (logging, headers, budgets, metrics).
package main

import (
	"bufio"
	"context"
	crand "crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// Logging
// ---------------------------------------------------------------------------

// tolerantMultiWriter writes to every sink even if an earlier one fails.
// io.MultiWriter stops at the first error, and a GUI-subsystem Windows build
// has no valid stderr, which would then hide every log line from the GUI.
type tolerantMultiWriter []io.Writer

func (t tolerantMultiWriter) Write(p []byte) (int, error) {
	var firstErr error
	for _, w := range t {
		if w == nil {
			continue
		}
		if _, err := w.Write(p); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return len(p), firstErr
}

type logBuffer struct {
	mu       sync.Mutex
	maxLines int
	lines    []string
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		if line == "" {
			continue
		}
		b.lines = append(b.lines, line)
	}
	if len(b.lines) > b.maxLines {
		b.lines = append([]string(nil), b.lines[len(b.lines)-b.maxLines:]...)
	}
	return len(p), nil
}

func (b *logBuffer) snapshot() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.lines...)
}

// ---------------------------------------------------------------------------
// Header helpers for the Apps Script relay format
// ---------------------------------------------------------------------------

// relayHeaders accepts each header value as a JSON string or as an array of
// strings, because Apps Script returns repeated headers (several Set-Cookie
// lines) as arrays.
type relayHeaders map[string]json.RawMessage

var setCookieBoundary = regexp.MustCompile(`,\s*[A-Za-z0-9!#$%&'*+\-.^_` + "`" + `|~]+=`)

// splitSetCookie splits one string holding several Set-Cookie lines. "\n" is
// the preferred separator; as a fallback a ", name=" boundary is used. The
// comma inside "Expires=Wed, 21 Oct ..." is not followed by name=, so it is
// left alone.
func splitSetCookie(value string) []string {
	var parts []string
	for _, line := range strings.Split(value, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		start := 0
		for _, loc := range setCookieBoundary.FindAllStringIndex(line, -1) {
			parts = append(parts, strings.TrimSpace(line[start:loc[0]]))
			start = loc[0] + 1
		}
		parts = append(parts, strings.TrimSpace(line[start:]))
	}
	return parts
}

func (h relayHeaders) values(name string, raw json.RawMessage) []string {
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return list
	}
	var single string
	if err := json.Unmarshal(raw, &single); err != nil {
		return nil
	}
	if strings.EqualFold(name, "set-cookie") {
		return splitSetCookie(single)
	}
	return []string{single}
}

func (h relayHeaders) count(name string) int {
	total := 0
	for key, raw := range h {
		if strings.EqualFold(key, name) {
			total += len(h.values(key, raw))
		}
	}
	return total
}

var hopByHop = map[string]bool{
	"connection":          true,
	"keep-alive":          true,
	"proxy-connection":    true,
	"proxy-authenticate":  true,
	"proxy-authorization": true,
	"te":                  true,
	"trailer":             true,
	"transfer-encoding":   true,
	"upgrade":             true,
}

// connectionTokens returns the header names nominated by RFC 7230 Connection.
func connectionTokens(h http.Header) map[string]bool {
	tokens := make(map[string]bool)
	for _, value := range h.Values("Connection") {
		for _, token := range strings.Split(value, ",") {
			if token = strings.ToLower(strings.TrimSpace(token)); token != "" {
				tokens[token] = true
			}
		}
	}
	return tokens
}

func stripHopByHop(h http.Header) {
	// Keep "close" semantics out of the forwarded list but honour them locally.
	keepClose := false
	for _, value := range h.Values("Connection") {
		if strings.Contains(strings.ToLower(value), "close") {
			keepClose = true
		}
	}
	_ = keepClose
	nominated := connectionTokens(h)
	for name := range nominated {
		h.Del(name)
	}
	for name := range hopByHop {
		h.Del(name)
	}
}

func copyHeaders(dst, src http.Header) {
	clean := src.Clone()
	stripHopByHop(clean)
	for name, values := range clean {
		for _, value := range values {
			dst.Add(name, value)
		}
	}
}

type relayStatusError struct {
	status int
	msg    string
}

func (e *relayStatusError) Error() string { return e.msg }

// relayFailure maps a relay error to the status/message shown to the browser.
// Only the fixed 413/501 messages are safe to echo; raw errors can contain the
// GAS deployment URL or credentials.
func relayFailure(err error) (int, string) {
	var se *relayStatusError
	if errors.As(err, &se) {
		return se.status, se.msg
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return http.StatusGatewayTimeout, "proxy timed out"
	}
	return http.StatusBadGateway, "proxy failed; see the MedoFront log for details"
}

func writeErrorResponse(w io.Writer, status int, message string) error {
	body := []byte(message + "\n")
	_, err := fmt.Fprintf(w,
		"HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		status, http.StatusText(status), len(body), body)
	return err
}

// looksPermanentHTML reports whether a non-JSON reply is a sign-in page or a
// quota/authorization error. Retrying those only wastes quota.
func looksPermanentHTML(data []byte) bool {
	if len(data) > 64<<10 {
		data = data[:64<<10]
	}
	lower := strings.ToLower(string(data))
	for _, marker := range []string{"accounts.google.com", "servicelogin", "authorization needed", "too many times", "quota"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Memory budget for relayed responses
// ---------------------------------------------------------------------------

const responseMemoryBudget = 256 << 20

type byteBudget struct {
	mu    sync.Mutex
	limit int64
	used  int64
	wait  chan struct{}
}

func newByteBudget(limit int64) *byteBudget {
	return &byteBudget{limit: limit, wait: make(chan struct{})}
}

func (b *byteBudget) acquire(ctx context.Context, n int64) error {
	if b == nil {
		return nil
	}
	// Oversized reservations run alone, but must be accounted at their actual
	// size: the caller later releases this same reservation or its unused part.
	if n <= 0 {
		return ctx.Err()
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		b.mu.Lock()
		if b.used == 0 || b.used+n <= b.limit {
			b.used += n
			b.mu.Unlock()
			return nil
		}
		wait := b.wait
		b.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (b *byteBudget) release(n int64) {
	if b == nil || n <= 0 {
		return
	}
	b.mu.Lock()
	b.used -= n
	if b.used < 0 {
		b.used = 0
	}
	close(b.wait)
	b.wait = make(chan struct{})
	b.mu.Unlock()
}

func (b *byteBudget) force(n int64) {
	if b == nil || n <= 0 {
		return
	}
	b.mu.Lock()
	b.used += n
	b.mu.Unlock()
}

type budgetBody struct {
	io.ReadCloser
	release func()
	once    sync.Once
}

func (b *budgetBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.release)
	return err
}

// ---------------------------------------------------------------------------
// Connection quality metrics
// ---------------------------------------------------------------------------

type relayMetrics struct {
	mu                  sync.RWMutex
	known               bool
	connected           bool
	quality             string
	latencyMS           float64
	fullLatencyMS       float64
	jitterMS            float64
	jitterReady         bool
	successRate         float64
	sampleCount         int
	failureCount        int
	consecutiveFailures int
	samples             []float64
	outcomes            []bool
	lastSuccessAt       time.Time
	errorMessage        string
	updatedAt           time.Time
}

type relayMetricsSnapshot struct {
	Known         bool    `json:"metricKnown"`
	Quality       string  `json:"connectionQuality"`
	Connected     bool    `json:"metricConnected"`
	LatencyMS     float64 `json:"latencyMs"`
	FullLatencyMS float64 `json:"fullLatencyMs"`
	LatencyReady  bool    `json:"latencyReady"`
	JitterMS      float64 `json:"jitterMs"`
	JitterReady   bool    `json:"jitterReady"`
	SuccessRate   float64 `json:"metricSuccessRate"`
	SampleCount   int     `json:"metricSampleCount"`
	FailureCount  int     `json:"metricFailureCount"`
	ErrorMessage  string  `json:"metricError"`
	UpdatedAt     string  `json:"metricUpdatedAt"`
}

func (m *relayMetrics) reset() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.known = false
	m.connected = false
	m.quality = "IDLE"
	m.latencyMS = 0
	m.fullLatencyMS = 0
	m.jitterMS = 0
	m.jitterReady = false
	m.successRate = 0
	m.sampleCount = 0
	m.failureCount = 0
	m.consecutiveFailures = 0
	m.samples = nil
	m.outcomes = nil
	m.lastSuccessAt = time.Time{}
	m.errorMessage = "Waiting for the first successful request."
	m.updatedAt = time.Time{}
	m.mu.Unlock()
}

// recordSuccess records one browser request that completed. firstByte is the
// time until response headers arrived; full is the time until the body was
// fully read (equal to firstByte when the body is streamed).
func (m *relayMetrics) recordSuccess(firstByte, full time.Duration) {
	if m == nil {
		return
	}
	latency := float64(firstByte) / float64(time.Millisecond)
	if latency < 0 {
		latency = 0
	}
	fullLatency := float64(full) / float64(time.Millisecond)
	if fullLatency < 0 {
		fullLatency = 0
	}
	m.mu.Lock()
	m.known = true
	m.connected = true
	m.latencyMS = latency
	m.fullLatencyMS = fullLatency
	m.lastSuccessAt = time.Now()
	m.consecutiveFailures = 0
	m.errorMessage = ""
	m.updatedAt = time.Now()
	m.recordOutcomeLocked(true)
	m.samples = append(m.samples, latency)
	if len(m.samples) > 12 {
		m.samples = append([]float64(nil), m.samples[len(m.samples)-12:]...)
	}
	m.jitterReady = len(m.samples) > 1
	m.jitterMS = 0
	if m.jitterReady {
		for i := 1; i < len(m.samples); i++ {
			delta := m.samples[i] - m.samples[i-1]
			if delta < 0 {
				delta = -delta
			}
			m.jitterMS += delta
		}
		m.jitterMS /= float64(len(m.samples) - 1)
	}
	m.recalculateQualityLocked()
	m.mu.Unlock()
}

func (m *relayMetrics) recordFailure(message string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.known = true
	m.consecutiveFailures++
	m.errorMessage = strings.TrimSpace(message)
	m.updatedAt = time.Now()
	m.recordOutcomeLocked(false)
	m.recalculateQualityLocked()
	m.mu.Unlock()
}

func (m *relayMetrics) recordOutcomeLocked(success bool) {
	m.outcomes = append(m.outcomes, success)
	if len(m.outcomes) > 20 {
		m.outcomes = append([]bool(nil), m.outcomes[len(m.outcomes)-20:]...)
	}
	m.sampleCount = len(m.outcomes)
	successes := 0
	for _, outcome := range m.outcomes {
		if outcome {
			successes++
		}
	}
	m.failureCount = m.sampleCount - successes
	if m.sampleCount > 0 {
		m.successRate = 100 * float64(successes) / float64(m.sampleCount)
	} else {
		m.successRate = 0
	}
}

func (m *relayMetrics) recalculateQualityLocked() {
	m.connected = !m.lastSuccessAt.IsZero() && time.Since(m.lastSuccessAt) <= 90*time.Second
	if len(m.outcomes) == 0 {
		m.quality = "IDLE"
		return
	}
	lastSucceeded := m.outcomes[len(m.outcomes)-1]
	switch {
	case !m.connected || m.consecutiveFailures >= 3 || (m.sampleCount >= 5 && m.successRate < 50):
		m.quality = "BAD"
	case lastSucceeded && m.successRate >= 80 && m.latencyMS <= 10000 && (!m.jitterReady || m.jitterMS <= 3500):
		m.quality = "GOOD"
	default:
		m.quality = "NORMAL"
	}
}

func (m *relayMetrics) snapshot() relayMetricsSnapshot {
	if m == nil {
		return relayMetricsSnapshot{Quality: "DISCONNECTED", ErrorMessage: "No request measured yet."}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	connected := !m.lastSuccessAt.IsZero() && time.Since(m.lastSuccessAt) <= 90*time.Second
	snapshot := relayMetricsSnapshot{
		Known:   m.known,
		Quality: m.quality, Connected: connected,
		LatencyMS: m.latencyMS, FullLatencyMS: m.fullLatencyMS, LatencyReady: len(m.samples) > 0,
		JitterMS: m.jitterMS, JitterReady: m.jitterReady,
		SuccessRate: m.successRate, SampleCount: m.sampleCount, FailureCount: m.failureCount,
		ErrorMessage: m.errorMessage,
	}
	if m.updatedAt.IsZero() {
		snapshot.Quality = "IDLE"
	} else if time.Since(m.updatedAt) > 2*time.Minute || (!connected && len(m.outcomes) > 0 && m.outcomes[len(m.outcomes)-1]) {
		snapshot.Quality = "IDLE"
		snapshot.Connected = false
	} else {
		snapshot.UpdatedAt = m.updatedAt.Format(time.RFC3339)
	}
	return snapshot
}

// ---------------------------------------------------------------------------
// Files, addresses and small utilities
// ---------------------------------------------------------------------------

// defaultStateDir returns a per-user directory for the CA and settings, so a
// CA the browser already trusts does not silently change when the binary is
// launched from another working directory.
func defaultStateDir() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		return "."
	}
	return filepath.Join(dir, "medofront-bridge")
}

// atomicWriteFile writes to a temp file in the same directory and renames it
// into place, so a crash mid-write cannot leave a truncated file behind.
func atomicWriteFile(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".medofront-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(name)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Chmod(name, mode); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func randomToken() (string, error) {
	value := make([]byte, 24)
	if _, err := crand.Read(value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func readUploadedFile(r *http.Request, field string, maxBytes int64) ([]byte, error) {
	file, _, err := r.FormFile(field)
	if err != nil {
		return nil, errors.New("choose a file")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("file exceeds 5 MiB")
	}
	return data, nil
}

// ---------------------------------------------------------------------------
// Tunnel IO helpers
// ---------------------------------------------------------------------------

// bufferedConn preserves bytes net/http may have read ahead after CONNECT.
type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }

// idleReader refreshes the read deadline before every Read so a body that
// stops arriving is cut off instead of holding the tunnel forever.
type idleReader struct {
	c net.Conn
	r io.Reader
	d time.Duration
}

// Plain HTTP requests use net/http's private connection, so deadlines must go
// through ResponseController rather than the net.Conn available in CONNECT.
type idleHTTPBody struct {
	io.ReadCloser
	ctx     context.Context
	control *http.ResponseController
}

func (b *idleHTTPBody) Read(data []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	_ = b.control.SetReadDeadline(time.Now().Add(60 * time.Second))
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := b.ReadCloser.Read(data)
	if err == io.EOF {
		_ = b.control.SetReadDeadline(time.Time{})
	}
	return n, err
}

func (x idleReader) Read(b []byte) (int, error) {
	_ = x.c.SetReadDeadline(time.Now().Add(x.d))
	return x.r.Read(b)
}

// deadlineWriter gives every Write its own no-progress deadline.
type deadlineWriter struct {
	c net.Conn
	d time.Duration
}

// net/http buffers small writes until a handler returns or its buffer fills.
// Event streams and unknown-length media must reach the browser immediately.
type flushingHTTPWriter struct {
	writer  io.Writer
	control *http.ResponseController
}

func (w flushingHTTPWriter) Write(data []byte) (int, error) {
	n, err := w.writer.Write(data)
	if err == nil {
		err = w.control.Flush()
	}
	return n, err
}

func (w deadlineWriter) Write(b []byte) (int, error) {
	_ = w.c.SetWriteDeadline(time.Now().Add(w.d))
	return w.c.Write(b)
}

func isTimeoutErr(err error) bool {
	var netErr net.Error
	return errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())
}

// isBenignTunnelErr reports errors that are normal for browser tunnels:
// idle timeouts, resets and closes. They are not worth a log line.
func isBenignTunnelErr(err error) bool {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection reset") || strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "use of closed") || strings.Contains(msg, "forcibly closed") ||
		strings.Contains(msg, "unknown certificate") || strings.Contains(msg, "bad certificate")
}

func isUpgradeRequest(r *http.Request) bool {
	return r.Header.Get("Upgrade") != "" || connectionTokens(r.Header)["upgrade"]
}

func isIdempotentMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

func requestHasBody(r *http.Request) bool {
	// A client request can use ContentLength=0 with a non-nil body to mean
	// unknown length; only nil/NoBody is known to be empty.
	return r.ContentLength != 0 || r.Body != nil && r.Body != http.NoBody
}

// pipe copies in both directions until one side closes, then closes both.
func pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	copyOne := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		done <- struct{}{}
	}
	go copyOne(a, b)
	go copyOne(b, a)
	<-done
	_ = a.Close()
	_ = b.Close()
	<-done
}
