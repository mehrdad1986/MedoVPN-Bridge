package main

import (
	"bufio"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRelayAnchorIsIndependentOfStandaloneSelection(t *testing.T) {
	for _, id := range []string{"auto", "google", "fastly", "meta", "cloudflare", "custom"} {
		t.Run(id, func(t *testing.T) {
			ui, s := testModeUI(t)
			s.FrontID = id
			if id == "custom" {
				s.FrontSNI, s.FrontDialHost = "anchor.example", "1.1.1.1"
			}
			pool := newFrontTransport(newFrontEngine(s.frontSettings()), s.relayFrontID())
			if f := pool.frontFor("script.google.com"); f.ID != "google" {
				t.Fatalf("relay inherited standalone anchor: %+v", f)
			}
			if _, r := modePost(t, ui, "/api/start", s); r["ok"] != true {
				t.Fatal(r)
			}
			status := ui.controller.snapshot()
			if !strings.Contains(status.FrontProfile, "Google") || !strings.Contains(status.FrontMessage, "Google") {
				t.Fatal("relay status names the wrong anchor", status.FrontProfile, status.FrontMessage)
			}
		})
	}
	s := standaloneSettings(relaySettings{FrontID: "custom", FrontSNI: "www.google.com", FrontDialHost: "216.239.32.120"})
	if s.relayFrontID() != "custom" {
		t.Fatal("custom Google anchor was lost")
	}
	front := newFrontTransport(newFrontEngine(s.frontSettings()), s.relayFrontID()).frontFor("script.google.com")
	if front.DialHost != "216.239.32.120" {
		t.Fatal(front)
	}
	s = standaloneSettings(relaySettings{FrontID: "fastly"})
	if newFrontTransport(newFrontEngine(s.frontSettings()), "").frontFor("github.com").ID != "fastly" {
		t.Fatal("independent standalone anchor changed")
	}
}

func TestCustomStandaloneAddressDoesNotReplaceGoogleRelayEdges(t *testing.T) {
	for _, edges := range [][]string{nil, {"1.1.1.1"}, {"1.1.1.1", defaultBlackoutIP}} {
		s := (relaySettings{FrontID: "custom", FrontSNI: "anchor.example", FrontDialHost: "1.1.1.1", GoogleEdgeIPs: edges}).normalized()
		if s.FrontDialHost != "1.1.1.1" {
			t.Fatal("standalone anchor was changed")
		}
		for _, ip := range s.GoogleEdgeIPs {
			if ip == "1.1.1.1" {
				t.Fatal("standalone address contaminated Google relay candidates")
			}
		}
		if len(s.GoogleEdgeIPs) == 0 {
			t.Fatal("relay lost all Google fallback candidates")
		}
	}
}

func TestCustomAnchorOverridesBuiltInSelectionConsistently(t *testing.T) {
	s := standaloneSettings(relaySettings{FrontID: "fastly", FrontSNI: "anchor.example", FrontDialHost: "1.1.1.1"})
	f := newFrontEngine(s.frontSettings()).frontFor("www.youtube.com")
	if f.ID != "custom" || f.SNI != s.FrontSNI || f.DialHost != s.FrontDialHost {
		t.Fatal("custom fields were ignored by the selected built-in profile", f)
	}
	s.FrontSNI, s.FrontDialHost = "www.google.com", "216.239.32.120"
	if s.relayFrontID() != "custom" {
		t.Fatal("custom Google anchor was ignored")
	}
}

func TestStandaloneProbeDoesNotReplaceRunningRelayHealth(t *testing.T) {
	ui, s := testModeUI(t)
	modePost(t, ui, "/api/start", s)
	before := ui.controller.snapshot()
	ui.controller.recordProbeResult(ui.controller.probeGeneration(), gasTestResult{standaloneProbe: true, FrontChecked: true, FrontWorking: true, FrontProfile: "Fastly / standalone", Message: "Independent fronting worked"})
	after := ui.controller.snapshot()
	if after.FrontProfile != before.FrontProfile || after.FrontKnown != before.FrontKnown || after.FrontWorking != before.FrontWorking || !after.TestKnown {
		t.Fatal("independent probe overwrote relay health", after.FrontProfile)
	}
}

func TestProfileSaveIsIdempotentAndRemainsListed(t *testing.T) {
	ui, s := testModeUI(t)
	p1, _, _, err := ui.saveProfile(s, " Main ", builtInProfileID)
	if err != nil {
		t.Fatal(err)
	}
	p2, choices, active, err := ui.saveProfile(s, "main", builtInProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if p1.ID != p2.ID || active != p1.ID || len(ui.profiles) != 1 {
		t.Fatal("identical save created duplicate profiles")
	}
	for _, p := range choices {
		if p.ID == active {
			return
		}
	}
	t.Fatal("active profile disappeared from dropdown choices")
}

func TestProfileAPISavesOnlyRelayCredentials(t *testing.T) {
	ui, s := testModeUI(t)
	s.GASDailyLimit, s.WorkerDailyLimit = 1200, 3400
	if err := ui.saveSettings(s); err != nil {
		t.Fatal(err)
	}
	malformed := s
	malformed.BrowserIP, malformed.BrowserPort = "0.0.0.0", -1
	malformed.GASDailyLimit, malformed.WorkerDailyLimit = 1, 2
	malformed.AutoSystemProxy, malformed.BlockAds = true, true
	malformed.FrontSNI = "bad/anchor"
	malformed.GASURL = "https://script.google.com/macros/s/new/exec"
	code, result := modePost(t, ui, "/api/profiles/save", map[string]any{"id": builtInProfileID, "name": "New", "settings": malformed})
	if code != 200 || result["ok"] != true {
		t.Fatal(code, result)
	}
	got := ui.currentSettings()
	if got.BrowserIP != s.BrowserIP || got.BrowserPort != s.BrowserPort || got.GASDailyLimit != s.GASDailyLimit || got.WorkerDailyLimit != s.WorkerDailyLimit || got.BlockAds != s.BlockAds || got.AutoSystemProxy != s.AutoSystemProxy || got.FrontSNI != s.FrontSNI || got.GASURL != malformed.GASURL {
		t.Fatal("profile save changed unrelated settings")
	}
}

func TestCurrentSettingsChoicePersistsAcrossReload(t *testing.T) {
	ui, s := testModeUI(t)
	if _, _, _, err := ui.saveProfile(s, "Main", ""); err != nil {
		t.Fatal(err)
	}
	if code, r := modePost(t, ui, "/api/profiles/select", map[string]any{"id": builtInProfileID}); code != 200 || r["ok"] != true {
		t.Fatal(code, r)
	}
	_, profiles, active, err := loadSavedState(ui.settingsFile, s)
	if err != nil || active != builtInProfileID || len(profiles) != 1 {
		t.Fatal("selection not persisted", active, err)
	}
}

func TestManualRelaySettingsDoNotRevertToOldProfileOnReload(t *testing.T) {
	ui, s := testModeUI(t)
	if _, _, _, err := ui.saveProfile(s, "Old", ""); err != nil {
		t.Fatal(err)
	}
	s.GASURL, s.AuthKey = "https://script.google.com/macros/s/manual/exec", "manual-key"
	if err := ui.saveSettings(s); err != nil {
		t.Fatal(err)
	}
	got, _, active, err := loadSavedState(ui.settingsFile, relaySettings{})
	if err != nil || got.GASURL != s.GASURL || got.AuthKey != s.AuthKey || active != builtInProfileID {
		t.Fatal("saved relay settings reverted", active, err)
	}
}

func TestLoadingExistingSettingsDoesNotApplyStaleProfileCredentials(t *testing.T) {
	ui, s := testModeUI(t)
	old := gasProfile{ID: "old", Name: "Old", GASURL: "https://script.google.com/macros/s/old/exec", AuthKey: "old-key"}
	state := savedGUIState{Version: settingsVersion, Settings: s, Profiles: []gasProfile{old}, ActiveProfileID: old.ID}
	data, _ := json.Marshal(state)
	if err := os.WriteFile(ui.settingsFile, data, 0600); err != nil {
		t.Fatal(err)
	}
	got, _, active, err := loadSavedState(ui.settingsFile, relaySettings{})
	if err != nil || active != builtInProfileID || got.GASURL != s.GASURL || got.AuthKey != s.AuthKey {
		t.Fatal("stale profile replaced newer settings", active, err)
	}
}

func TestProfileSelectionFailureDoesNotChangeMemory(t *testing.T) {
	ui, s := testModeUI(t)
	_, _, active, err := ui.saveProfile(s, "Main", "")
	if err != nil {
		t.Fatal(err)
	}
	ui.settingsLocked = errors.New("simulated unreadable settings")
	if _, _, err := ui.selectProfile(builtInProfileID); err == nil || ui.activeProfileID != active {
		t.Fatal("failed save changed active profile")
	}
}

func TestClosedIdleConnectionIsReplacedBeforeRelayPOST(t *testing.T) {
	s := standaloneSettings(relaySettings{FrontID: "google"})
	e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, "ok")
	})
	pool := newFrontTransport(e, "google")
	defer pool.CloseIdleConnections()
	dead, peer := net.Pipe()
	peer.Close()
	pool.put("example.com|google", &frontedConn{Conn: dead, br: bufio.NewReader(dead)})
	r, _ := http.NewRequest("POST", "https://example.com/", strings.NewReader("test"))
	response, err := pool.RoundTrip(r)
	if err != nil {
		t.Fatal("stale socket broke POST", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil || string(data) != "ok" {
		t.Fatal(string(data), err)
	}
}

func TestHealthyIdleConnectionSurvivesStaleCheck(t *testing.T) {
	s := standaloneSettings(relaySettings{FrontID: "google"})
	e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, "ok")
	})
	originalDial := e.dialOverride
	var dials atomic.Int64
	e.dialOverride = func(ctx context.Context, f *FrontProfile) (net.Conn, error) {
		dials.Add(1)
		return originalDial(ctx, f)
	}
	pool := newFrontTransport(e, "google")
	defer pool.CloseIdleConnections()
	for _, method := range []string{"GET", "POST", "POST"} {
		r, _ := http.NewRequest(method, "https://example.com/", strings.NewReader("test"))
		response, err := pool.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if dials.Load() != 1 {
		t.Fatal("healthy socket was discarded", dials.Load())
	}
}

func TestOldInFlightConnectionCannotReturnAfterRouteChange(t *testing.T) {
	s := standaloneSettings(relaySettings{FrontID: "google"})
	e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") })
	pool := newFrontTransport(e, "google")
	defer pool.CloseIdleConnections()
	r, _ := http.NewRequest("GET", "https://example.com/", nil)
	response, err := pool.RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(response.Body); err != nil {
		t.Fatal(err)
	}
	pool.CloseIdleConnections()
	response.Body.Close()
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if len(pool.idle) != 0 {
		t.Fatal("old route's active connection returned to the new pool")
	}
}

func TestConnectionPoolHasGlobalIdleLimit(t *testing.T) {
	pool := newFrontTransport(newFrontEngine(frontSettings{}), "")
	defer pool.CloseIdleConnections()
	for i := 0; i < maxIdleConnections+10; i++ {
		conn, peer := net.Pipe()
		t.Cleanup(func() { peer.Close() })
		pool.put(fmt.Sprint(i), &frontedConn{Conn: conn, br: bufio.NewReader(conn)})
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	count := 0
	for _, list := range pool.idle {
		count += len(list)
	}
	if count != maxIdleConnections {
		t.Fatal("idle connections were not bounded", count)
	}
}

type closeObservedBody struct {
	io.Reader
	closed bool
}

func (b *closeObservedBody) Close() error { b.closed = true; return nil }

func TestCanceledFrontedRequestClosesBodyWithoutDialing(t *testing.T) {
	e := newFrontEngine(frontSettings{Fronts: builtInFronts()})
	var dialed atomic.Bool
	e.dialOverride = func(context.Context, *FrontProfile) (net.Conn, error) {
		dialed.Store(true)
		return nil, errors.New("unexpected dial")
	}
	body := &closeObservedBody{Reader: strings.NewReader("test")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r, _ := http.NewRequestWithContext(ctx, "POST", "https://example.com/", body)
	_, err := newFrontTransport(e, "google").RoundTrip(r)
	if !errors.Is(err, context.Canceled) || dialed.Load() || !body.closed {
		t.Fatal("canceled request used resources", err, dialed.Load(), body.closed)
	}
}

func TestCanceledModeSwitchLeavesExistingListenerRunning(t *testing.T) {
	ui, s := testModeUI(t)
	modePost(t, ui, "/api/start", s)
	old := ui.controller.runningApp()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := ui.switchListener(ctx, standaloneSettings(s))
	if !errors.Is(err, context.Canceled) || ui.controller.runningApp() != old || old.baseCtx.Err() != nil {
		t.Fatal("canceled switch interrupted browsing", err)
	}
}

func testCAPair(t *testing.T) (*caManager, []byte, []byte) {
	t.Helper()
	ca := newCAManager(t.TempDir(), "", "")
	if _, err := ca.Generate(""); err != nil {
		t.Fatal(err)
	}
	status := ca.Status()
	key, err := os.ReadFile(status.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	return ca, []byte(status.PEM), key
}

func TestCertificateUploadWorksBeforeFirstGeneration(t *testing.T) {
	source, cert, key := testCAPair(t)
	ca := newCAManager(filepath.Join(t.TempDir(), "not-created", "ca"), "", "")
	if _, err := ca.Import(cert, key); err != nil {
		t.Fatal("fresh-install upload failed", err)
	}
	loaded, _, _, err := ca.Load(false)
	if err != nil || !ca.Status().Uploaded || fingerprintOf(loaded) != source.Status().Fingerprint {
		t.Fatal("uploaded certificate was not selected", err)
	}
}

func TestForgettingUploadedCertificateRestoresOriginalStatus(t *testing.T) {
	ca, _, _ := testCAPair(t)
	original := ca.Status()
	_, importedCert, importedKey := testCAPair(t)
	if _, err := ca.Import(importedCert, importedKey); err != nil {
		t.Fatal(err)
	}
	if ca.Status().Fingerprint == original.Fingerprint {
		t.Fatal("upload did not change selected certificate")
	}
	if err := ca.Forget(); err != nil {
		t.Fatal(err)
	}
	status := ca.Status()
	if status.Uploaded || status.Fingerprint != original.Fingerprint || status.PEM != original.PEM || status.Path != original.Path {
		t.Fatal("forgotten upload remains in certificate status")
	}
	loaded, _, _, err := ca.Load(false)
	if err != nil || fingerprintOf(loaded) != original.Fingerprint {
		t.Fatal("original pair was lost", err)
	}
}

func TestFailedCertificateSelectionPreservesPreviousPair(t *testing.T) {
	ca, _, _ := testCAPair(t)
	original := ca.Status()
	_, cert, key := testCAPair(t)
	manifest := filepath.Join(ca.dir, "uploaded-ca.json")
	if err := os.Mkdir(manifest, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := ca.Import(cert, key); err == nil {
		t.Fatal("unwritable selection manifest unexpectedly succeeded")
	}
	if ca.certOverride != "" || ca.keyOverride != "" || ca.Status().Fingerprint != original.Fingerprint {
		t.Fatal("failed upload replaced cached certificate or overrides")
	}
	entries, _ := os.ReadDir(ca.dir)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "uploaded-ca-") {
			t.Fatal("failed upload left a private-key directory behind")
		}
	}
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	loaded, _, _, err := ca.Load(false)
	if err != nil || fingerprintOf(loaded) != original.Fingerprint {
		t.Fatal("failed import damaged original pair", err)
	}
}

func TestInvalidUploadedManifestDoesNotSilentlySelectAnotherCA(t *testing.T) {
	ca, _, _ := testCAPair(t)
	original := ca.Status()
	if err := os.WriteFile(filepath.Join(ca.dir, "uploaded-ca.json"), []byte(`{"directory":"uploaded-ca-missing"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := ca.Load(true); err == nil {
		t.Fatal("broken uploaded selection silently fell back to another CA")
	}
	data, err := os.ReadFile(original.Path)
	if err != nil || string(data) != original.PEM {
		t.Fatal("a failed selection replaced the existing certificate", err)
	}
}

func TestExplicitCertificateOverridesSurviveUploadAndForget(t *testing.T) {
	source, _, _ := testCAPair(t)
	status := source.Status()
	ca := newCAManager(t.TempDir(), status.Path, status.KeyPath)
	_, cert, key := testCAPair(t)
	if _, err := ca.Import(cert, key); err == nil {
		t.Fatal("upload overrode an explicit command-line CA")
	}
	if err := ca.Forget(); err != nil {
		t.Fatal(err)
	}
	loaded, _, _, err := ca.Load(false)
	if err != nil || fingerprintOf(loaded) != status.Fingerprint {
		t.Fatal("forget cleared command-line certificate overrides", err)
	}
}

func TestRepeatedCertificateRotationPreservesEveryPreviousPair(t *testing.T) {
	ca, _, _ := testCAPair(t)
	previous := map[string]bool{ca.Status().Fingerprint: true}
	if _, err := ca.Generate(""); err != nil {
		t.Fatal(err)
	}
	previous[ca.Status().Fingerprint] = true
	if _, err := ca.Generate(""); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(ca.dir)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "ca-previous-") {
			continue
		}
		count++
		backup := newCAManager(filepath.Join(ca.dir, entry.Name()), "", "")
		cert, _, _, err := backup.Load(false)
		if err != nil {
			t.Fatal("rotation backup is not a usable pair", err)
		}
		if !previous[fingerprintOf(cert)] {
			t.Fatal("wrong certificate in rotation backup")
		}
		delete(previous, fingerprintOf(cert))
	}
	if count != 2 || len(previous) != 0 {
		t.Fatal("rotation overwrote a previous backup", count)
	}
}

func TestExpiredUploadedCertificateIsRejected(t *testing.T) {
	source, _, keyData := testCAPair(t)
	cert, privateKey, _, err := source.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	template := *cert
	template.NotBefore, template.NotAfter = time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
	signer := privateKey.(crypto.Signer)
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, signer.Public(), signer)
	if err != nil {
		t.Fatal(err)
	}
	ca := newCAManager(t.TempDir(), "", "")
	if _, err := ca.Import(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), keyData); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatal("expired CA was accepted", err)
	}
}

func TestDNSPersistenceCreatesFreshParentDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "state", "dns.json")
	d := newDNSStore(path)
	d.put("new.example.com", []net.IP{net.ParseIP("1.1.1.1")}, "test")
	if err := d.save(); err != nil {
		t.Fatal("fresh DNS persistence failed", err)
	}
	if ips, ok := newDNSStore(path).lookup("new.example.com", true); !ok || ips[0].String() != "1.1.1.1" {
		t.Fatal("new cache record did not survive reload")
	}
}

type dnsWaitContext struct {
	context.Context
	entered chan<- struct{}
	once    sync.Once
}

func (c *dnsWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { c.entered <- struct{}{} })
	return c.Context.Done()
}

func TestConcurrentDNSMissesShareOneRelayLookup(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	t.Cleanup(func() { _ = d.save() })
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int64
	d.lookupRemote = func(context.Context, string) ([]net.IP, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return []net.IP{net.ParseIP("1.1.1.1")}, nil
	}
	type outcome struct {
		ips []net.IP
		err error
	}
	results := make(chan outcome, 21)
	go func() {
		ips, err := d.refreshHost(context.Background(), "shared.example.com")
		results <- outcome{ips, err}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("leader lookup did not start")
	}
	waiting := make(chan struct{}, 20)
	for i := 0; i < 20; i++ {
		go func() {
			ips, err := d.refreshHost(&dnsWaitContext{Context: context.Background(), entered: waiting}, "SHARED.EXAMPLE.COM.")
			results <- outcome{ips, err}
		}()
	}
	for i := 0; i < 20; i++ {
		select {
		case <-waiting:
		case <-time.After(time.Second):
			close(release)
			t.Fatal("DNS waiter did not join")
		}
	}
	close(release)
	all := make([][]net.IP, 0, 21)
	for i := 0; i < 21; i++ {
		select {
		case r := <-results:
			if r.err != nil || len(r.ips) != 1 {
				t.Fatal(r.err)
			}
			all = append(all, r.ips)
		case <-time.After(time.Second):
			t.Fatal("DNS lookup did not finish")
		}
	}
	if calls.Load() != 1 {
		t.Fatal("concurrent misses duplicated Apps Script traffic", calls.Load())
	}
	all[0][0][0] ^= 0xff
	if all[1][0].String() != "1.1.1.1" {
		t.Fatal("coalesced DNS results share mutable IP storage")
	}
}

func TestCanceledDNSWaiterDoesNotCancelSharedLookup(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	t.Cleanup(func() { _ = d.save() })
	started, release := make(chan struct{}), make(chan struct{})
	d.lookupRemote = func(ctx context.Context, _ string) ([]net.IP, error) {
		close(started)
		select {
		case <-release:
			return []net.IP{net.ParseIP("1.1.1.1")}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	leader := make(chan error, 1)
	go func() { _, err := d.refreshHost(context.Background(), "shared.example.com"); leader <- err }()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiting, done := make(chan struct{}, 1), make(chan error, 1)
	go func() {
		_, err := d.refreshHost(&dnsWaitContext{Context: ctx, entered: waiting}, "shared.example.com")
		done <- err
	}()
	<-waiting
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		close(release)
		t.Fatal("waiter did not cancel promptly")
	}
	close(release)
	if err := <-leader; err != nil {
		t.Fatal("waiter canceled the shared request", err)
	}
}

func TestDNSRefreshBatchesPersistenceAndFlushesLatestRecords(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	t.Cleanup(func() { _ = d.save() })
	d.lookupRemote = func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("1.1.1.1")}, nil }
	if _, err := d.refreshHost(context.Background(), "first.example.com"); err != nil {
		t.Fatal(err)
	}
	d.saveMu.Lock()
	timer := d.saveTimer
	d.saveMu.Unlock()
	if _, err := d.refreshHost(context.Background(), "second.example.com"); err != nil {
		t.Fatal(err)
	}
	d.saveMu.Lock()
	sameTimer := d.saveTimer == timer && timer != nil
	d.saveMu.Unlock()
	if !sameTimer {
		t.Fatal("DNS refresh scheduled a disk rewrite for every answer")
	}
	if err := d.save(); err != nil {
		t.Fatal(err)
	}
	d.saveMu.Lock()
	pending := d.saveTimer != nil
	d.saveMu.Unlock()
	if pending {
		t.Fatal("explicit flush left a scheduled writer behind")
	}
	loaded := newDNSStore(d.path)
	for _, host := range []string{"first.example.com", "second.example.com"} {
		if _, ok := loaded.lookup(host, true); !ok {
			t.Fatal("batched persistence lost", host)
		}
	}
}

func TestDNSRefreshStopsAfterRepeatedRelayFailure(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	d.records = map[string]storedDNSRecord{}
	var calls atomic.Int64
	d.lookupRemote = func(context.Context, string) ([]net.IP, error) {
		calls.Add(1)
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
			t.Fatal("refresh kept retrying an unavailable relay")
		}
	}
	if d.refreshing.Load() || calls.Load() > 11 || !strings.Contains(d.lastRefresh.Load().(string), "paused after repeated relay failures") {
		t.Fatal("refresh did not stop cleanly", calls.Load(), d.lastRefresh.Load())
	}
}
