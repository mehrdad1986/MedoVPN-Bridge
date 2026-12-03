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
	"time"
)

type cancelErrorBody struct{ cancel context.CancelFunc }

func (b *cancelErrorBody) Read([]byte) (int, error) { b.cancel(); return 0, net.ErrClosed }
func (b *cancelErrorBody) Close() error             { return nil }

func TestCanceledRelaySocketIsReportedAsCancellation(t *testing.T) {
	for _, bodyFailure := range []bool{false, true} {
		t.Run(map[bool]string{false: "headers", true: "body"}[bodyFailure], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var calls atomic.Int64
			app := &proxyApp{scriptURL: "https://script.google.com/macros/s/test/exec", key: "test", metrics: &relayMetrics{}, baseCtx: context.Background()}
			app.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				if !bodyFailure {
					cancel()
					return nil, net.ErrClosed
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: -1, Body: &cancelErrorBody{cancel}}, nil
			})}
			r, _ := http.NewRequestWithContext(ctx, "GET", "https://claude.ai/public-test", nil)
			_, err := app.relayBuffered(r, r.URL.String())
			if !errors.Is(err, context.Canceled) {
				t.Fatal("browser cancellation was presented as a relay failure", err)
			}
			if calls.Load() != 1 || app.metrics.snapshot().FailureCount != 0 {
				t.Fatal("canceled request was retried or degraded relay health")
			}
		})
	}
}

func TestUncanceledClosedRelaySocketIsStillAFailure(t *testing.T) {
	app := &proxyApp{scriptURL: "https://script.google.com/macros/s/test/exec", key: "test", metrics: &relayMetrics{}, baseCtx: context.Background()}
	app.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, net.ErrClosed
	})}
	r, _ := http.NewRequest("POST", "https://example.com/", nil)
	_, err := app.relayBuffered(r, r.URL.String())
	if err == nil || errors.Is(err, context.Canceled) || !errors.Is(err, net.ErrClosed) || app.metrics.snapshot().FailureCount != 1 {
		t.Fatal("a real socket failure was hidden as a browser cancellation", err)
	}
}

func TestAnchorDNSUsesRelayInsteadOfDirectDoH(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	t.Cleanup(func() { _ = d.save() })
	var relayed, direct atomic.Int64
	d.lookupRemote = func(context.Context, string) ([]net.IP, error) {
		relayed.Add(1)
		return []net.IP{net.ParseIP("1.1.1.1")}, nil
	}
	e := newFrontEngine(frontSettings{Fronts: builtInFronts()})
	e.dnsStore = d
	e.dialOverride = func(context.Context, *FrontProfile) (net.Conn, error) {
		direct.Add(1)
		return nil, errors.New("direct DNS is forbidden")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	ips, err := e.resolveHost(ctx, "relay-only-anchor.example.com")
	if err != nil || len(ips) != 1 || ips[0].String() != "1.1.1.1" || relayed.Load() != 1 || direct.Load() != 0 {
		t.Fatalf("DNS escaped the relay: ips=%v relay=%d direct=%d error=%v", ips, relayed.Load(), direct.Load(), err)
	}
}

func TestAnchorDNSWithoutRelayDoesNotFallBackToNetwork(t *testing.T) {
	e := newFrontEngine(frontSettings{Fronts: builtInFronts()})
	var direct atomic.Int64
	e.dialOverride = func(context.Context, *FrontProfile) (net.Conn, error) {
		direct.Add(1)
		return nil, errors.New("no direct DNS")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := e.resolveHost(ctx, "missing-relay-anchor.example.com")
	if !errors.Is(err, context.Canceled) || direct.Load() != 0 {
		t.Fatal("a canceled/unsupported DNS lookup tried a direct provider", direct.Load(), err)
	}
	_, err = e.resolveHost(context.Background(), "missing-relay-anchor.example.com")
	if err == nil || direct.Load() != 0 || !strings.Contains(err.Error(), "disabled") {
		t.Fatal("a missing relay DNS service fell back to the network", direct.Load(), err)
	}
}

func TestMiniDNSFallsBackToOnePortForBothProtocols(t *testing.T) {
	busy, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	d.put("fallback.example.com", []net.IP{net.ParseIP("1.1.1.1")}, "test")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := d.startPreferredServer(ctx, busy.LocalAddr().String()); err != nil {
		t.Fatal(err)
	}
	address, listening := d.listenerStatus()
	if !listening || address == busy.LocalAddr().String() || address != d.udp.LocalAddr().String() {
		t.Fatal("DNS fallback did not bind UDP and TCP to the same free port", address)
	}
	query, _ := buildDNSQuery("fallback.example.com")
	conn, err := net.DialTimeout("udp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	conn.Write(query)
	data := make([]byte, 512)
	n, err := conn.Read(data)
	if err != nil || validateDNSReply(query, data[:n]) != nil {
		t.Fatal("fallback DNS server did not answer", err)
	}
	assertMiniDNSTCPAnswer(t, address, query)
}

func assertMiniDNSTCPAnswer(t *testing.T, address string, query []byte) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	var frame [2]byte
	binary.BigEndian.PutUint16(frame[:], uint16(len(query)))
	if _, err := conn.Write(append(frame[:], query...)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, frame[:]); err != nil {
		t.Fatal(err)
	}
	answer := make([]byte, int(binary.BigEndian.Uint16(frame[:])))
	if _, err := io.ReadFull(conn, answer); err != nil || validateDNSReply(query, answer) != nil {
		t.Fatal("fallback DNS TCP server did not answer", err)
	}
}

func TestMiniDNSFallsBackWhenTCPPortIsOccupied(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	d.put("tcp-fallback.example.com", []net.IP{net.ParseIP("1.1.1.1")}, "test")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := d.startPreferredServer(ctx, busy.Addr().String()); err != nil {
		t.Fatal(err)
	}
	address, listening := d.listenerStatus()
	if !listening || address == busy.Addr().String() || address != d.udp.LocalAddr().String() {
		t.Fatal("TCP conflict left DNS on different ports or unbound", address)
	}
	query, _ := buildDNSQuery("tcp-fallback.example.com")
	assertMiniDNSTCPAnswer(t, address, query)
}

func TestResolverStatusExplainsProviderAndRoute(t *testing.T) {
	ui, s := testModeUI(t)
	s.PreferredDoH = "https://dns.google/dns-query"
	ui.defaults = s
	status := ui.resolverStatus(false)
	if status["activeDoH"] != s.PreferredDoH || status["directDNS"] != false || !strings.Contains(status["route"].(string), "Apps Script") {
		t.Fatal("DNS display does not identify the effective provider and route", status)
	}
	if _, reply := modePost(t, ui, "/api/fronting/start", s); reply["ok"] != true {
		t.Fatal(reply)
	}
	status = ui.resolverStatus(false)
	if status["mode"] != "standalone-fronted" || !strings.Contains(status["activeDoH"].(string), "dns.google") {
		t.Fatal("standalone mode claims the stopped relay is resolving names", status)
	}
}

func TestStandaloneDNSNeverUsesStoppedRelay(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	var calls atomic.Int64
	d.lookupRemote = func(context.Context, string) ([]net.IP, error) {
		calls.Add(1)
		return nil, errors.New("relay is stopped")
	}
	s := standaloneSettings(relaySettings{})
	e := newFrontEngine(s.frontSettings())
	e.dnsStore = d
	e.dialOverride = func(context.Context, *FrontProfile) (net.Conn, error) {
		return nil, errors.New("fronted DNS is offline")
	}
	_, err := e.resolveHost(context.Background(), "not-cached-standalone.example.com")
	if err == nil || calls.Load() != 0 {
		t.Fatal("standalone mode attempted a relay DNS query", calls.Load(), err)
	}
}

func TestRemoteForbiddenResponseIsPreservedAndExplained(t *testing.T) {
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		sendEnvelope(w, 403, map[string]string{"Content-Type": "text/html", "Cf-Mitigated": "challenge"}, []byte("<title>Just a moment...</title>"))
	})
	r, _ := http.NewRequest("GET", "https://claude.ai/", nil)
	resp, err := app.relayBuffered(r, r.URL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 403 || !strings.Contains(string(data), "Just a moment") {
		t.Fatal("origin denial was replaced or hidden")
	}
	last := app.destinationStatus()
	if last.Status != 403 || last.Host != "claude.ai" || !strings.Contains(last.Message, "challenge") {
		t.Fatal("origin challenge is indistinguishable from a broken relay", last)
	}
}

func TestDNSProviderSaveIsScopedAndSurvivesDetection(t *testing.T) {
	ui, before := testModeUI(t)
	provider := "https://dns.google/dns-query"
	code, result := modePost(t, ui, "/api/dns/provider", map[string]any{"provider": provider, "gasURL": "invalid draft", "browserPort": -1})
	if code != 200 || result["ok"] != true {
		t.Fatal("provider save failed", code, result)
	}
	if got := ui.currentSettings(); got.PreferredDoH != provider || got.GASURL != before.GASURL || got.BrowserPort != before.BrowserPort {
		t.Fatal("provider save changed unrelated settings")
	}
	ui.persistDetectedEdges([]string{defaultBlackoutIP}, dohProviders[0])
	saved, _, _, err := loadSavedState(ui.settingsFile, before)
	if err != nil || saved.PreferredDoH != provider || ui.currentSettings().PreferredDoH != provider {
		t.Fatal("a stale detector result overwrote the selected relay DNS provider", err)
	}
	code, _ = modePost(t, ui, "/api/dns/provider", map[string]any{"provider": "https://unlisted.example.com/dns-query"})
	if code != 400 || ui.currentSettings().PreferredDoH != provider {
		t.Fatal("invalid provider was saved")
	}
}

func TestRelayLogsRedactSignedURLsAndDeploymentIDs(t *testing.T) {
	const raw = "https://user:password@example.com/api/organizations/550e8400-e29b-41d4-a716-446655440000/video?token=private-token#private-fragment"
	message := safeErrorMessage(errors.New("GET " + raw + ": failed via https://script.google.com/macros/s/private-deployment/exec?key=private-key"))
	for _, secret := range []string{"user", "password", "550e8400", "private-token", "private-fragment", "private-deployment", "private-key"} {
		if strings.Contains(message, secret) {
			t.Fatal("sensitive URL details leaked into relay logs")
		}
	}
	if !strings.Contains(message, "example.com") || !strings.Contains(message, "script.google.com") {
		t.Fatal("sanitized logs lost the diagnostic hostnames", message)
	}
}

func TestEmptyRelayedDNSAnswerRecordsFailure(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	d.lookupRemote = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("127.0.0.1")}, nil
	}
	_, err := d.refreshHost(context.Background(), "empty-answer.example.com")
	if !errors.Is(err, errNoRecords) || d.remoteQueries.Load() != 1 || d.remoteFailures.Load() != 1 || d.lastError.Load() == "" {
		t.Fatal("an unusable remote DNS answer was reported as healthy", err)
	}
}

func TestMiniDNSCanceledAndDuplicateStartsLeaveListenerIntact(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.startPreferredServer(canceled, "127.0.0.1:0"); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled DNS startup bound a port", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := d.startPreferredServer(ctx, "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	address, _ := d.listenerStatus()
	if err := d.startPreferredServer(ctx, "127.0.0.1:0"); err == nil {
		t.Fatal("duplicate DNS listener started")
	}
	if actual, on := d.listenerStatus(); !on || actual != address || d.listenNotice != "" {
		t.Fatal("duplicate startup changed the active DNS listener")
	}
}
