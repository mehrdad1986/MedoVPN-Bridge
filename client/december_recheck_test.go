package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type recheckClosedConn struct {
	net.Conn
	closed atomic.Bool
}

func (c *recheckClosedConn) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

func TestCanceledConnectionCannotReturnToIdlePool(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		name := "cancellation-already-started"
		if stopped {
			name = "cancellation-successfully-detached"
		}
		t.Run(name, func(t *testing.T) {
			left, right := net.Pipe()
			defer left.Close()
			defer right.Close()
			conn := &recheckClosedConn{Conn: left}
			var reusable bool
			var releases int
			var stopCalls int
			body := &frontedBody{
				ReadCloser: io.NopCloser(strings.NewReader("")),
				conn:       &frontedConn{Conn: conn}, remaining: 0,
				stopWatch: func() bool { stopCalls++; return stopped && stopCalls == 1 },
				release:   func(keep bool) { reusable = keep; releases++ },
			}
			if err := body.Close(); err != nil {
				t.Fatal(err)
			}
			if reusable != stopped || conn.closed.Load() == stopped {
				t.Fatalf("connection canceled concurrently with body close was pooled: stopped=%t reusable=%t closed=%t", stopped, reusable, conn.closed.Load())
			}
			body.Close()
			if releases != 1 || stopCalls != 1 || conn.closed.Load() == stopped {
				t.Fatal("closing a response twice touched a connection already handed off")
			}
		})
	}
}

func TestMiniDNSRejectsRepliesWithMissingDeclaredRecords(t *testing.T) {
	for _, code := range []byte{0, 3} {
		for _, section := range []int{8, 10} { // authority and additional
			d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
			t.Cleanup(func() { _ = d.save() })
			d.lookupWireRemote = func(_ context.Context, query []byte) ([]byte, error) {
				var ips []net.IP
				if code == 0 {
					ips = []net.IP{net.ParseIP("1.1.1.1")}
				}
				answer := blackoutDNSReply(query, code, ips...)
				binary.BigEndian.PutUint16(answer[section:section+2], 1)
				return answer, nil // Declared resource record is absent.
			}
			query, _ := buildDNSQuery("missing-record.example.com")
			answer := d.answer(context.Background(), query)
			if answer[3]&15 != 2 || binary.BigEndian.Uint16(answer[6:8]) != 0 {
				t.Errorf("malformed remote DNS was reported as a valid answer: remoteCode=%d section=%d returnedCode=%d", code, section, answer[3]&15)
			}
			if _, cached := d.lookup("missing-record.example.com", true); cached {
				t.Error("an incomplete DNS reply populated the saved cache")
			}
		}
	}
}

func TestMiniDNSRejectsAmbiguousQuestionBeforeUsingCache(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	d.put("packed.label.example.com", []net.IP{net.ParseIP("1.1.1.1")}, "test")
	query, _ := buildDNSQuery("packed.label.example.com")
	bad := append([]byte(nil), query[:12]...)
	bad = append(bad, byte(len("packed.label")))
	bad = append(bad, "packed.label"...)
	bad = append(bad, 7)
	bad = append(bad, "example"...)
	bad = append(bad, 3, 'c', 'o', 'm', 0, 0, 1, 0, 1)
	answer := d.answer(context.Background(), bad)
	if answer[3]&15 != 1 || binary.BigEndian.Uint16(answer[4:6]) != 0 || len(answer) != 12 {
		t.Fatal("a literal dot within one label was mistaken for a cached multi-label hostname")
	}
}

func TestDNSReplyValidationKeepsCompleteAuthorityAndOPTRecords(t *testing.T) {
	query, _ := buildDNSQuery("negative.example.com")
	answer := blackoutDNSReply(query, 3)
	binary.BigEndian.PutUint16(answer[8:10], 1)
	binary.BigEndian.PutUint16(answer[10:12], 1)
	answer = append(answer, followupDNSRecord([]byte{0xc0, 0x0c}, 2, followupDNSName("ns.example.com"))...)
	answer = append(answer, 0, 0, 41, 4, 208, 0, 0, 0, 0, 0, 0)
	if err := validateDNSReply(query, answer); err != nil {
		t.Fatal("complete authority and EDNS records were rejected", err)
	}
}

func TestStandaloneCancellationDoesNotRecordRelayFailure(t *testing.T) {
	for _, duringBody := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		app := &proxyApp{engine: newFrontEngine(frontSettings{}), metrics: &relayMetrics{}}
		app.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			if !duringBody {
				cancel()
				return nil, net.ErrClosed
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), ContentLength: -1, Body: &cancelErrorBody{cancel}}, nil
		})}
		request, _ := http.NewRequestWithContext(ctx, "GET", "https://example.com/", nil)
		response, err := app.standaloneRoundTrip(request, request.URL.String())
		if err == nil {
			_, err = response.Body.Read(make([]byte, 1))
			response.Body.Close()
		}
		cancel()
		if !errors.Is(err, context.Canceled) || app.metrics.snapshot().FailureCount != 0 {
			t.Errorf("normal standalone cancellation was classified as a connection failure: body=%t error=%v failures=%d", duringBody, err, app.metrics.snapshot().FailureCount)
		}
	}
}

type recheckFailureBody struct{ err error }

func (b recheckFailureBody) Read([]byte) (int, error) { return 0, b.err }
func (b recheckFailureBody) Close() error             { return nil }

func TestStandaloneRealFailuresRemainFailures(t *testing.T) {
	for _, duringBody := range []bool{false, true} {
		failure := errors.New("genuine upstream failure")
		app := &proxyApp{engine: newFrontEngine(frontSettings{}), metrics: &relayMetrics{}}
		app.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			if !duringBody {
				return nil, failure
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), ContentLength: -1, Body: recheckFailureBody{failure}}, nil
		})}
		request, _ := http.NewRequest("GET", "https://example.com/", nil)
		response, err := app.standaloneRoundTrip(request, request.URL.String())
		if err == nil {
			_, err = response.Body.Read(make([]byte, 1))
			response.Body.Close()
		}
		if !errors.Is(err, failure) || app.metrics.snapshot().FailureCount != 1 {
			t.Errorf("genuine standalone error was hidden as cancellation: body=%t error=%v failures=%d", duringBody, err, app.metrics.snapshot().FailureCount)
		}
	}
}
