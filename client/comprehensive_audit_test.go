package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHeadlessControlProxyDoesNotRequireGUIController(t *testing.T) {
	s := settingsFromDefaults(defaultBrowserProxy, "https://script.google.com/macros/s/test/exec", "test")
	ui := &clientUI{defaults: s}
	p, cleanup, err := ui.controlProxy(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if p.scriptURL != s.GASURL || p.key != s.AuthKey {
		t.Fatal("headless relay lost its configuration")
	}
}

func TestCanceledDNSLeaderDoesNotFailOtherCallers(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	t.Cleanup(func() { _ = d.save() })
	started := make(chan struct{})
	var calls atomic.Int64
	d.lookupRemote = func(ctx context.Context, _ string) ([]net.IP, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return []net.IP{net.ParseIP("1.1.1.1")}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	leader := make(chan error, 1)
	go func() { _, err := d.refreshHost(ctx, "leader.example.com"); leader <- err }()
	<-started
	waiting, done := make(chan struct{}, 1), make(chan error, 1)
	go func() {
		ips, err := d.refreshHost(&dnsWaitContext{Context: context.Background(), entered: waiting}, "leader.example.com")
		if err == nil && (len(ips) != 1 || ips[0].String() != "1.1.1.1") {
			err = errors.New("waiter received no usable answer")
		}
		done <- err
	}()
	<-waiting
	cancel()
	if err := <-leader; !errors.Is(err, context.Canceled) {
		t.Fatal("leader lost cancellation", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal("canceling one browser lookup failed a different caller", err)
		}
	case <-time.After(time.Second):
		t.Fatal("surviving DNS caller did not recover")
	}
}

func TestDNSImportCombinesSeparateAddressRecords(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	_, err := d.importJSON([]byte(`[{"host":"MULTI.example.com","ips":["1.1.1.1"]},{"host":"multi.example.com.","ips":["8.8.8.8"]},{"host":"multi.example.com","ips":["2606:4700:4700::1111"]}]`))
	if err != nil {
		t.Fatal(err)
	}
	ips, ok := d.lookup("multi.example.com", false)
	if !ok || len(ips) != 3 {
		t.Fatalf("separate Windows A/AAAA entries overwrote each other: %v", ips)
	}
}

func TestAutomaticDetectionKeepsRunningCustomAnchor(t *testing.T) {
	ui, s := testModeUI(t)
	s.FrontID, s.FrontSNI, s.FrontDialHost = "custom", "www.google.com", "216.239.32.120"
	if _, reply := modePost(t, ui, "/api/start", s); reply["ok"] != true {
		t.Fatal(reply)
	}
	s.GoogleEdgeIPs = []string{defaultBlackoutIP}
	ui.controller.adoptAutomaticDetection(s)
	_, ips := ui.controller.engineSnapshot().networkRoute()
	if len(ips) == 0 || ips[0] != s.FrontDialHost {
		t.Fatal("starting network detection temporarily discarded the manual anchor", ips)
	}
}

func TestFailedStartDoesNotPublishAnUnstartedEngine(t *testing.T) {
	ui, s := testModeUI(t)
	old := newFrontEngine(s.frontSettings())
	ui.controller.engine = old
	ln, err := net.Listen("tcp", s.browserAddress())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	s.FrontSNI = "different.example.com"
	if _, _, err := ui.controller.start(s, ui.guiAddress, ui.probeToken, ui); err == nil {
		t.Fatal("start unexpectedly acquired an occupied port")
	}
	if ui.controller.engineSnapshot() != old || ui.controller.snapshot().Running {
		t.Fatal("failed startup published its unstarted configuration")
	}
}

func TestRadarPinOverridesOldAnchorAndInvalidatesScans(t *testing.T) {
	ui, s := testModeUI(t)
	s.FrontID, s.FrontSNI, s.FrontDialHost = "custom", "www.google.com", "216.239.32.120"
	if _, reply := modePost(t, ui, "/api/start", s); reply["ok"] != true {
		t.Fatal(reply)
	}
	ui.network = newNetworkMonitor(ui)
	before := ui.network.generation
	oldRadar := radar
	radar = &radarScan{found: []radarHit{{IP: defaultBlackoutIP}}}
	t.Cleanup(func() { radar = oldRadar })
	if _, reply := modePost(t, ui, "/api/radar/pin", map[string]any{"ip": defaultBlackoutIP}); reply["ok"] != true {
		t.Fatal(reply)
	}
	_, ips := ui.controller.engineSnapshot().networkRoute()
	if len(ips) == 0 || ips[0] != defaultBlackoutIP {
		t.Error("pinning a new edge kept dialing the previous manual edge", ips)
	}
	if ui.network.generation <= before {
		t.Error("a scan started before manual pinning can still overwrite the chosen edges")
	}
	ui.controller.setDetectedRoute("auto", true, []string{"216.239.34.120"})
	_, ips = ui.controller.engineSnapshot().networkRoute()
	if len(ips) == 0 || ips[0] != defaultBlackoutIP {
		t.Error("later detection undid the new explicit pin", ips)
	}
}

func TestSavedEngineForDiagnosticsDoesNotUseStoppedFronting(t *testing.T) {
	ui, s := testModeUI(t)
	ui.ca = ui.controller.ca
	ui.controller.engine = newFrontEngine(standaloneSettings(relaySettings{FrontID: "fastly"}).frontSettings())
	var staleDials atomic.Int64
	ui.controller.engine.dialOverride = func(context.Context, *FrontProfile) (net.Conn, error) {
		staleDials.Add(1)
		return nil, errors.New("stale engine was used")
	}
	s.NetworkMode = "single-ip"
	s = s.normalized()
	if err := ui.saveSettings(s); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // No external network access is needed for this regression.
	ui.runDiagnostics(ctx, "")
	if staleDials.Load() != 0 {
		t.Fatal("stopped-mode diagnostics reused the previous listener's engine")
	}
}

func TestQuitRejectsSubsequentStartAndRelayControls(t *testing.T) {
	ui, s := testModeUI(t)
	if _, reply := modePost(t, ui, "/api/quit", map[string]any{}); reply["ok"] != true {
		t.Fatal(reply)
	}
	code, _ := modePost(t, ui, "/api/start", s)
	if code != http.StatusServiceUnavailable || ui.controller.snapshot().Running {
		t.Error("a queued Start restarted the listener after Quit", code)
	}
	if _, cleanup, err := ui.controlProxy(context.Background()); err == nil {
		cleanup()
		t.Error("Quit still permits new relay control requests")
	}
}

func TestDNSResolutionRetainsCallerCancellation(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := d.resolve(ctx, "missing-canceled.example.com")
	if !errors.Is(err, context.Canceled) {
		t.Fatal("canceled lookup was presented as a configuration failure", err)
	}
}

func TestFailedDNSRefreshCannotPassUsingBundledSeedRecords(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	d.lookupRemote = func(context.Context, string) ([]net.IP, error) {
		return nil, errors.New("relay unavailable")
	}
	if !d.refresh(context.Background()) {
		t.Fatal("refresh did not start")
	}
	d.mu.RLock()
	done := d.refreshDone
	d.mu.RUnlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("failed refresh did not terminate")
		}
	}
	if d.lastRefreshOK.Load() {
		t.Fatal("seed count disguised a failed live refresh")
	}
	if d.freshRecordCount() >= len(d.snapshot()) {
		t.Fatal("expired bundled answers were counted as fresh")
	}
}

func TestHeadlessDNSRefreshRejectsMissingCredentialsBeforeWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dns.json")
	if headlessDNSRefresh(relaySettings{}, path) {
		t.Fatal("headless refresh reported success without relay credentials")
	}
}

type auditDeadlineConn struct {
	net.Conn
	reads atomic.Int64
}

func (c *auditDeadlineConn) SetReadDeadline(deadline time.Time) error {
	if deadline.After(time.Now()) {
		c.reads.Add(1)
	}
	return c.Conn.SetReadDeadline(deadline)
}

func TestFrontedResponseReadsHaveAnIdleDeadline(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	conn := &auditDeadlineConn{Conn: left}
	body := &frontedBody{ReadCloser: io.NopCloser(strings.NewReader("page")), conn: &frontedConn{Conn: conn}, remaining: 4, release: func(bool) {}}
	if _, err := io.ReadAll(body); err != nil {
		t.Fatal(err)
	}
	body.Close()
	if conn.reads.Load() == 0 {
		t.Fatal("a response can stall forever after returning headers")
	}
}

type atomicProxyControl struct{ enabled atomic.Bool }

func (p *atomicProxyControl) Status() (bool, string) { return p.enabled.Load(), "test proxy" }
func (p *atomicProxyControl) Enable(string) error    { p.enabled.Store(true); return nil }
func (p *atomicProxyControl) Disable() error         { p.enabled.Store(false); return nil }

func TestListenerFailureClosesPoolAndRestoresManagedProxy(t *testing.T) {
	ui, s := testModeUI(t)
	proxy := &atomicProxyControl{}
	ui.systemProxy = proxy
	done := make(chan struct{})
	ui.controller.onUnexpectedStop = func() { ui.handleUnexpectedStop(); close(done) }
	if _, reply := modePost(t, ui, "/api/start", s); reply["ok"] != true {
		t.Fatal(reply)
	}
	proxy.enabled.Store(true)
	app, pool := ui.controller.app, ui.controller.pool
	left, right := net.Pipe()
	defer right.Close()
	pool.put("idle", &frontedConn{Conn: left, br: bufio.NewReader(left)})
	ui.controller.listener.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("unexpected listener failure did not finish cleanup")
	}
	if proxy.enabled.Load() || app.baseCtx.Err() == nil || ui.controller.snapshot().Running {
		t.Fatal("listener failure left traffic or its system proxy active")
	}
	right.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := right.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal("failed listener leaked its idle upstream connection", err)
	}
}

func TestConcurrentControllerStartsAndStopsReleaseTheirPort(t *testing.T) {
	ui, s := testModeUI(t)
	if _, err := ui.controller.ca.Generate(""); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		var wg sync.WaitGroup
		wg.Add(2)
		ready := make(chan struct{})
		go func() {
			defer wg.Done()
			<-ready
			_, _, _ = ui.controller.start(s, ui.guiAddress, ui.probeToken, ui)
		}()
		go func() { defer wg.Done(); <-ready; ui.controller.stop(context.Background()) }()
		close(ready)
		wg.Wait()
		ui.controller.stop(context.Background())
		ln, err := net.Listen("tcp", s.browserAddress())
		if err != nil {
			t.Fatalf("iteration %d leaked a listener after Stop: %v", i, err)
		}
		ln.Close()
	}
}

// This test runs the actual control API, listener, CONNECT parser, TLS MITM,
// response framing, and mode transitions. Only the external Apps Script hop
// is replaced with a loopback server; no OS proxy or trust store is changed.
func TestHTTPControlAndBrowserWorkflow(t *testing.T) {
	ui, s := testModeUI(t)
	ui.ca = ui.controller.ca
	ui.logs = &logBuffer{maxLines: 20}
	api := httptest.NewServer(ui)
	defer api.Close()
	ui.guiAddress = strings.TrimPrefix(api.URL, "http://")
	post := func(path string, value any) map[string]any {
		t.Helper()
		data, _ := json.Marshal(value)
		r, _ := http.NewRequest("POST", api.URL+path, strings.NewReader(string(data)))
		r.Header.Set("Origin", api.URL)
		r.Header.Set("Content-Type", "application/json")
		resp, err := api.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var result map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil || resp.StatusCode != 200 || result["ok"] != true {
			t.Fatalf("%s: HTTP %d %v %v", path, resp.StatusCode, result, err)
		}
		return result
	}
	post("/api/start", s)
	app := ui.controller.runningApp()
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request relayRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		sendEnvelope(w, 200, map[string]string{"Content-Type": "text/plain"}, []byte(request.Method+" "+request.URL))
	}))
	defer relay.Close()
	app.scriptURL, app.http = relay.URL, relay.Client()
	ca, _, _, err := ui.ca.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	proxyURL, _ := url.Parse("http://" + ui.controller.browserAddress())
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), TLSClientConfig: &tls.Config{RootCAs: roots}, DisableKeepAlives: false}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	for _, target := range []string{"http://plain.example.com/a", "https://secure.example.com/first", "https://secure.example.com/second"} {
		resp, err := client.Get(target)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || string(body) != "GET "+target {
			t.Fatal("browser response corrupted", string(body), err)
		}
	}
	post("/api/fronting/start", s)
	if ui.controller.snapshot().Mode != "fronting" || app.baseCtx.Err() == nil {
		t.Fatal("mode transition left relay traffic alive")
	}
	post("/api/fronting/stop", map[string]any{})
	if ui.controller.snapshot().Running {
		t.Fatal("fronting listener did not stop")
	}
	post("/api/start", s)
	post("/api/stop", map[string]any{})
}
