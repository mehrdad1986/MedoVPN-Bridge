package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// mustPKCS8 encodes a private key for tls.X509KeyPair.
func mustPKCS8(t *testing.T, key any) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// mustRequest builds a request or fails the test.
func mustRequest(t *testing.T, target string) *http.Request {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, target, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	return request
}

// TestCAGenerateAndLeaf makes sure a generated CA can sign a leaf the way the
// proxy does, and that a client trusting the CA accepts it. This is the exact
// path a browser takes when it connects through MedoFront.
func TestCAGenerateAndLeaf(t *testing.T) {
	dir := t.TempDir()
	m := newCAManager(dir, "", "")

	if exists, _ := m.Exists(); exists {
		t.Fatal("a fresh directory must not already have a certificate")
	}
	if _, _, _, err := m.Load(false); err == nil {
		t.Fatal("Load(false) must refuse to invent a CA on a first run")
	}
	cert, err := m.Generate("Test MedoFront CA")
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if !cert.IsCA {
		t.Fatal("generated certificate is not a CA")
	}
	if cert.NotAfter.Before(time.Now().AddDate(4, 11, 0)) {
		t.Fatalf("CA validity is too short: %s", cert.NotAfter)
	}
	if exists, _ := m.Exists(); !exists {
		t.Fatal("Exists() should report the new pair")
	}

	// Reload from disk exactly as a start would.
	cert2, key2, path, err := m.Load(false)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cert2.Subject.CommonName != "Test MedoFront CA" {
		t.Fatalf("unexpected subject %q", cert2.Subject.CommonName)
	}
	if path == "" || key2 == nil {
		t.Fatal("load must return the path and a usable key")
	}

	// Sign a leaf and hand it to a real TLS server.
	app := &proxyApp{caCert: cert2, caKey: key2}
	leaf, err := app.issueHostCert("example.com")
	if err != nil {
		t.Fatalf("issue leaf: %v", err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello"))
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	server.StartTLS()
	defer server.Close()

	pool := x509.NewCertPool()
	pool.AddCert(cert2)
	conn, err := tls.Dial("tcp", strings.TrimPrefix(server.URL, "https://"), &tls.Config{RootCAs: pool, ServerName: "example.com"})
	if err != nil {
		t.Fatalf("the browser side must accept the leaf: %v", err)
	}
	defer conn.Close()

	// A host with no matching SAN must not validate.
	if _, err := tls.Dial("tcp", strings.TrimPrefix(server.URL, "https://"), &tls.Config{RootCAs: pool, ServerName: "other.example"}); err == nil {
		t.Fatal("a leaf must not validate for an unrelated host")
	}
}

// TestCAUploadRejectsMismatchedPair keeps the "ask for a certificate" flow
// honest: a certificate with the wrong key must be refused.
func TestCAUploadRejectsMismatchedPair(t *testing.T) {
	dir := t.TempDir()
	m := newCAManager(dir, "", "")
	if _, err := m.Generate(""); err != nil {
		t.Fatalf("generate: %v", err)
	}
	status := m.Status()
	certPEM := []byte(status.PEM)

	other := newCAManager(t.TempDir(), "", "")
	if _, err := other.Generate(""); err != nil {
		t.Fatalf("generate other: %v", err)
	}
	wrongKey, err := os.ReadFile(other.Status().KeyPath)
	if err != nil {
		t.Fatalf("read other key: %v", err)
	}
	if _, err := m.Import(certPEM, wrongKey); err == nil {
		t.Fatal("importing a certificate with a non-matching key must fail")
	}

	goodKey, err := os.ReadFile(status.KeyPath)
	if err != nil {
		t.Fatalf("read key: %v", err)
	}
	if _, err := m.Import(certPEM, goodKey); err != nil {
		t.Fatalf("importing the matching pair must succeed: %v", err)
	}
	if !m.Status().Uploaded {
		t.Fatal("the uploaded pair should be marked as such")
	}
	if err := m.Forget(); err != nil {
		t.Fatalf("forget: %v", err)
	}
	if m.Status().Uploaded {
		t.Fatal("Forget must drop the uploaded selection")
	}
}

// TestRelayRoundTrip exercises the Apps Script wire format end to end with a
// stub relay, including multi-valued Set-Cookie headers and binary bodies.
func TestRelayRoundTrip(t *testing.T) {
	body := []byte{0x00, 0x01, 0xfe, 0xff, 'a', 'b'}
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request relayRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("relay request is not JSON: %v", err)
			return
		}
		if request.Key != "secret" {
			t.Errorf("AUTH_KEY was not forwarded: %q", request.Key)
		}
		if request.URL != "https://example.com/page?q=1" {
			t.Errorf("unexpected target %q", request.URL)
		}
		if request.Headers["X-Test"] != "yes" {
			t.Errorf("request headers were not forwarded: %v", request.Headers)
		}
		if request.Redirect {
			t.Error("Redirect must stay false so sign-in chains reach the browser")
		}
		reply := map[string]any{
			"s": 200,
			"h": map[string]any{
				"Content-Type":   "text/plain",
				"Set-Cookie":     []string{"a=1; Path=/", "b=2; Path=/"},
				"Connection":     "keep-alive, X-Drop",
				"X-Drop":         "should be stripped",
				"Content-Length": "6",
			},
			"b": base64.StdEncoding.EncodeToString(body),
		}
		_ = json.NewEncoder(w).Encode(reply)
	}))
	defer stub.Close()

	app := &proxyApp{
		scriptURL:  stub.URL,
		key:        "secret",
		http:       stub.Client(),
		metrics:    &relayMetrics{},
		memBudget:  newByteBudget(64 << 20),
		baseCtx:    context.Background(),
		relaySlots: make(chan struct{}, 2),
		engine:     newFrontEngine(frontSettings{}),
	}
	request := httptest.NewRequest(http.MethodGet, "https://example.com/page?q=1", nil)
	request.Header.Set("X-Test", "yes")

	response, err := app.relay(request, "https://example.com/page?q=1")
	if err != nil {
		t.Fatalf("relay: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if cookies := response.Header.Values("Set-Cookie"); len(cookies) != 2 {
		t.Fatalf("expected two separate Set-Cookie headers, got %v", cookies)
	}
	if response.Header.Get("X-Drop") != "" {
		t.Fatal("headers nominated by Connection must be stripped")
	}
	got := make([]byte, 6)
	if _, err := response.Body.Read(got); err != nil && err.Error() != "EOF" {
		// A short read is fine as long as the bytes match.
		_ = err
	}
	if string(got) != string(body) {
		t.Fatalf("body = %v, want %v", got, body)
	}
	if app.sentRequests.Load() != 1 || app.receivedResponses.Load() != 1 {
		t.Fatalf("counters not updated: sent=%d received=%d", app.sentRequests.Load(), app.receivedResponses.Load())
	}
}

// TestRelayRejectsBadResponses covers the failure paths that used to produce
// confusing "HTTP 200 instead of relay JSON" messages.
func TestRelayRejectsBadResponses(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html>Sign in - accounts.google.com</html>"))
	}))
	defer stub.Close()
	app := &proxyApp{
		scriptURL: stub.URL, key: "k", http: stub.Client(),
		metrics: &relayMetrics{}, memBudget: newByteBudget(1 << 20),
		baseCtx: context.Background(), engine: newFrontEngine(frontSettings{}),
	}
	request := httptest.NewRequest(http.MethodGet, "https://example.com/", nil)
	if _, err := app.relay(request, "https://example.com/"); err == nil {
		t.Fatal("a sign-in page must be reported as a relay failure")
	}
}

// TestSettingsMigration makes sure a MedoVPN-Bridge settings file keeps what
// still matters (URL, key, profiles) and silently drops the V2RayNG fields.
func TestSettingsMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	legacy := `{
	  "version": 2,
	  "settings": {"browserIP":"127.0.0.1","browserPort":5555,
	    "v2rayIP":"127.0.0.1","v2rayPort":10808,"v2rayType":"http",
	    "gasURL":"https://script.google.com/macros/s/abc/exec","authKey":"k1"},
	  "profiles":[{"id":"p1","name":"Main","gasURL":"https://script.google.com/macros/s/def/exec","authKey":"k2"}],
	  "activeProfileID":"p1"
	}`
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	settings, profiles, active, err := loadSavedState(path, settingsFromDefaults("127.0.0.1:5555", "", ""))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if settings.GASURL != "https://script.google.com/macros/s/def/exec" || settings.AuthKey != "k2" {
		t.Fatalf("the active profile was not applied: %+v", settings)
	}
	if active != "p1" || len(profiles) != 1 {
		t.Fatalf("profiles were not kept: active=%q profiles=%d", active, len(profiles))
	}
	if settings.FrontID != "auto" {
		t.Fatalf("fronting defaults were not applied: %q", settings.FrontID)
	}
	data, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "v2ray") {
		t.Fatalf("V2RayNG must not survive into the new format: %s", data)
	}
}

// TestFrontRouting covers anchor selection, the local-DNS bypass and the
// ad/tracker filter.
func TestFrontRouting(t *testing.T) {
	engine := newFrontEngine(frontSettings{
		Fronts:   builtInFronts(),
		LocalDNS: []string{"ir", "localhost"},
		BlockAds: true,
	})
	cases := []struct {
		host string
		want string
	}{
		{"www.youtube.com", "google"},
		{"script.google.com", "google"},
		{"api.github.com", "fastly"},
		{"www.instagram.com", "meta"},
		{"example.org", "google"}, // default anchor
	}
	for _, c := range cases {
		if got := engine.frontFor(c.host).ID; got != c.want {
			t.Errorf("frontFor(%q) = %q, want %q", c.host, got, c.want)
		}
	}
	if !engine.useLocalDNS("digikala.ir") || engine.useLocalDNS("youtube.com") {
		t.Error("local DNS bypass is wrong for .ir")
	}
	if !engine.isBlocked("ads.doubleclick.net") || engine.isBlocked("youtube.com") {
		t.Error("ad filter is wrong")
	}
	// A forced profile must win over per-host selection.
	engine.forceFront = "meta"
	if engine.frontFor("www.youtube.com").ID != "meta" {
		t.Error("forceFront must override automatic selection")
	}
}

// TestDNSWireFormat checks the hand-rolled DNS query and answer parser.
func TestDNSWireFormat(t *testing.T) {
	query, err := buildDNSQuery("example.com")
	if err != nil {
		t.Fatalf("build query: %v", err)
	}
	if len(query) < 12 || query[12] != 7 {
		t.Fatalf("query is malformed: %v", query)
	}
	// Answer: one A record for example.com -> 93.184.216.34
	answer := []byte{
		0xAB, 0xCD, 0x81, 0x80, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00,
		7, 'e', 'x', 'a', 'm', 'p', 'l', 'e', 3, 'c', 'o', 'm', 0, 0, 1, 0, 1,
		0xC0, 0x0C, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x0E, 0x10, 0x00, 0x04,
		93, 184, 216, 34,
	}
	ips, err := parseDNSAnswerIPs(answer)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(ips) != 1 || !ips[0].Equal(net.ParseIP("93.184.216.34")) {
		t.Fatalf("unexpected answer %v", ips)
	}
	if _, err := parseDNSAnswerIPs([]byte{1, 2, 3}); err == nil {
		t.Fatal("a truncated response must be rejected")
	}
}

// TestSettingsValidation pins the checks the GUI relies on.
func TestSettingsValidation(t *testing.T) {
	ok := relaySettings{
		BrowserIP: "127.0.0.1", BrowserPort: 5555,
		GASURL: "https://script.google.com/macros/s/x/exec", AuthKey: "k", FrontID: "auto",
	}
	if err := ok.validate(); err != nil {
		t.Fatalf("valid settings rejected: %v", err)
	}
	bad := []relaySettings{
		{BrowserIP: "0.0.0.0", BrowserPort: 5555, GASURL: ok.GASURL, AuthKey: "k"},
		{BrowserIP: "127.0.0.1", BrowserPort: 0, GASURL: ok.GASURL, AuthKey: "k"},
		{BrowserIP: "127.0.0.1", BrowserPort: 5555, GASURL: "http://x/exec", AuthKey: "k"},
		{BrowserIP: "127.0.0.1", BrowserPort: 5555, GASURL: "https://x/notexec", AuthKey: "k"},
		{BrowserIP: "127.0.0.1", BrowserPort: 5555, GASURL: ok.GASURL, AuthKey: ""},
		{BrowserIP: "127.0.0.1", BrowserPort: 5555, GASURL: ok.GASURL, AuthKey: "k", FrontSNI: "http://bad"},
	}
	for i, settings := range bad {
		if err := settings.validate(); err == nil {
			t.Errorf("case %d should have been rejected: %+v", i, settings)
		}
	}
}

func TestBlackoutSettingsNormalizationAndValidation(t *testing.T) {
	settings := relaySettings{BlackoutMode: true}.normalized()
	if settings.FrontID != "custom" || settings.FrontSNI != "www.google.com" ||
		settings.FrontDialHost != defaultBlackoutIP || len(settings.GoogleEdgeIPs) != 1 ||
		settings.GoogleEdgeIPs[0] != defaultBlackoutIP || settings.BlockAds {
		t.Fatalf("unexpected blackout defaults: %+v", settings)
	}
	settings.GASURL = "https://script.google.com/macros/s/test/exec"
	settings.AuthKey = "key"
	if err := settings.validate(); err != nil {
		t.Fatalf("valid blackout settings rejected: %v", err)
	}

	bad := settings
	bad.FrontSNI = "mail.google.com"
	if err := bad.validateFronting(); err == nil {
		t.Fatal("blackout mode must require the Google Search SNI")
	}
	bad = settings
	bad.GoogleEdgeIPs = []string{"example.com"}
	if err := bad.validateFronting(); err == nil {
		t.Fatal("blackout mode must reject hostname edge candidates")
	}
	bad = settings
	bad.GASURL = "https://example.com/macros/s/test/exec"
	if err := bad.validateGASURL(); err == nil {
		t.Fatal("blackout mode must only accept the Apps Script host")
	}
}

func TestBlackoutAllowsAllRelayedWebsites(t *testing.T) {
	for _, target := range []string{"https://www.google.com/?q=hello", "https://www.youtube.com/", "https://web.whatsapp.com/", "https://github.com/", "https://mail.google.com/", "https://example.com:8443/api", "http://example.com/"} {
		for _, method := range []string{"GET", "POST", "PUT", "DELETE"} {
			actual, redirect, err := validateBlackoutRequest(method, target)
			if err != nil || redirect || actual != target {
				t.Errorf("relay target was restricted or rewritten: %s %s -> %s redirect=%v error=%v", method, target, actual, redirect, err)
			}
		}
	}
	for _, target := range []string{"file:///secret", "https://user:password@example.com/", "javascript:alert(1)"} {
		if _, _, err := validateBlackoutRequest("GET", target); err == nil {
			t.Errorf("invalid target allowed: %s", target)
		}
	}
}

func TestBlackoutResolverNeverUsesDNS(t *testing.T) {
	engine := newFrontEngine(frontSettings{BlackoutMode: true})
	if _, err := engine.resolveHost(context.Background(), "example.com"); err == nil {
		t.Fatal("blackout mode must not resolve domain names")
	}
	if _, err := engine.dohQuery(context.Background(), "example.com"); err == nil {
		t.Fatal("blackout mode must not call DoH")
	}
	stats := engine.stats()
	if stats.DNSQueries != 0 || stats.DNSFailures != 0 {
		t.Fatalf("blackout DNS counters changed: %+v", stats)
	}
}

func TestBlackoutProxyRelaysNonGoogleDestinations(t *testing.T) {
	var seen []string
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input relayRequest
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
			return
		}
		seen = append(seen, input.URL)
		_ = json.NewEncoder(w).Encode(relayResponse{Status: 200, Headers: relayHeaders{}, Body: base64.StdEncoding.EncodeToString([]byte("relayed"))})
	}))
	defer stub.Close()
	app := &proxyApp{scriptURL: stub.URL, key: "k", http: stub.Client(), engine: newFrontEngine(frontSettings{BlackoutMode: true}), baseCtx: context.Background(), memBudget: newByteBudget(8 << 20)}
	for _, target := range []string{"https://www.youtube.com/", "https://web.whatsapp.com/", "https://github.com/", "https://www.google.com/?q=health"} {
		recorder := httptest.NewRecorder()
		app.ServeHTTP(recorder, httptest.NewRequest("GET", target, nil))
		if recorder.Code != 200 || recorder.Body.String() != "relayed" {
			t.Fatalf("%s was not relayed: HTTP %d %s", target, recorder.Code, recorder.Body.String())
		}
	}
	if len(seen) != 4 {
		t.Fatalf("expected 4 relayed websites, got %v", seen)
	}
}

func TestBlackoutRedirectPolicy(t *testing.T) {
	check := relayRedirectPolicy(true)
	allowed, _ := http.NewRequest(http.MethodGet, "https://script.googleusercontent.com/macros/echo?key=x", nil)
	if err := check(allowed, []*http.Request{{}}); err != nil {
		t.Fatalf("Apps Script content redirect was rejected: %v", err)
	}
	for _, target := range []string{
		"https://accounts.google.com/",
		"https://script.googleusercontent.com/other/path",
		"http://script.google.com/macros/s/x/exec",
		"https://script.google.com:444/macros/s/x/exec",
	} {
		request, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := check(request, []*http.Request{{}}); err == nil {
			t.Errorf("blackout redirect unexpectedly allowed: %s", target)
		}
	}
}

func TestBlackoutRadarRetriesAfterBadTLSCertificate(t *testing.T) {
	dir := t.TempDir()
	ca := newCAManager(dir, "", "")
	if _, err := ca.Generate(""); err != nil {
		t.Fatal(err)
	}
	caCert, caKey, _, err := ca.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	wrong := newRadarEdge(t, caCert, caKey, []string{"not-google.example"})
	defer wrong.Close()
	good := newRadarEdge(t, caCert, caKey, []string{"www.google.com"})
	defer good.Close()

	const firstIP, secondIP = "192.0.2.10", "192.0.2.11"
	engine := newFrontEngine(frontSettings{
		BlackoutMode:  true,
		GoogleEdgeIPs: []string{firstIP, secondIP},
	})
	engine.rootCAs = x509.NewCertPool()
	engine.rootCAs.AddCert(caCert)
	var tried []string
	engine.dialOverride = func(ctx context.Context, front *FrontProfile) (net.Conn, error) {
		tried = append(tried, front.DialHost)
		address := wrong.Addr().String()
		if front.DialHost == secondIP {
			address = good.Addr().String()
		}
		return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", address)
	}
	front := FrontProfile{ID: "custom", Name: "Google", SNI: "www.google.com", DialHost: firstIP, VerifyAs: []string{"www.google.com"}}
	conn, err := engine.dialFront(context.Background(), &front, "script.google.com", "www.google.com", "http/1.1")
	if err != nil {
		t.Fatalf("the next Radar edge should work after a certificate failure: %v", err)
	}
	_ = conn.Close()
	if len(tried) != 2 || tried[0] != firstIP || tried[1] != secondIP {
		t.Fatalf("expected ranked TLS failover in order [%s %s], got %v", firstIP, secondIP, tried)
	}
}

// TestPageRenders verifies the embedded GUI carries no V2RayNG leftovers and
// that the boot payload is valid JSON once substituted.
func TestPageRenders(t *testing.T) {
	dir := t.TempDir()
	ui := &clientUI{
		defaults: settingsFromDefaults("127.0.0.1:5555", "", ""),
		ca:       newCAManager(dir, "", ""),
		controller: func() *proxyController {
			c := newController(newCAManager(dir, "", ""))
			c.engine = newFrontEngine(frontSettings{Fronts: builtInFronts()})
			return c
		}(),
		logs: &logBuffer{maxLines: 10},
	}
	recorder := httptest.NewRecorder()
	ui.servePage(recorder)
	if recorder.Code != 200 {
		t.Fatalf("page status %d", recorder.Code)
	}
	page := recorder.Body.String()
	for _, forbidden := range []string{"v2ray", "V2Ray", "V2RayNG"} {
		if strings.Contains(page, forbidden) {
			t.Fatalf("the GUI still mentions %q", forbidden)
		}
	}
	for _, required := range []string{"MedoFront", "Generate certificate", "wizGasURL", "__BOOT_DATA__"} {
		if !strings.Contains(page, required) && required != "__BOOT_DATA__" {
			t.Fatalf("the GUI is missing %q", required)
		}
	}
	if strings.Contains(page, "__BOOT_DATA__") {
		t.Fatal("the boot payload was not substituted")
	}
	start := strings.Index(page, `<script type="application/json" id="boot">`)
	start += len(`<script type="application/json" id="boot">`)
	end := strings.Index(page[start:], "</script>")
	var boot map[string]any
	if err := json.Unmarshal([]byte(page[start:start+end]), &boot); err != nil {
		t.Fatalf("boot payload is not valid JSON: %v", err)
	}
	if _, ok := boot["fronts"]; !ok {
		t.Fatal("boot payload has no front profiles")
	}
	if _, ok := boot["ca"]; !ok {
		t.Fatal("boot payload has no certificate status")
	}
}

// TestHostCertIsCached keeps the per-host certificate cache honest, because
// regenerating on every connection would make the browser slow and noisy.
func TestHostCertIsCached(t *testing.T) {
	dir := t.TempDir()
	m := newCAManager(dir, "", "")
	if _, err := m.Generate(""); err != nil {
		t.Fatal(err)
	}
	cert, key, _, err := m.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	app := &proxyApp{caCert: cert, caKey: key}
	first, err := app.issueHostCert("cached.example")
	if err != nil {
		t.Fatal(err)
	}
	second, err := app.issueHostCert("cached.example")
	if err != nil {
		t.Fatal(err)
	}
	if string(first.Certificate[0]) != string(second.Certificate[0]) {
		t.Fatal("the leaf certificate should be reused while it is fresh")
	}
	block, _ := pem.Decode(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: first.Certificate[0]}))
	if block == nil {
		t.Fatal("issued leaf is not a PEM certificate")
	}
}

// TestFrontedTransport is the important one: it proves the relay now travels
// through the embedded domain fronting transport (uTLS handshake, anchor SNI,
// real Host header) instead of an external V2RayNG inbound.
func TestFrontedTransport(t *testing.T) {
	dir := t.TempDir()
	m := newCAManager(dir, "", "")
	if _, err := m.Generate(""); err != nil {
		t.Fatal(err)
	}
	caCert, caKey, _, err := m.Load(false)
	if err != nil {
		t.Fatal(err)
	}

	// A TLS "edge" whose certificate names the anchor, not the destination -
	// exactly what a CDN presents when you front through it.
	edgeKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "www.google.com"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              []string{"www.google.com"},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, caCert, &edgeKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: mustPKCS8(t, edgeKey)}))
	if err != nil {
		t.Fatal(err)
	}

	var seenHost, seenSNI string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHost = r.Host
		_, _ = w.Write([]byte("relayed-body"))
	})
	// Plain TCP listener: the server side does the TLS handshake itself so we
	// can read the SNI the client sent.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	server := &http.Server{Handler: handler, TLSConfig: &tls.Config{Certificates: []tls.Certificate{leaf}}}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				tlsConn := tls.Server(c, server.TLSConfig)
				if err := tlsConn.Handshake(); err != nil {
					_ = c.Close()
					return
				}
				// The SNI the client sent is what the ISP would see.
				seenSNI = tlsConn.ConnectionState().ServerName
				_ = tlsConn.SetDeadline(time.Now().Add(10 * time.Second))
				request, err := http.ReadRequest(bufio.NewReader(tlsConn))
				if err != nil {
					_ = tlsConn.Close()
					return
				}
				recorder := httptest.NewRecorder()
				handler(recorder, request)
				body := recorder.Body.Bytes()
				_, _ = tlsConn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\nConnection: keep-alive\r\n\r\n" + string(body)))
				_ = tlsConn.Close()
			}(conn)
		}
	}()

	engine := newFrontEngine(frontSettings{
		Fronts: []FrontProfile{{
			ID: "test", Name: "Test anchor", SNI: "www.google.com",
			DialHost: "www.google.com", VerifyAs: []string{"www.google.com"},
		}},
		ForceFront: "test",
	})
	// Trust the test CA for this handshake only.
	engine.rootCAs = x509.NewCertPool()
	engine.rootCAs.AddCert(caCert)
	// Point the TCP hop at the local listener instead of 443.
	engine.dialOverride = func(ctx context.Context, front *FrontProfile) (net.Conn, error) {
		if front.SNI != "www.google.com" {
			t.Errorf("the TCP hop must use the anchor SNI, got %q", front.SNI)
		}
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", ln.Addr().String())
	}

	pool := newFrontTransport(engine, "test")
	defer pool.CloseIdleConnections()
	client := &http.Client{Transport: pool, Timeout: 10 * time.Second}
	request, err := http.NewRequest(http.MethodPost, "https://script.google.com/macros/s/x/exec", strings.NewReader(`{"k":"v"}`))
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("fronted request: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if string(body) != "relayed-body" {
		t.Fatalf("body = %q", body)
	}
	if seenHost != "script.google.com" {
		t.Fatalf("the Host header must carry the real destination, got %q", seenHost)
	}
	if seenSNI != "www.google.com" {
		t.Fatalf("the TLS SNI must be the anchor, got %q", seenSNI)
	}

	// This stub closes after advertising keep-alive. A safe GET can recover
	// from that stale connection; a POST must never be replayed blindly.
	request2, _ := http.NewRequest(http.MethodGet, "https://script.google.com/macros/s/x/exec", nil)
	response2, err := client.Do(request2)
	if err != nil {
		t.Fatalf("second fronted request: %v", err)
	}
	_, _ = io.ReadAll(response2.Body)
	_ = response2.Body.Close()

	// A non-443 port must be rejected with a clear message instead of a hang.
	if _, err := client.Do(mustRequest(t, "https://script.google.com:8443/x")); err == nil || !strings.Contains(err.Error(), "port 443") {
		t.Fatalf("non-443 fronting should be refused, got %v", err)
	}
}

// TestProxyEndToEnd drives the real CONNECT tunnel and HTTPS MITM path against
// a stub relay, which is what a browser does on every https:// page.
func TestProxyEndToEnd(t *testing.T) {
	dir := t.TempDir()
	m := newCAManager(dir, "", "")
	if _, err := m.Generate(""); err != nil {
		t.Fatal(err)
	}
	caCert, caKey, _, err := m.Load(false)
	if err != nil {
		t.Fatal(err)
	}

	// Stub Apps Script relay speaking the documented JSON protocol.
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request relayRequest
		_ = json.NewDecoder(r.Body).Decode(&request)
		payload := "relayed:" + request.URL + "|cookie=" + request.Headers["Cookie"] + "|key=" + request.Key
		_ = json.NewEncoder(w).Encode(relayResponse{
			Status: 200,
			Headers: relayHeaders{
				"Content-Type": json.RawMessage(`"text/plain"`),
				"Set-Cookie":   json.RawMessage(`["a=1; Path=/","b=2; Path=/"]`),
			},
			Body: base64.StdEncoding.EncodeToString([]byte(payload)),
		})
	}))
	defer relay.Close()

	app := &proxyApp{
		scriptURL:    relay.URL,
		key:          "k",
		caCert:       caCert,
		caKey:        caKey,
		http:         relay.Client(),
		metrics:      &relayMetrics{},
		memBudget:    newByteBudget(32 << 20),
		baseCtx:      context.Background(),
		relaySlots:   make(chan struct{}, 2),
		engine:       newFrontEngine(frontSettings{}),
		rejectLogged: map[string]time.Time{},
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: app}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()

	trusted := x509.NewCertPool()
	trusted.AddCert(caCert)
	proxyURL, _ := url.Parse("http://" + listener.Addr().String())
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(proxyURL),
			TLSClientConfig: &tls.Config{RootCAs: trusted},
		},
		Timeout: 20 * time.Second,
	}
	request, err := http.NewRequest(http.MethodGet, "https://example.com/page?x=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.AddCookie(&http.Cookie{Name: "session", Value: "abc"})
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("browser-style request through the proxy: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if !strings.Contains(string(body), "relayed:https://example.com/page?x=1") {
		t.Fatalf("unexpected body %q", body)
	}
	if !strings.Contains(string(body), "cookie=session=abc") {
		t.Fatalf("cookies were not forwarded: %q", body)
	}
	if !strings.Contains(string(body), "key=k") {
		t.Fatalf("the AUTH_KEY was not used: %q", body)
	}
	if cookies := response.Cookies(); len(cookies) != 2 {
		t.Fatalf("expected two cookies back, got %v", cookies)
	}
	if app.sentRequests.Load() != 1 {
		t.Fatalf("sentRequests = %d", app.sentRequests.Load())
	}
	if app.frontedRequests.Load() != 1 {
		t.Fatalf("the request should be counted as fronted: %d", app.frontedRequests.Load())
	}
}

// TestDNSCacheLifecycleAndNormalize covers the fronted-DoH cache: only
// unexpired entries are counted, flush drops everything, and host names are
// canonicalized before they hit the cache.
func TestDNSCacheLifecycleAndNormalize(t *testing.T) {
	if got := normalizeHost("  EXAMPLE.com. "); got != "example.com" {
		t.Fatalf("normalizeHost = %q, want example.com", got)
	}
	engine := newFrontEngine(frontSettings{Fronts: builtInFronts()})
	engine.dnsMu.Lock()
	engine.dnsCache["example.com"] = dnsCacheEntry{ips: []net.IP{net.ParseIP("192.0.2.1")}, expires: time.Now().Add(time.Minute)}
	engine.dnsCache["expired.test"] = dnsCacheEntry{ips: []net.IP{net.ParseIP("192.0.2.2")}, expires: time.Now().Add(-time.Minute)}
	engine.dnsMu.Unlock()
	if got := engine.dnsCacheSize(); got != 1 {
		t.Fatalf("dnsCacheSize = %d, want 1 unexpired entry", got)
	}
	if n := engine.flushDNS(); n != 2 {
		t.Fatalf("flushDNS dropped %d, want all 2 entries", n)
	}
	if got := engine.dnsCacheSize(); got != 0 {
		t.Fatalf("dnsCacheSize after flush = %d, want 0", got)
	}
}

// newRadarEdge starts a TLS stub that presents the given certificate names,
// like a CDN edge that terminates a fronted session.
func newRadarEdge(t *testing.T, caCert *x509.Certificate, caKey any, dnsNames []string) net.Listener {
	t.Helper()
	edgeKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: dnsNames[0]},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              dnsNames,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, caCert, &edgeKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: mustPKCS8(t, edgeKey)}))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{TLSConfig: &tls.Config{Certificates: []tls.Certificate{leaf}}}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				tlsConn := tls.Server(c, server.TLSConfig)
				if err := tlsConn.Handshake(); err == nil {
					_ = tlsConn.SetDeadline(time.Now().Add(5 * time.Second))
					_, _ = io.Copy(io.Discard, tlsConn)
					_ = tlsConn.Close()
				}
				_ = c.Close()
			}(conn)
		}
	}()
	return ln
}

func TestRadarProbe(t *testing.T) {
	dir := t.TempDir()
	m := newCAManager(dir, "", "")
	if _, err := m.Generate(""); err != nil {
		t.Fatal(err)
	}
	caCert, caKey, _, err := m.Load(false)
	if err != nil {
		t.Fatal(err)
	}

	good := newRadarEdge(t, caCert, caKey, []string{"www.google.com"})
	defer good.Close()
	decoy := newRadarEdge(t, caCert, caKey, []string{"blockpage.example.net"})
	defer decoy.Close()

	engine := newFrontEngine(frontSettings{Fronts: builtInFronts()})
	engine.rootCAs = x509.NewCertPool()
	engine.rootCAs.AddCert(caCert)
	engine.dialOverride = func(ctx context.Context, front *FrontProfile) (net.Conn, error) {
		addr := good.Addr().String()
		return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", addr)
	}

	latency, err := radarProbe(context.Background(), engine, "192.0.2.1", "www.google.com")
	if err != nil {
		t.Fatalf("a valid edge must answer the fronted handshake: %v", err)
	}
	// A very fast loopback handshake can fall within one Windows timer tick.
	// A successful probe may therefore measure zero, but never negative time.
	if latency < 0 {
		t.Fatalf("latency must be nonnegative, got %v", latency)
	}

	// A decoy whose certificate names something else must be rejected.
	engine.dialOverride = func(ctx context.Context, front *FrontProfile) (net.Conn, error) {
		addr := decoy.Addr().String()
		return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", addr)
	}
	if _, err := radarProbe(context.Background(), engine, "192.0.2.2", "www.google.com"); err == nil {
		t.Fatal("a certificate that does not cover the SNI must be rejected")
	}
}

func TestRadarScanAndConcurrency(t *testing.T) {
	dir := t.TempDir()
	m := newCAManager(dir, "", "")
	if _, err := m.Generate(""); err != nil {
		t.Fatal(err)
	}
	caCert, caKey, _, err := m.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	good := newRadarEdge(t, caCert, caKey, []string{"www.google.com"})
	defer good.Close()

	engine := newFrontEngine(frontSettings{Fronts: builtInFronts()})
	engine.rootCAs = x509.NewCertPool()
	engine.rootCAs.AddCert(caCert)
	engine.dialOverride = func(ctx context.Context, front *FrontProfile) (net.Conn, error) {
		addr := good.Addr().String()
		return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", addr)
	}

	s := &radarScan{}
	if err := s.Start(context.Background(), engine, "192.0.2.0/30", "www.google.com"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if !s.Snapshot().Running {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	snap := s.Snapshot()
	if snap.Running {
		t.Fatal("the scan did not finish")
	}
	if len(snap.Found) != 4 {
		t.Fatalf("a /30 must leave 4 survivors, got %d", len(snap.Found))
	}
	for i := 1; i < len(snap.Found); i++ {
		if snap.Found[i].LatencyMS < snap.Found[i-1].LatencyMS {
			t.Fatal("survivors must be sorted by ascending latency")
		}
	}
	if snap.Done != snap.Total {
		t.Fatalf("done=%d must equal total=%d", snap.Done, snap.Total)
	}
}

func TestRadarConcurrentStartRefused(t *testing.T) {
	engine := newFrontEngine(frontSettings{Fronts: builtInFronts()})
	entered := make(chan struct{}, 1)
	engine.dialOverride = func(ctx context.Context, front *FrontProfile) (net.Conn, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s := &radarScan{}
	if err := s.Start(context.Background(), engine, "192.0.2.0/30", "www.google.com"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the probe never started")
	}
	if err := s.Start(context.Background(), engine, "192.0.2.0/30", "www.google.com"); err == nil {
		t.Fatal("a second scan must be refused while one is running")
	}
	if !s.Stop() {
		t.Fatal("Stop must report the running scan")
	}
}

func TestRadarTargets(t *testing.T) {
	ips, err := radarTargets("192.0.2.0/30", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) != 4 {
		t.Fatalf("a /30 holds 4 addresses, got %d: %v", len(ips), ips)
	}
	if _, err := radarTargets("192.0.2.0/33", 10); err == nil {
		t.Fatal("an invalid CIDR must be rejected")
	}
	if _, err := radarTargets("10.0.0.0/8, broken", 10); err == nil {
		t.Fatal("a garbage range must be rejected")
	}
	if _, err := radarTargets("", 10); err == nil {
		t.Fatal("an empty spec must be rejected (Start substitutes the defaults)")
	}
	if _, err := radarTargets("2001:4860::/32", 10); err == nil {
		t.Fatal("IPv6 ranges must be rejected")
	}
	ips, err = radarTargets("192.0.2.0/24, 198.51.100.0/24", 20)
	if err != nil {
		t.Fatal(err)
	}
	var second int
	for _, ip := range ips {
		if strings.HasPrefix(ip, "198.51.100.") {
			second++
		}
	}
	if len(ips) != 20 || second != 10 {
		t.Fatalf("the probe budget must be split evenly across ranges, got %d addresses (%d in the second range)", len(ips), second)
	}
	tiny, err := radarTargets("192.0.2.7/32", 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(tiny) != 1 || tiny[0] != "192.0.2.7" {
		t.Fatalf("a /32 must yield exactly its one address, got %v", tiny)
	}
}
