package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPublicIPNeverBypassesAppsScriptAfterRelayFailure(t *testing.T) {
	s := relaySettings{NetworkMode: "single-ip", GASURL: "https://script.google.com/macros/s/test/exec", AuthKey: "test"}.normalized()
	e := newFrontEngine(s.frontSettings())
	var bypass atomic.Bool
	e.dialOverride = func(ctx context.Context, front *FrontProfile) (net.Conn, error) {
		if front.DialHost != defaultBlackoutIP {
			bypass.Store(true)
		}
		return nil, errors.New("relay unavailable")
	}
	_, _, err := lookupPublicIP(context.Background(), "vpn", e, s)
	if err == nil || bypass.Load() || e.dnsQueries.Load() != 0 {
		t.Fatalf("failed relay must stay failed, with no alternate request: err=%v bypass=%v", err, bypass.Load())
	}
}

func TestRelayRedirectsAreConstrainedInAutomaticMode(t *testing.T) {
	r, _ := http.NewRequest("GET", "https://example.com/steal", nil)
	if err := relayRedirectPolicy(false)(r, nil); err == nil {
		t.Fatal("relay redirect escaped Google in automatic mode")
	}
}

func TestOversizedBudgetReservationDoesNotEraseAnotherBody(t *testing.T) {
	b := newByteBudget(10)
	if err := b.acquire(context.Background(), 20); err != nil {
		t.Fatal(err)
	}
	b.release(15) // The first response now retains a 5-byte body.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := b.acquire(ctx, 6); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("another body was lost from budget accounting: used=%d err=%v", b.used, err)
	}
	b.release(5)
	if b.used != 0 {
		t.Fatalf("budget leaked %d bytes", b.used)
	}
}

func TestRestrictedDNSReturnsExpiredCacheWithoutWaitingForRelay(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	d.addRecord(storedDNSRecord{Host: "offline.example.com", IPs: []string{"8.8.4.4"}, Expires: time.Now().Add(-time.Hour)})
	var calls atomic.Int64
	d.lookupRemote = func(context.Context, string) ([]net.IP, error) { calls.Add(1); return nil, errors.New("offline") }
	ips, err := d.resolve(context.Background(), "offline.example.com")
	if err != nil || len(ips) != 1 || calls.Load() != 0 {
		t.Fatalf("offline cache should be immediate: %v %v calls=%d", ips, err, calls.Load())
	}
}

func TestDNSMalformedQuestionsHaveConsistentHeaders(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	q, _ := buildDNSQuery("example.com")
	for _, bad := range [][]byte{q[:12], q[:len(q)-1], append(append([]byte(nil), q[:12]...), 64, 'x')} {
		a := d.answer(context.Background(), bad)
		if len(a) != 12 || binary.BigEndian.Uint16(a[4:6]) != 0 || a[3]&15 != 1 {
			t.Fatalf("FORMERR advertised a nonexistent question: %x", a)
		}
	}
	q[2] = 0 // RD is unset.
	a := d.answer(context.Background(), q)
	if a[2]&1 != 0 {
		t.Fatal("DNS response fabricated the client's recursion-desired flag")
	}
}

func TestDNSWireParserRejectsMalformedNamesAndAcceptsIPv6(t *testing.T) {
	q, _ := buildDNSQuery("ipv6.example.com")
	q[len(q)-4], q[len(q)-3] = 0, 28
	q[2] |= 0x80
	binary.BigEndian.PutUint16(q[6:8], 1)
	ip := net.ParseIP("2606:4700:4700::1111").To16()
	a := append(q, 0xc0, 0x0c, 0, 28, 0, 1, 0, 0, 0, 60, 0, 16)
	a = append(a, ip...)
	ips, err := parseDNSAnswerIPs(a)
	if err != nil || len(ips) != 1 || !ips[0].Equal(ip) {
		t.Fatalf("AAAA answer lost: %v %v", ips, err)
	}
	bad := append(make([]byte, 12), 0xc0)
	binary.BigEndian.PutUint16(bad[4:6], 1)
	if _, err := parseDNSAnswerIPs(bad); err == nil {
		t.Fatal("truncated compression pointer accepted")
	}
}

func TestMediaSmallFullResponseDoesNotBecomeUnsolicited206(t *testing.T) {
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		sendEnvelope(w, 206, map[string]string{"Content-Range": "bytes 0-3/4"}, []byte("clip"))
	})
	r := httptest.NewRequest("GET", "https://video.example/short.mp4", nil)
	resp, err := app.relay(r, r.URL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Range") != "" {
		t.Fatalf("full browser GET received a synthesized partial response: %d %v", resp.StatusCode, resp.Header)
	}
}

func TestMediaLastModifiedChangeStopsReassembly(t *testing.T) {
	var calls atomic.Int64
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		var input relayRequest
		json.NewDecoder(r.Body).Decode(&input)
		low, high, _ := parseByteRange(input.Headers["Range"])
		modified := "Wed, 02 Dec 2026 00:00:00 GMT"
		if calls.Add(1) > 1 {
			modified = "Wed, 02 Dec 2026 00:00:01 GMT"
		}
		sendEnvelope(w, 206, map[string]string{"Content-Range": contentRange(low, high, 3*mediaChunkBytes), "Last-Modified": modified}, bytes.Repeat([]byte{'x'}, int(high-low+1)))
	})
	r := httptest.NewRequest("GET", "https://video.example/movie.mp4", nil)
	resp, err := app.relay(r, r.URL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("media from different resource versions was concatenated")
	}
}

func TestSocketRejectsReservedOpcodesAndNoncanonicalLengths(t *testing.T) {
	for _, frame := range [][]byte{
		{0x83, 0x80, 0, 0, 0, 0},
		{0x81, 0xfe, 0, 1, 0, 0, 0, 0, 'x'},
		{0x82, 0xff, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 'x'},
	} {
		if _, _, _, err := readSocketFrame(bytes.NewReader(frame)); err == nil {
			t.Fatalf("invalid frame accepted: %x", frame)
		}
	}
}

func TestSocketCallChecksWorkerStatus(t *testing.T) {
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		sendEnvelope(w, 502, nil, []byte(`{"closed":false}`))
	})
	if _, err := app.socketCall(context.Background(), socketEnvelope{Action: "ws-poll"}); err == nil {
		t.Fatal("Worker HTTP failure treated as an empty successful socket poll")
	}
}

func maskedFrame(op byte, data []byte) []byte {
	frame := []byte{0x80 | op, 0x80 | byte(len(data)), 1, 2, 3, 4}
	for i, b := range data {
		frame = append(frame, b^byte(i%4+1))
	}
	return frame
}

func TestSocketLoopRelaysMessagesAndReleasesSession(t *testing.T) {
	var sent atomic.Bool
	closed := make(chan struct{}, 1)
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		var input socketEnvelope
		json.NewDecoder(r.Body).Decode(&input)
		reply := socketReply{Session: "test-session"}
		switch input.Action {
		case "ws-send":
			if input.Sequence == 1 && input.Type == "text" && input.Data == base64.StdEncoding.EncodeToString([]byte("hello")) {
				sent.Store(true)
			}
		case "ws-poll":
			if input.Ack == 0 {
				reply.Events = []socketEvent{{Sequence: 1, Type: "text", Data: base64.StdEncoding.EncodeToString([]byte("reply"))}}
			} else {
				<-r.Context().Done()
				return
			}
		case "ws-close":
			closed <- struct{}{}
		}
		data, _ := json.Marshal(reply)
		sendEnvelope(w, 200, nil, data)
	})
	server, browser := net.Pipe()
	defer browser.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.socketLoop(server, bufio.NewReader(server), httptest.NewRequest("GET", "https://example.com/ws", nil), "https://example.com/ws", socketReply{Session: "test-session"})
	}()
	browser.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := browser.Write(maskedFrame(1, []byte("hello"))); err != nil {
		t.Fatal(err)
	}
	response := make([]byte, 7)
	if _, err := io.ReadFull(browser, response); err != nil || !strings.HasSuffix(string(response), "reply") {
		t.Fatalf("reply: %x %v", response, err)
	}
	for limit := time.Now().Add(time.Second); !sent.Load() && time.Now().Before(limit); {
		time.Sleep(time.Millisecond)
	}
	if !sent.Load() {
		t.Fatal("browser message never reached the relay")
	}
	browser.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("WebSocket goroutines did not stop")
	}
	select {
	case <-closed:
	default:
		t.Fatal("Worker session leaked")
	}
}

func newRecheckUI(t *testing.T, mode string) *clientUI {
	t.Helper()
	s := settingsFromDefaults("127.0.0.1:5555", "https://script.google.com/macros/s/test/exec", "test-key")
	s.NetworkMode = mode
	s = s.normalized()
	ui := &clientUI{defaults: s, settingsFile: filepath.Join(t.TempDir(), "settings.json"), controller: &proxyController{}}
	ui.dns = newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	ui.network = newNetworkMonitor(ui)
	return ui
}

func TestDiagnosticPayloadCannotRelaxForcedRoute(t *testing.T) {
	for _, mode := range []string{"single-ip", "blackout"} {
		ui := newRecheckUI(t, mode)
		incoming := relaySettings{NetworkMode: "auto", BlackoutMode: false, FrontSNI: "other.example", FrontDialHost: "1.1.1.1", GoogleEdgeIPs: []string{"1.1.1.1"}, Standalone: true}
		got := ui.constrainRequestSettings(incoming)
		if got.NetworkMode != mode || !got.BlackoutMode || got.GoogleEdgeIPs[0] != defaultBlackoutIP || got.Standalone || got.FrontSNI != "www.google.com" {
			t.Fatalf("diagnostic changed the active route: %+v", got)
		}
	}
}

func TestStaleNetworkScanCannotChangeRouteAndRestartRetainsDetection(t *testing.T) {
	ui := newRecheckUI(t, "auto")
	ui.network.generation = 2
	state := networkSnapshot{Mode: "auto", Restricted: true, State: "blackout", Edges: []radarHit{{IP: "216.239.34.120", LatencyMS: 1}}}
	if ui.network.apply(1, state) {
		t.Fatal("stale generation changed route")
	}
	if !ui.network.apply(2, state) {
		t.Fatal("current detection was not applied")
	}
	engine := ui.controller.buildEngine(ui.currentSettings())
	locked, ips := engine.networkRoute()
	if !locked || len(ips) != 1 || ips[0] != "216.239.34.120" {
		t.Fatalf("restart lost detection: %t %v", locked, ips)
	}
	ui.defaults.NetworkMode = "single-ip"
	if ui.network.apply(2, state) {
		t.Fatal("old-mode results changed single-IP route")
	}
}

func TestDNSBackgroundRefreshDoesNotMistakeStaleAnswerForSuccess(t *testing.T) {
	ui := newRecheckUI(t, "single-ip")
	d := ui.dns
	t.Cleanup(func() { _ = d.save() })
	d.addRecord(storedDNSRecord{Host: "offline.example.com", IPs: []string{"8.8.4.4"}, Expires: time.Now().Add(-time.Hour)})
	d.lookupRemote = func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("1.1.1.1")}, nil }
	if _, err := d.refreshHost(context.Background(), "offline.example.com"); err != nil {
		t.Fatal(err)
	}
	ips, ok := d.lookup("offline.example.com", false)
	if !ok || ips[0].String() != "1.1.1.1" {
		t.Fatalf("background refresh reused stale data: %v", ips)
	}
}

func TestSettingsBackupIncludesAndRestoresRelayHistory(t *testing.T) {
	ui := newRecheckUI(t, "single-ip")
	ui.relayHistory = []string{"https://script.google.com/macros/s/remembered/exec"}
	req := httptest.NewRequest("POST", "http://127.0.0.1:5560/api/settings/export", strings.NewReader(`{}`))
	req.Header.Set("Origin", "http://127.0.0.1:5560")
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	ui.ServeHTTP(recorder, req)
	var backup struct {
		Export savedGUIState `json:"export"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &backup); err != nil {
		t.Fatal(err)
	}
	if len(backup.Export.RelayHistory) != 1 {
		t.Fatalf("history missing from backup: %s", recorder.Body.String())
	}
	other := newRecheckUI(t, "single-ip")
	if _, _, err := other.restoreSettings(backup.Export.Settings, nil, builtInProfileID, backup.Export.RelayHistory...); err != nil {
		t.Fatal(err)
	}
	if len(loadRelayHistory(other.settingsFile)) != 2 {
		t.Fatal("history was not restored to disk")
	}
}

func TestSocketHeartbeatStopsWhenSessionIsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	var pings atomic.Int64
	go func() {
		done <- socketHeartbeat(ctx, time.Millisecond, func(op byte, _ []byte) error {
			if op == 9 {
				pings.Add(1)
				cancel()
			}
			return nil
		})
	}()
	select {
	case err := <-done:
		if err != nil || pings.Load() == 0 {
			t.Fatalf("heartbeat failed: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("heartbeat goroutine leaked")
	}
}

func TestDNSListenRejectsNonNumericAndOutOfRangePorts(t *testing.T) {
	for _, address := range []string{"127.0.0.1:http", "127.0.0.1:65536", "127.0.0.1:-1", "127.0.0.1:0"} {
		s := relaySettings{DNSListen: address}.normalized()
		if err := s.validateNetwork(); err == nil {
			t.Fatalf("invalid listener accepted: %s", address)
		}
	}
}

func TestStandaloneWebSocketUsesItsFrontedSocketWithoutAppsScript(t *testing.T) {
	ca := newCAManager(t.TempDir(), "", "")
	if _, err := ca.Generate(""); err != nil {
		t.Fatal(err)
	}
	root, key, _, _ := ca.Load(false)
	certs := &proxyApp{caCert: root, caKey: key}
	leaf, err := certs.issueHostCert("www.google.com")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(time.Second))
		if socketHandshake(rw.Writer, r, "") != nil || rw.Flush() != nil {
			return
		}
		op, _, data, err := readSocketFrame(rw.Reader)
		if err != nil {
			return
		}
		_ = writeSocketFrame(conn, op, data)
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}, NextProtos: []string{"http/1.1"}}
	server.StartTLS()
	defer server.Close()
	e := newFrontEngine(frontSettings{Fronts: builtInFronts()})
	e.rootCAs = x509.NewCertPool()
	e.rootCAs.AddCert(root)
	e.dialOverride = func(ctx context.Context, _ *FrontProfile) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}
	p := &proxyApp{engine: e, standalone: true, scriptURL: "must-not-be-used"}
	r := httptest.NewRequest("GET", "https://example.com/ws", nil)
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	conn, reader, headers, err := p.openStandaloneSocket(r, r.URL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	if headers.Get("Upgrade") != "websocket" {
		t.Fatal(headers)
	}
	if _, err := conn.Write(maskedFrame(1, []byte("hello"))); err != nil {
		t.Fatal(err)
	}
	frame := make([]byte, 7)
	if _, err := io.ReadFull(reader, frame); err != nil || !bytes.Equal(frame, []byte{0x81, 5, 'h', 'e', 'l', 'l', 'o'}) {
		t.Fatalf("standalone echo failed: %x %v", frame, err)
	}
	e.setNetworkRoute(true, []string{defaultBlackoutIP})
	if c, _, _, err := p.openStandaloneSocket(r, r.URL.String()); err == nil {
		c.Close()
		t.Fatal("standalone socket bypassed blackout route")
	}
}

func TestStandaloneSocketBridgeClosesBothDirectionsOnStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	browserPeer, browser := net.Pipe()
	upstream, origin := net.Pipe()
	defer browserPeer.Close()
	defer origin.Close()
	p := &proxyApp{baseCtx: ctx}
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.bridgeStandaloneSocket(browser, bufio.NewReader(browser), upstream, bufio.NewReader(upstream))
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("standalone socket remained alive after Stop")
	}
}

func TestForcedModeAPIRejectsDirectProbeAndStandaloneOverride(t *testing.T) {
	ui := newRecheckUI(t, "single-ip")
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{"/api/public-ip", `{"route":"direct","settings":{"networkMode":"auto","blackoutMode":false}}`, http.StatusConflict},
		{"/api/start", `{"networkMode":"auto","standalone":true}`, http.StatusBadRequest},
	} {
		r := httptest.NewRequest("POST", "http://127.0.0.1:5560"+tc.path, strings.NewReader(tc.body))
		r.Header.Set("Origin", "http://127.0.0.1:5560")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		ui.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("%s returned %d: %s", tc.path, w.Code, w.Body.String())
		}
	}
}

func TestEmbeddedDNSSeedContainsValidatedGlobalDomains(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	records := d.snapshot()
	if len(records) < 200 {
		t.Fatalf("offline seed has only %d domains", len(records))
	}
	for _, r := range records {
		if !globalDNSHost(r.Host) {
			t.Fatal(r.Host)
		}
		for _, raw := range r.IPs {
			if !publicDNSIP(net.ParseIP(raw)) {
				t.Fatalf("invalid seed IP for %s", r.Host)
			}
		}
	}
	t.Logf("Embedded DNS: %d validated domains; refresh manifest: %d unique domains", len(records), len(uniqueStrings(seedDomains)))
}
