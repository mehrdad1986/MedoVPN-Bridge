package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type auditReadBody struct {
	reads  atomic.Int64
	closed atomic.Bool
}

func (b *auditReadBody) Read([]byte) (int, error) { b.reads.Add(1); return 0, io.EOF }
func (b *auditReadBody) Close() error             { b.closed.Store(true); return nil }

type auditNotifyBody struct {
	io.ReadCloser
	entered chan struct{}
	reading atomic.Bool
}

func (b *auditNotifyBody) Read(data []byte) (int, error) {
	if b.reading.CompareAndSwap(false, true) {
		close(b.entered)
	}
	return b.ReadCloser.Read(data)
}

func TestStoppedRelayDoesNotReadOrSendAnUpload(t *testing.T) {
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("a stopped relay sent a request")
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	app.baseCtx = ctx
	body := &auditReadBody{}
	r, _ := http.NewRequest("POST", "https://example.com/upload", body)
	_, err := app.relay(r, r.URL.String())
	if !errors.Is(err, context.Canceled) || body.reads.Load() != 0 || !body.closed.Load() {
		t.Fatalf("stopped upload: reads=%d closed=%t err=%v", body.reads.Load(), body.closed.Load(), err)
	}
}

func TestRelayCancellationInterruptsAnUploadBody(t *testing.T) {
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("incomplete upload was relayed")
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader, writer := io.Pipe()
	defer writer.Close()
	defer reader.Close()
	reading := make(chan struct{})
	r, _ := http.NewRequestWithContext(ctx, "POST", "https://example.com/upload", &auditNotifyBody{ReadCloser: reader, entered: reading})
	done := make(chan error, 1)
	go func() { _, err := app.relay(r, r.URL.String()); done <- err }()
	<-reading
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Error("canceling the request left its upload blocked")
		reader.Close()
		<-done
	}
}

func TestSocketActionsHonorAppCancellation(t *testing.T) {
	for _, action := range []string{"ws-open", "ws-poll", "ws-close"} {
		t.Run(action, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			var calls atomic.Int64
			p := &proxyApp{baseCtx: ctx, scriptURL: "https://script.google.com/macros/s/test/exec", http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return nil, errors.New("unexpected relay call")
			})}}
			_, err := p.socketCall(context.Background(), socketEnvelope{Action: action})
			if !errors.Is(err, context.Canceled) || calls.Load() != 0 {
				t.Fatalf("stopped %s used the relay: calls=%d err=%v", action, calls.Load(), err)
			}
		})
	}
}

func TestStoppingAppCancelsOpeningSocket(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	p := &proxyApp{baseCtx: ctx, scriptURL: "https://script.google.com/macros/s/test/exec", http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}}
	requestCtx, release := context.WithCancel(context.Background())
	defer release()
	done := make(chan error, 1)
	go func() { _, err := p.socketCall(requestCtx, socketEnvelope{Action: "ws-open"}); done <- err }()
	<-entered
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Error("Stop did not cancel WebSocket establishment")
		release()
		<-done
	}
}

func TestBlockedTunnelClosesWithoutRelayingItsBody(t *testing.T) {
	for _, host := range []string{"ads.example", "ads.example:443", "ADS.EXAMPLE.:443", "ads.example:8443"} {
		t.Run(host, func(t *testing.T) {
			var calls atomic.Int64
			app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				sendEnvelope(w, 200, nil, []byte("unwanted request"))
			})
			app.engine = newFrontEngine(frontSettings{})
			app.engine.blockedSuffixes = []string{"ads.example"}
			server, browser := net.Pipe()
			defer browser.Close()
			done := make(chan struct{})
			go func() { defer close(done); app.serveTunnelRequests(server, "ads.example:443", "https") }()
			browser.SetDeadline(time.Now().Add(2 * time.Second))
			body := "GET /must-not-be-relayed HTTP/1.1\r\nHost: safe.example\r\nConnection: close\r\n\r\n"
			raw := fmt.Sprintf("POST /ad HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\n\r\n%s", host, len(body), body)
			go func() { _, _ = io.WriteString(browser, raw) }()
			reply, _ := io.ReadAll(browser)
			browser.Close()
			<-done
			if !bytes.HasPrefix(reply, []byte("HTTP/1.1 403")) || calls.Load() != 0 || bytes.Count(reply, []byte("HTTP/1.1")) != 1 {
				t.Fatalf("blocked body became another request: calls=%d response=%q", calls.Load(), reply)
			}
		})
	}
}

func TestMediaExplicitIdentityEncodingIsReassembled(t *testing.T) {
	total := mediaChunkBytes + 5
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		var input relayRequest
		json.NewDecoder(r.Body).Decode(&input)
		a, b, _ := parseByteRange(input.Headers["Range"])
		if b >= total {
			b = total - 1
		}
		sendEnvelope(w, 206, map[string]string{"Content-Range": contentRange(a, b, total), "Content-Encoding": "identity"}, bytes.Repeat([]byte{'v'}, int(b-a+1)))
	})
	r := httptest.NewRequest("GET", "https://video.example/movie.mp4", nil)
	resp, err := app.relay(r, r.URL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || int64(len(data)) != total || resp.StatusCode != 200 {
		t.Fatalf("movie truncated: bytes=%d status=%d err=%v", len(data), resp.StatusCode, err)
	}
}

func TestMediaEncodedPartialResponseIsNotReturnedAsAFullDownload(t *testing.T) {
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		sendEnvelope(w, 206, map[string]string{"Content-Range": "bytes 0-3/100", "Content-Encoding": "gzip"}, []byte("gzip"))
	})
	r := httptest.NewRequest("GET", "https://video.example/movie.mp4", nil)
	resp, err := app.relay(r, r.URL.String())
	if resp != nil {
		resp.Body.Close()
	}
	if err == nil {
		t.Fatal("partial compressed movie was silently returned as the download")
	}
}

func TestLeafCertificateCannotOutliveItsCA(t *testing.T) {
	ca := newCAManager(t.TempDir(), "", "")
	if _, err := ca.Generate(""); err != nil {
		t.Fatal(err)
	}
	root, key, _, err := ca.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	copyRoot := *root
	copyRoot.NotAfter = time.Now().Add(2 * time.Hour).Truncate(time.Second)
	p := &proxyApp{caCert: &copyRoot, caKey: key}
	leaf, err := p.issueHostCert("example.com")
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(leaf.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if cert.NotAfter.After(copyRoot.NotAfter) {
		t.Fatalf("leaf validity exceeds CA validity: leaf=%v CA=%v err=%v", cert.NotAfter, copyRoot.NotAfter, err)
	}
	copyRoot.NotAfter = time.Now().Add(-time.Second)
	if _, err := p.issueHostCert("example.com"); err == nil {
		t.Error("expired CA still served a cached certificate")
	}
}

func TestUsageLedgerPersistsBeforeSettingsDirectoryExists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fresh-state", "usage.json")
	l := newUsageLedger(path)
	l.record("gas")
	l.flush()
	if _, err := os.Stat(path); err != nil {
		t.Fatal("first-use quota counters were lost", err)
	}
	if got := newUsageLedger(path).snapshot(relaySettings{}); got.GASAttempts != 1 || got.SaveError != "" {
		t.Fatal("quota counters did not survive reload", got)
	}
}

func TestStandaloneSocketRejectsInvalidUpstreamNegotiation(t *testing.T) {
	for _, bad := range []string{"protocol", "connection"} {
		t.Run(bad, func(t *testing.T) {
			s := standaloneSettings(relaySettings{FrontID: "google"})
			e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) {
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				var response strings.Builder
				if err := socketHandshake(&response, r, ""); err != nil {
					return
				}
				wire := response.String()
				if bad == "protocol" {
					wire = strings.Replace(wire, "\r\n\r\n", "\r\nSec-WebSocket-Protocol: unoffered\r\n\r\n", 1)
				} else {
					wire = strings.Replace(wire, "Connection: Upgrade\r\n", "Connection: close\r\n", 1)
				}
				io.WriteString(rw.Writer, wire)
				rw.Flush()
			})
			p := &proxyApp{engine: e, standalone: true}
			r := httptest.NewRequest("GET", "https://example.com/ws", nil)
			r.Header = http.Header{"Connection": {"Upgrade"}, "Upgrade": {"websocket"}, "Sec-Websocket-Version": {"13"}, "Sec-Websocket-Key": {"dGhlIHNhbXBsZSBub25jZQ=="}}
			conn, _, _, err := p.openStandaloneSocket(r, r.URL.String())
			if conn != nil {
				conn.Close()
			}
			if err == nil {
				t.Fatal("invalid upstream negotiation was accepted")
			}
		})
	}
}

func TestUploadWaitsBeforeBufferingAndCancelsWhileQueued(t *testing.T) {
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("queued upload reached the relay")
	})
	app.uploadSlots = make(chan struct{}, 1)
	app.uploadSlots <- struct{}{}
	body := &auditReadBody{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "POST", "https://example.com/upload", body)
	done := make(chan error, 1)
	go func() { _, err := app.relay(r, r.URL.String()); done <- err }()
	// Let the caller reach the full upload gate, then cancel it there.
	select {
	case err := <-done:
		t.Fatalf("full upload gate was bypassed: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || body.reads.Load() != 0 || !body.closed.Load() {
			t.Fatalf("queued request consumed its body: reads=%d closed=%t err=%v", body.reads.Load(), body.closed.Load(), err)
		}
	case <-time.After(time.Second):
		t.Fatal("queued upload ignored cancellation")
	}
	if len(app.uploadSlots) != 1 {
		t.Fatal("queued cancellation released another upload's slot")
	}
}

func TestTunnelUploadsReuseOneSlotAndKeepAlive(t *testing.T) {
	var calls atomic.Int64
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		sendEnvelope(w, 200, nil, []byte("ok"))
	})
	app.uploadSlots = make(chan struct{}, 1)
	server, browser := net.Pipe()
	defer browser.Close()
	done := make(chan struct{})
	go func() { defer close(done); app.serveTunnelRequests(server, "example.com:443", "https") }()
	browser.SetDeadline(time.Now().Add(2 * time.Second))
	reader := bufio.NewReader(browser)
	for i := 0; i < 3; i++ {
		if _, err := io.WriteString(browser, "POST /upload HTTP/1.1\r\nHost: example.com\r\nContent-Length: 4\r\n\r\ndata"); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(reader, &http.Request{Method: "POST"})
		if err != nil {
			t.Fatal("upload lease deadlocked or keep-alive broke", err)
		}
		_, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 {
			t.Fatal(resp.StatusCode, err)
		}
	}
	browser.Close()
	<-done
	if calls.Load() != 3 || len(app.uploadSlots) != 0 {
		t.Fatal("upload slot leaked", calls.Load(), len(app.uploadSlots))
	}
}

type auditZeros struct{}

func (auditZeros) Read(data []byte) (int, error) { clear(data); return len(data), nil }

func TestOversizedTunnelUploadDoesNotWaitToDrainItsRemainder(t *testing.T) {
	for _, chunked := range []bool{false, true} {
		t.Run(fmt.Sprint("chunked=", chunked), func(t *testing.T) {
			app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("oversized upload was sent") })
			server, browser := net.Pipe()
			defer browser.Close()
			done := make(chan struct{})
			go func() { defer close(done); app.serveTunnelRequests(server, "example.com:443", "https") }()
			browser.SetDeadline(time.Now().Add(3 * time.Second))
			go func() {
				if chunked {
					io.WriteString(browser, fmt.Sprintf("POST /upload HTTP/1.1\r\nHost: example.com\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n", maxRequestBody+1))
					io.CopyN(browser, auditZeros{}, maxRequestBody+1)
					// Leave the chunk terminator and the rest of the body unsent.
				} else {
					io.WriteString(browser, fmt.Sprintf("POST /upload HTTP/1.1\r\nHost: example.com\r\nContent-Length: %d\r\n\r\n", maxRequestBody+1))
				}
			}()
			resp, err := http.ReadResponse(bufio.NewReader(browser), &http.Request{Method: "POST"})
			if resp != nil {
				resp.Body.Close()
			}
			browser.Close()
			<-done
			if err != nil || resp.StatusCode != 413 {
				t.Fatal("upload rejection waited for more body bytes", err)
			}
		})
	}
}

func TestStopInterruptsARealHTTPUpload(t *testing.T) {
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("incomplete upload was relayed") })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.baseCtx = ctx
	entered := make(chan struct{})
	exited := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = &auditNotifyBody{ReadCloser: r.Body, entered: entered}
		defer close(exited)
		app.ServeHTTP(w, r)
	}))
	defer server.Close()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	io.WriteString(conn, "POST http://example.com/upload HTTP/1.1\r\nHost: example.com\r\nContent-Length: 100\r\n\r\nx")
	<-entered
	cancel()
	select {
	case <-exited:
	case <-time.After(time.Second):
		conn.Close()
		t.Fatal("Stop waited for the browser to finish uploading")
	}
}

func TestGETWithBodyIsNotReplayedForMediaChunks(t *testing.T) {
	r := httptest.NewRequest("GET", "https://video.example/movie.mp4", strings.NewReader("query body"))
	if shouldChunkMedia(r, r.URL.String()) {
		t.Fatal("GET body would be consumed and replayed for every media chunk")
	}
}

func TestSocketOpenPreservesCookiesAndStripsConnectionHeaders(t *testing.T) {
	seen := make(chan socketEnvelope, 1)
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		var input socketEnvelope
		json.NewDecoder(r.Body).Decode(&input)
		seen <- input
		sendEnvelope(w, 200, nil, []byte(`{"sid":"test"}`))
	})
	r := httptest.NewRequest("GET", "https://example.com/ws", nil)
	r.Header.Set("Connection", "Upgrade, X-Private-Hop")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("X-Private-Hop", "must-not-be-forwarded")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	r.Header.Add("Cookie", "session=abc")
	r.Header.Add("Cookie", "csrf=xyz")
	if _, err := app.openSocket(r, r.URL.String()); err != nil {
		t.Fatal(err)
	}
	input := <-seen
	if input.Headers["Cookie"] != "session=abc; csrf=xyz" || input.Headers["X-Private-Hop"] != "" {
		t.Fatal("WebSocket credentials or hop-by-hop headers corrupted", input.Headers)
	}
}
