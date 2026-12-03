package main

import (
	"bufio"
	"context"
	"errors"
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

func TestForgettingUploadedCertificateAfterRestartDeletesPrivateKey(t *testing.T) {
	ca, _, _ := testCAPair(t)
	original := ca.Status().Fingerprint
	_, cert, key := testCAPair(t)
	path, err := ca.Import(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	restarted := newCAManager(ca.dir, "", "")
	if err := restarted.Forget(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("forgotten CA private key directory remains on disk after restart: %v", err)
	}
	if got := restarted.Status(); got.Uploaded || got.Fingerprint != original {
		t.Fatalf("forget did not restore the original CA: %+v", got)
	}
}

func TestCorruptSettingsBackupsNeverOverwriteEarlierCopies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	defaults := settingsFromDefaults(defaultBrowserProxy, "", "")
	const copies = 5
	for i := 0; i < copies; i++ {
		if err := os.WriteFile(path, []byte("invalid settings "+strings.Repeat("x", i)), 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := loadSavedState(path, defaults); err != nil {
			t.Fatal(err)
		}
	}
	backups, err := filepath.Glob(path + ".corrupt-*")
	if err != nil || len(backups) != copies {
		t.Fatalf("corrupt settings backups were overwritten: got %d, want %d; %v", len(backups), copies, err)
	}
	seen := map[string]bool{}
	for _, backup := range backups {
		data, err := os.ReadFile(backup)
		if err != nil {
			t.Fatal(err)
		}
		seen[string(data)] = true
	}
	if len(seen) != copies {
		t.Fatal("a distinct unreadable settings file was lost")
	}
}

func TestStandaloneResponsesStripHopHeadersAndAlternativeServices(t *testing.T) {
	app := &proxyApp{engine: newFrontEngine(frontSettings{})}
	app.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200, ContentLength: 4, Body: io.NopCloser(strings.NewReader("page")),
			Header: http.Header{
				"Connection": {"keep-alive, X-Origin-Hop"}, "X-Origin-Hop": {"private hop value"},
				"Keep-Alive": {"timeout=10"}, "Alt-Svc": {`h3=":443"`},
				"Content-Type": {"text/plain"}, "Set-Cookie": {"a=1", "b=2"},
			},
		}, nil
	})}
	r := httptest.NewRequest("GET", "https://example.com/", nil)
	resp, err := app.standaloneRoundTrip(r, r.URL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	for _, name := range []string{"Connection", "X-Origin-Hop", "Keep-Alive", "Alt-Svc"} {
		if value := resp.Header.Get(name); value != "" {
			t.Errorf("standalone response exposed %s: %s", name, value)
		}
	}
	if resp.Header.Get("Content-Type") != "text/plain" || len(resp.Header.Values("Set-Cookie")) != 2 {
		t.Fatal("end-to-end response headers were lost")
	}
}

func TestProxyAbortsIncompleteStream(t *testing.T) {
	app := &proxyApp{standalone: true, engine: newFrontEngine(frontSettings{})}
	app.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), ContentLength: -1,
			Body: io.NopCloser(io.MultiReader(strings.NewReader(strings.Repeat("x", 8192)), recheckFailureBody{errors.New("origin stream failed")}))}, nil
	})}
	server := httptest.NewServer(app)
	defer server.Close()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(conn, "GET https://example.com/download HTTP/1.1\r\nHost: example.com\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: "GET"})
	if err != nil {
		t.Fatal("proxy did not send the first part of the response", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if len(data) != 8192 || err == nil {
		t.Fatalf("truncated stream was reported as a complete download: bytes=%d error=%v", len(data), err)
	}
}

func TestFrontingReusesCompletelyReadChunkedMediaConnections(t *testing.T) {
	s := standaloneSettings(relaySettings{FrontID: "google"})
	e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.(http.Flusher).Flush()
		io.WriteString(w, "video bytes")
	})
	dial := e.dialOverride
	var calls atomic.Int64
	e.dialOverride = func(ctx context.Context, front *FrontProfile) (net.Conn, error) {
		calls.Add(1)
		return dial(ctx, front)
	}
	pool := newFrontTransport(e, "google")
	defer pool.CloseIdleConnections()
	for i := 0; i < 3; i++ {
		r, _ := http.NewRequest("GET", "https://video.example/chunk", nil)
		resp, err := pool.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(data) != "video bytes" {
			t.Fatal("chunked media was corrupted", string(data), err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("streamed media pays a TLS handshake for every segment: dials=%d", calls.Load())
	}
}

func TestFrontingNeverPoolsTruncatedChunkedResponses(t *testing.T) {
	s := standaloneSettings(relaySettings{FrontID: "google"})
	e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) {
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		io.WriteString(rw, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nabc")
		rw.Flush()
	})
	pool := newFrontTransport(e, "google")
	defer pool.CloseIdleConnections()
	r, _ := http.NewRequest("GET", "https://video.example/chunk", nil)
	resp, err := pool.RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err == nil {
		t.Fatal("truncated chunked response was reported as complete")
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if len(pool.idle) != 0 {
		t.Fatal("a truncated chunked socket was returned to the idle pool")
	}
}

func TestProxyDeliversServerSentEventsBeforeStreamEnds(t *testing.T) {
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	app := &proxyApp{standalone: true, engine: newFrontEngine(frontSettings{})}
	app.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, ContentLength: -1, Body: reader}, nil
	})}
	server := httptest.NewServer(app)
	defer server.Close()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	io.WriteString(conn, "GET https://example.com/events HTTP/1.1\r\nHost: example.com\r\n\r\n")
	written := make(chan struct{})
	go func() { writer.Write([]byte("data: live update\n\n")); close(written) }()
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: "GET"})
	if err != nil {
		writer.Close()
		<-written
		t.Fatal("an open event stream is buffered instead of delivered", err)
	}
	defer resp.Body.Close()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	writer.Close()
	<-written
	if err != nil || line != "data: live update\n" {
		t.Fatal("live event did not reach the browser before stream close", line, err)
	}
}
