package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type auditProxyControl struct {
	enabled, external bool
	address           string
	enables           int
}

func (p *auditProxyControl) Status() (bool, string) { return p.enabled, "test proxy" }
func (p *auditProxyControl) Disable() error         { p.enabled = false; return nil }
func (p *auditProxyControl) Enable(address string) error {
	p.enables++
	if p.external {
		return errors.New("another Windows proxy is enabled")
	}
	p.enabled, p.address = true, address
	return nil
}

func auditFrontEngine(t *testing.T, s relaySettings, handler http.HandlerFunc) *frontEngine {
	t.Helper()
	ca := newCAManager(t.TempDir(), "", "")
	if _, err := ca.Generate(""); err != nil {
		t.Fatal(err)
	}
	root, key, _, err := ca.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	host := s.FrontSNI
	if host == "" {
		host = "www.google.com"
	}
	cert, err := (&proxyApp{caCert: root, caKey: key}).issueHostCert(host)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"http/1.1"}}
	server.StartTLS()
	t.Cleanup(server.Close)
	e := newFrontEngine(s.frontSettings())
	e.rootCAs = x509.NewCertPool()
	e.rootCAs.AddCert(root)
	e.dialOverride = func(ctx context.Context, f *FrontProfile) (net.Conn, error) {
		if f.SNI != host {
			t.Errorf("anchor changed: got %q, want %q", f.SNI, host)
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}
	return e
}

func TestStopAndQuitWorkWithoutSystemProxyManager(t *testing.T) {
	for _, path := range []string{"/api/stop", "/api/fronting/stop", "/api/quit"} {
		t.Run(path, func(t *testing.T) {
			ui, s := testModeUI(t)
			ui.quit = make(chan struct{})
			start := "/api/start"
			if path == "/api/fronting/stop" {
				start = "/api/fronting/start"
			}
			if _, r := modePost(t, ui, start, s); r["ok"] != true {
				t.Fatal(r)
			}
			if code, r := modePost(t, ui, path, map[string]any{}); code != 200 || r["ok"] != true {
				t.Fatal(code, r)
			}
			if ui.controller.snapshot().Mode != "stopped" || ui.relaySuspended.Load() {
				t.Fatal("mode remained active after Stop/Quit")
			}
			if path == "/api/quit" {
				select {
				case <-ui.quit:
				default:
					t.Fatal("Quit did not signal shutdown")
				}
				if _, r := modePost(t, ui, path, map[string]any{}); r["ok"] != true {
					t.Fatal(r)
				}
			}
		})
	}
}

func TestAbsentSystemProxyControlReturnsServiceUnavailable(t *testing.T) {
	ui, _ := testModeUI(t)
	if code, _ := modePost(t, ui, "/api/system-proxy", map[string]any{"enabled": false}); code != 503 {
		t.Fatal(code)
	}
}

func TestManuallyConnectedManagedProxySurvivesModeSwitch(t *testing.T) {
	ui, s := testModeUI(t)
	proxy := &auditProxyControl{}
	ui.systemProxy = proxy
	modePost(t, ui, "/api/start", s)
	proxy.enabled = true // User clicked Connect while automatic proxy was off.
	if _, r := modePost(t, ui, "/api/fronting/start", s); r["ok"] != true {
		t.Fatal(r)
	}
	if !proxy.enabled || proxy.enables != 1 || proxy.address != ui.controller.browserAddress() {
		t.Fatalf("manual browser connection lost during switch: %+v", proxy)
	}
}

func TestUnmanagedWindowsProxyIsPreservedAndErrorsAreReported(t *testing.T) {
	ui, s := testModeUI(t)
	proxy := &auditProxyControl{external: true}
	ui.systemProxy = proxy
	modePost(t, ui, "/api/start", s)
	if proxy.enables != 0 || !proxy.external {
		t.Fatal("manual proxy was changed")
	}
	s.AutoSystemProxy = true
	_, r := modePost(t, ui, "/api/fronting/start", s)
	if r["ok"] != true || !strings.Contains(r["message"].(string), "another Windows proxy") || !proxy.external {
		t.Fatal("proxy error or external configuration was lost", r)
	}
}

func TestRestrictedNetworkAndDetectionPreserveCustomFrontingAnchor(t *testing.T) {
	ui, s := testModeUI(t)
	s.FrontID, s.FrontSNI, s.FrontDialHost = "custom", "anchor.test", "1.1.1.1"
	s.GoogleEdgeIPs = nil
	ui.defaults = s
	ui.network = newNetworkMonitor(ui) // Restricted with no completed edge scan.
	got := ui.constrainRequestSettings(s)
	if got.FrontDialHost != "1.1.1.1" || got.FrontSNI != "anchor.test" {
		t.Fatal("anchor overwritten")
	}
	ui.persistDetectedEdges([]string{defaultBlackoutIP}, "")
	if ui.currentSettings().FrontDialHost != "1.1.1.1" {
		t.Fatal("background detection overwrote the saved anchor")
	}
	ui.network = nil // Do not launch an external scan in this local regression.
	if _, r := modePost(t, ui, "/api/fronting/start", s); r["ok"] != true {
		t.Fatal(r)
	}
	engine := ui.controller.engineSnapshot()
	if locked, edges := engine.networkRoute(); locked || len(edges) != 0 {
		t.Fatal("standalone inherited relay edges", edges)
	}
	if f := engine.frontFor("www.youtube.com"); f.SNI != "anchor.test" || f.DialHost != "1.1.1.1" {
		t.Fatal(f)
	}
}

func TestSavedStandaloneFlagNeverActivatesARuntimeMode(t *testing.T) {
	ui, s := testModeUI(t)
	s.Standalone = true
	if err := ui.saveSettings(s); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(ui.settingsFile)
	if err != nil {
		t.Fatal(err)
	}
	var saved savedGUIState
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Settings.Standalone {
		t.Fatal("runtime mode was persisted")
	}
	saved.Settings.Standalone = true // Simulate an old saved configuration.
	data, _ = json.Marshal(saved)
	if err := os.WriteFile(ui.settingsFile, data, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, _, _, err := loadSavedState(ui.settingsFile, s)
	if err != nil || loaded.Standalone || ui.controller.snapshot().Standalone {
		t.Fatal("stale saved mode was trusted", err)
	}
}

func TestFrontingStartCannotSilentlyRelaxAForcedRoute(t *testing.T) {
	for _, mode := range []string{"blackout", "single-ip"} {
		t.Run(mode, func(t *testing.T) {
			ui, s := testModeUI(t)
			s.NetworkMode = mode
			s = s.normalized()
			ui.defaults = s
			if _, r := modePost(t, ui, "/api/start", s); r["ok"] != true {
				t.Fatal(r)
			}
			old := ui.controller.runningApp()
			if code, r := modePost(t, ui, "/api/fronting/start", s); code != 409 || r["ok"] != false {
				t.Fatal(code, r)
			}
			if old != ui.controller.runningApp() || old.baseCtx.Err() != nil {
				t.Fatal("forced relay was interrupted")
			}
		})
	}
}

func TestFrontingProbeFetchesActualPagesAndReportsPartialCompatibility(t *testing.T) {
	for _, rejectAll := range []bool{false, true} {
		t.Run(map[bool]string{true: "all-rejected", false: "partial"}[rejectAll], func(t *testing.T) {
			var requests atomic.Int64
			s := standaloneSettings(relaySettings{FrontID: "google"})
			e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Host == "script.google.com" {
					t.Error("fronting probe used Apps Script")
				}
				if rejectAll || r.Host != "www.youtube.com" {
					w.WriteHeader(403)
				}
				_, _ = io.WriteString(w, "test page")
			})
			result := testFronting(context.Background(), e, s)
			if requests.Load() != 4 || len(result.Destinations) != 4 || result.OK == rejectAll {
				t.Fatalf("incorrect HTTP probe results: %+v", result)
			}
			passed := 0
			for _, d := range result.Destinations {
				if d.OK {
					passed++
				}
			}
			if (!rejectAll && passed != 1) || (rejectAll && passed != 0) {
				t.Fatal(passed)
			}
		})
	}
}

func TestFrontedTransportSkipsEarlyHintsAndContinue(t *testing.T) {
	s := standaloneSettings(relaySettings{FrontID: "google"})
	e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(103)
		w.WriteHeader(100)
		_, _ = io.WriteString(w, "final page")
	})
	pool := newFrontTransport(e, "")
	defer pool.CloseIdleConnections()
	r, _ := http.NewRequest("GET", "https://www.youtube.com/", nil)
	response, err := pool.RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != 200 || string(body) != "final page" {
		t.Fatal(response.StatusCode, string(body), err)
	}
}

func TestFrontedUploadsAreBoundedEvenWhenLengthIsUnknown(t *testing.T) {
	pool := newFrontTransport(newFrontEngine(frontSettings{}), "")
	pool.maxBodyBytes = 4
	r, _ := http.NewRequest("POST", "https://example.com/", io.NopCloser(strings.NewReader("12345")))
	r.ContentLength = -1
	_, err := pool.RoundTrip(r)
	var status *relayStatusError
	if !errors.As(err, &status) || status.status != http.StatusRequestEntityTooLarge {
		t.Fatal(err)
	}
}

func TestStandaloneHTTPStopsOnAppCancellation(t *testing.T) {
	for _, sendHeaders := range []bool{false, true} {
		t.Run(map[bool]string{true: "streaming-body", false: "waiting-for-headers"}[sendHeaders], func(t *testing.T) {
			entered := make(chan struct{})
			s := standaloneSettings(relaySettings{FrontID: "google"})
			e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) {
				if sendHeaders {
					w.Header().Set("Content-Length", "100")
					w.WriteHeader(200)
					w.(http.Flusher).Flush()
				}
				close(entered)
				<-r.Context().Done()
			})
			pool := newFrontTransport(e, "")
			defer pool.CloseIdleConnections()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			app := &proxyApp{engine: e, standalone: true, baseCtx: ctx, http: &http.Client{Transport: pool}, metrics: &relayMetrics{}}
			done := make(chan error, 1)
			go func() {
				r := httptest.NewRequest("GET", "https://www.youtube.com/", nil)
				response, err := app.standaloneRoundTrip(r, r.URL.String())
				if response != nil {
					_, err = io.ReadAll(response.Body)
					response.Body.Close()
				}
				done <- err
			}()
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("request did not start")
			}
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("canceled request succeeded")
				}
			case <-time.After(time.Second):
				t.Fatal("Stop left fronting HTTP alive")
			}
		})
	}
}

func TestStandaloneMetricsDetectTruncatedResponse(t *testing.T) {
	s := standaloneSettings(relaySettings{FrontID: "google"})
	e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "20")
		_, _ = io.WriteString(w, "short")
	})
	pool := newFrontTransport(e, "")
	defer pool.CloseIdleConnections()
	app := &proxyApp{engine: e, standalone: true, http: &http.Client{Transport: pool}, metrics: &relayMetrics{}}
	r := httptest.NewRequest("GET", "https://www.youtube.com/", nil)
	response, err := app.standaloneRoundTrip(r, r.URL.String())
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(response.Body)
	response.Body.Close()
	m := app.metrics.snapshot()
	if err == nil || m.FailureCount != 1 || app.receivedBytes.Load() != 5 || app.sentRequests.Load() != 1 {
		t.Fatal(err, m)
	}
}

func TestControlRequestsUseRunningRelayConfiguration(t *testing.T) {
	ui, s := testModeUI(t)
	if _, r := modePost(t, ui, "/api/start", s); r["ok"] != true {
		t.Fatal(r)
	}
	edited := s
	edited.GASURL, edited.AuthKey = "https://script.google.com/macros/s/not-running/exec", "not-running"
	if err := ui.saveSettings(edited); err != nil {
		t.Fatal(err)
	}
	p, cleanup, err := ui.controlProxy(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if p.key != s.AuthKey || p.scriptURL != s.GASURL {
		t.Fatal("saved but inactive configuration was used for runtime diagnostics")
	}
}

func TestFrontingDiagnosticsUseRuntimeSettingsAndNoRelayCredentials(t *testing.T) {
	ui, s := testModeUI(t)
	s.GASURL, s.AuthKey, s.FrontID = "", "", "google"
	if _, r := modePost(t, ui, "/api/fronting/start", s); r["ok"] != true {
		t.Fatal(r)
	}
	ui.ca = ui.controller.ca
	e := auditFrontEngine(t, standaloneSettings(s), func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "page") })
	ui.controller.mu.Lock()
	ui.controller.engine = e
	ui.controller.mu.Unlock()
	ui.defaults.GASURL = "https://invalid.example/" // Saved form must not replace active config.
	checks := ui.runDiagnostics(context.Background(), "https://example.com/custom")["checks"].([]diagnosticCheck)
	pages := 0
	for _, c := range checks {
		if strings.Contains(c.Name, "Apps Script") || strings.Contains(c.Name, "Worker") {
			t.Fatal("fronting diagnostics invoked relay", c)
		}
		if c.Name == "Configuration" && !c.OK {
			t.Fatal("fronting required relay credentials", c)
		}
		if strings.HasPrefix(c.Name, "Fronting ") || c.Name == "Website test" {
			pages++
			if !c.OK {
				t.Fatal(c)
			}
		}
	}
	if pages != 5 {
		t.Fatal("missing fronting website checks", pages)
	}
}

func TestSwitchingToFrontingCancelsExistingRelayControlTraffic(t *testing.T) {
	for _, startListener := range []bool{false, true} {
		t.Run(map[bool]string{true: "running-relay", false: "control-only"}[startListener], func(t *testing.T) {
			ui, s := testModeUI(t)
			if startListener {
				modePost(t, ui, "/api/start", s)
			}
			p, cleanup, err := ui.controlProxy(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			entered := make(chan struct{})
			p.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				close(entered)
				<-r.Context().Done()
				return nil, r.Context().Err()
			})}
			done := make(chan error, 1)
			go func() {
				r := httptest.NewRequest("GET", "https://example.com/", nil)
				_, err := p.relayBuffered(r, r.URL.String())
				done <- err
			}()
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("relay call did not start")
			}
			if _, r := modePost(t, ui, "/api/fronting/start", s); r["ok"] != true {
				t.Fatal(r)
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("relay call survived the mode switch")
				}
			case <-time.After(time.Second):
				t.Fatal("relay control traffic was not canceled")
			}
			if _, _, err := ui.controlProxy(context.Background()); err == nil {
				t.Fatal("new relay calls were allowed")
			}
			modePost(t, ui, "/api/start", s)
			p2, cleanup2, err := ui.controlProxy(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup2()
			if p2.baseCtx.Err() != nil {
				t.Fatal("returning to relay reused a canceled generation")
			}
		})
	}
}

func TestLateProbeResultCannotOverwriteANewerBrowsingMode(t *testing.T) {
	ui, s := testModeUI(t)
	modePost(t, ui, "/api/start", s)
	old := ui.controller.probeGeneration()
	modePost(t, ui, "/api/fronting/start", s)
	ui.controller.recordProbeResult(old, gasTestResult{OK: true, FrontChecked: true, FrontWorking: true, RelayChecked: true, RelayWorking: true, Message: "old relay result"})
	status := ui.controller.snapshot()
	if status.Mode != "fronting" || status.GASConnected || strings.Contains(status.GASMessage, "old relay result") || status.TestKnown {
		t.Fatalf("old probe contaminated the new mode: %+v", status)
	}
}

func TestOfflineDetectionLocksAPreviouslyNormalRelayRoute(t *testing.T) {
	ui, s := testModeUI(t)
	modePost(t, ui, "/api/start", s)
	ui.controller.setDetectedRoute("auto", false, []string{defaultBlackoutIP})
	monitor := newNetworkMonitor(ui)
	if !monitor.apply(0, networkSnapshot{Mode: "auto", State: "offline", Restricted: true}) {
		t.Fatal("offline update rejected")
	}
	locked, edges := ui.controller.engineSnapshot().networkRoute()
	if !locked || len(edges) == 0 || !ui.dns.restricted.Load() {
		t.Fatal("offline route remained unlocked", locked, edges)
	}
}

func TestExitIPChecksTheRunningRelayInsteadOfUnsavedFormValues(t *testing.T) {
	ui, s := testModeUI(t)
	if _, r := modePost(t, ui, "/api/start", s); r["ok"] != true {
		t.Fatal(r)
	}
	e := auditFrontEngine(t, relaySettings{FrontID: "google"}, func(w http.ResponseWriter, r *http.Request) {
		var payload relayRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if payload.Key != s.AuthKey {
			t.Error("exit check used inactive credentials")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"s": 200, "h": map[string]string{}, "b": base64.StdEncoding.EncodeToString([]byte(`{"ip":"203.0.113.50"}`))})
	})
	ui.controller.mu.Lock()
	ui.controller.engine = e
	ui.controller.mu.Unlock()
	code, r := modePost(t, ui, "/api/public-ip", map[string]any{"route": "vpn", "settings": relaySettings{GASURL: "https://not-running.example/", AuthKey: "not-running"}})
	if code != 200 || r["ip"] != "203.0.113.50" || r["via"] != "relay" {
		t.Fatal(code, r)
	}
}
