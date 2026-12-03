package main

import (
	"context"
	"encoding/json"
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

func testModeUI(t *testing.T) (*clientUI, relaySettings) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := ln.Addr().String()
	ln.Close()
	s := settingsFromDefaults(address, "https://script.google.com/macros/s/test/exec", "test-key")
	s.AutoSystemProxy = false
	c := newController(newCAManager(t.TempDir(), "", ""))
	c.vpnCheck = func() []string { return nil }
	ui := &clientUI{controller: c, defaults: s, settingsFile: filepath.Join(t.TempDir(), "settings.json"), guiAddress: "127.0.0.1:5560", probeToken: "test-token"}
	ui.dns = newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	c.dns = ui.dns
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = ui.dns.stopRefresh(ctx)
		c.stop(ctx)
	})
	return ui, s
}

func modePost(t *testing.T, ui *clientUI, path string, payload any) (int, map[string]any) {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "http://127.0.0.1:5560"+path, strings.NewReader(string(data)))
	r.Header.Set("Origin", "http://127.0.0.1:5560")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	ui.ServeHTTP(w, r)
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(w.Body.String())
	}
	return w.Code, result
}

func TestBrowsingModesAreExclusiveAndStatusMatchesActualMode(t *testing.T) {
	ui, s := testModeUI(t)
	if code, reply := modePost(t, ui, "/api/start", s); code != 200 || reply["ok"] != true {
		t.Fatal(code, reply)
	}
	previous := ui.controller.runningApp()
	if code, reply := modePost(t, ui, "/api/fronting/start", s); code != 200 || reply["ok"] != true || !strings.Contains(reply["message"].(string), "Only Domain fronting") {
		t.Fatal(code, reply)
	}
	status := ui.controller.snapshot()
	if !status.Running || status.Mode != "fronting" || !status.Standalone || status.GASConnected {
		t.Fatalf("wrong mode: %+v", status)
	}
	if previous.baseCtx.Err() == nil {
		t.Fatal("relay VPN remained active after starting Domain fronting")
	}
	if _, _, err := ui.controlProxy(context.Background()); err == nil {
		t.Fatal("background relay calls were allowed while Domain fronting runs")
	}
	frontingApp := ui.controller.runningApp()
	ui.controller.setDetectedRoute("auto", true, []string{defaultBlackoutIP})
	if frontingApp.engine.isBlackout() {
		t.Fatal("network detection changed the independent fronting engine")
	}
	ui.controller.recordRelayFrom(frontingApp, true, "Fronting test reply")
	if ui.controller.snapshot().GASConnected {
		t.Fatal("fronting traffic was reported as an active relay VPN")
	}
	if code, reply := modePost(t, ui, "/api/start", s); code != 200 || reply["ok"] != true {
		t.Fatal(code, reply)
	}
	if frontingApp.baseCtx.Err() == nil || ui.controller.snapshot().Mode != "relay" {
		t.Fatal("switch back to relay left Domain fronting running")
	}
	active := ui.controller.runningApp()
	if code, _ := modePost(t, ui, "/api/fronting/stop", map[string]any{}); code != 409 || ui.controller.runningApp() != active {
		t.Fatal("fronting Stop stopped the relay VPN")
	}
}

func TestInvalidFrontingStartLeavesRelayVPNRunning(t *testing.T) {
	ui, s := testModeUI(t)
	modePost(t, ui, "/api/start", s)
	old := ui.controller.runningApp()
	s.FrontSNI = "invalid/anchor"
	_, reply := modePost(t, ui, "/api/fronting/start", s)
	if reply["ok"] != false || ui.controller.runningApp() != old || old.baseCtx.Err() != nil {
		t.Fatal("validation interrupted the existing relay", reply)
	}
}

func TestFailedModeSwitchRestoresPreviousListener(t *testing.T) {
	ui, s := testModeUI(t)
	modePost(t, ui, "/api/start", s)
	var checks atomic.Int64
	ui.controller.vpnCheck = func() []string {
		if checks.Add(1) == 2 {
			return []string{"simulated changed network adapter"}
		}
		return nil
	}
	_, reply := modePost(t, ui, "/api/fronting/start", s)
	if reply["ok"] != false || !strings.Contains(reply["message"].(string), "restored") {
		t.Fatal(reply)
	}
	status := ui.controller.snapshot()
	if !status.Running || status.Standalone || status.Mode != "relay" || ui.relaySuspended.Load() {
		t.Fatalf("rollback failed: %+v", status)
	}
}

func TestAutomaticDetectionDoesNotReplaceActiveFrontingEngine(t *testing.T) {
	ui, s := testModeUI(t)
	modePost(t, ui, "/api/fronting/start", s)
	active := ui.controller.runningApp()
	ui.controller.adoptAutomaticDetection(ui.currentSettings())
	if ui.controller.runningApp() != active || active.engine.isBlackout() {
		t.Fatal("detection replaced or locked Domain fronting")
	}
}

func TestPeriodicDetectionDoesNotCancelAnInProgressWideScan(t *testing.T) {
	ui, _ := testModeUI(t)
	monitor := newNetworkMonitor(ui)
	monitor.state.Checking = true
	monitor.generation = 42
	var canceled atomic.Bool
	monitor.cancel = func() { canceled.Store(true) }
	monitor.check(context.Background(), false)
	if canceled.Load() || monitor.generation != 42 {
		t.Fatal("periodic check canceled the wide scan before it could finish")
	}
}

func TestDomainFrontingSwitchCancelsBackgroundDNSRefresh(t *testing.T) {
	ui, s := testModeUI(t)
	started := make(chan struct{}, 4)
	ui.dns.lookupRemote = func(ctx context.Context, _ string) ([]net.IP, error) {
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ui.dns.refresh(context.Background())
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("refresh did not start")
	}
	if _, reply := modePost(t, ui, "/api/fronting/start", s); reply["ok"] != true {
		t.Fatal(reply)
	}
	if ui.dns.refreshing.Load() {
		t.Fatal("relay DNS refresh survived the standalone mode switch")
	}
}

func TestDirectDNSConditionProbeReadsActualServerReply(t *testing.T) {
	store := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	store.put("example.com", []net.IP{net.ParseIP("1.1.1.1")}, "test")
	server, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	go func() {
		buf := make([]byte, 4096)
		n, addr, err := server.ReadFrom(buf)
		if err == nil {
			_, _ = server.WriteTo(store.answer(context.Background(), buf[:n]), addr)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if !probeDirectDNS(ctx, []string{server.LocalAddr().String()}) {
		t.Fatal("a valid direct DNS response was not detected")
	}
	cancel()
	if probeDirectDNS(ctx, []string{server.LocalAddr().String()}) {
		t.Fatal("canceled DNS probe reported cached availability")
	}
}

func TestDoHConditionDetectionDoesNotWaitForBlockedFirstProvider(t *testing.T) {
	entered := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(entered)
		<-r.Context().Done()
	}))
	defer slow.Close()
	store := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	store.put("example.com", []net.IP{net.ParseIP("1.1.1.1")}, "test")
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-entered:
		case <-r.Context().Done():
			return
		}
		data, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(store.answer(r.Context(), data))
	}))
	defer fast.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	transport := directProbeTransport()
	defer transport.CloseIdleConnections()
	start := time.Now()
	ok, provider := probeDoHProviders(ctx, []string{slow.URL, fast.URL}, transport)
	if !ok || provider != fast.URL || time.Since(start) > time.Second {
		t.Fatal("blocked provider hid the working DoH provider", ok, provider)
	}
}
