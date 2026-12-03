package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCombinedCookiesPreserveExpiresAndSeparateValues(t *testing.T) {
	raw := json.RawMessage(`"a=1; Expires=Wed, 21 Oct 2030 07:28:00 GMT; Path=/, b=2; Path=/"`)
	got := (relayHeaders{}).values("Set-Cookie", raw)
	if len(got) != 2 || !strings.HasPrefix(got[1], "b=2") {
		t.Fatalf("cookies were not separated: %v", got)
	}
}
func testRelayApp(t *testing.T, handler http.HandlerFunc) *proxyApp {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return &proxyApp{scriptURL: server.URL, key: "test", http: server.Client(), baseCtx: context.Background(), memBudget: newByteBudget(responseMemoryBudget), metrics: &relayMetrics{}}
}
func sendEnvelope(w http.ResponseWriter, status int, headers map[string]string, body []byte) {
	_ = json.NewEncoder(w).Encode(map[string]any{"s": status, "h": headers, "b": base64.StdEncoding.EncodeToString(body)})
}
func TestCompressedResponsePreservesEncoding(t *testing.T) {
	var encoded bytes.Buffer
	zw := gzip.NewWriter(&encoded)
	zw.Write([]byte("working asset"))
	zw.Close()
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		sendEnvelope(w, 200, map[string]string{"content-encoding": "gzip", "alt-svc": "h3=:443"}, encoded.Bytes())
	})
	r := httptest.NewRequest("GET", "https://example.com/asset", nil)
	resp, err := app.relay(r, r.URL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Encoding") != "gzip" || resp.Header.Get("Alt-Svc") != "" {
		t.Fatalf("invalid response metadata: %v", resp.Header)
	}
	zr, err := gzip.NewReader(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(zr)
	if string(body) != "working asset" {
		t.Fatal(string(body))
	}
}
func TestMediaRangesStreamAllBytes(t *testing.T) {
	body := bytes.Repeat([]byte("media"), 700000)
	var requests atomic.Int64
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		var input relayRequest
		json.NewDecoder(r.Body).Decode(&input)
		requests.Add(1)
		low, high, err := parseByteRange(input.Headers["Range"])
		if err != nil {
			t.Error(err)
			return
		}
		if high >= int64(len(body)) {
			high = int64(len(body)) - 1
		}
		sendEnvelope(w, 206, map[string]string{"Content-Range": contentRange(low, high, int64(len(body))), "ETag": "\"stable\""}, body[low:high+1])
	})
	r := httptest.NewRequest("GET", "https://video.example/media.mp4", nil)
	resp, err := app.relay(r, r.URL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	actual, err := io.ReadAll(resp.Body)
	if err != nil || !bytes.Equal(actual, body) || resp.StatusCode != 200 || resp.ContentLength != int64(len(body)) || requests.Load() < 3 {
		t.Fatalf("bad streaming result: status=%d size=%d requests=%d err=%v", resp.StatusCode, len(actual), requests.Load(), err)
	}
}
func contentRange(low, high, total int64) string {
	return "bytes " + itoa(low) + "-" + itoa(high) + "/" + itoa(total)
}
func itoa(n int64) string {
	var b [32]byte
	i := len(b)
	if n == 0 {
		return "0"
	}
	for n > 0 {
		i--
		b[i] = byte(n%10) + '0'
		n /= 10
	}
	return string(b[i:])
}
func TestMediaBrowserRangeAndChangedOrigin(t *testing.T) {
	var count atomic.Int64
	app := testRelayApp(t, func(w http.ResponseWriter, r *http.Request) {
		var input relayRequest
		json.NewDecoder(r.Body).Decode(&input)
		low, high, _ := parseByteRange(input.Headers["Range"])
		etag := "a"
		if count.Add(1) > 1 {
			etag = "changed"
		}
		sendEnvelope(w, 206, map[string]string{"Content-Range": contentRange(low, high, 10<<20), "ETag": etag}, make([]byte, high-low+1))
	})
	r := httptest.NewRequest("GET", "https://example.com/video", nil)
	r.Header.Set("Range", "bytes=100-2200000")
	resp, err := app.relay(r, r.URL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 206 || resp.Header.Get("Content-Range") != "bytes 100-2200000/10485760" {
		t.Fatal(resp.Header)
	}
	if _, err = io.Copy(io.Discard, resp.Body); err == nil {
		t.Fatal("changed origin must abort, not concatenate different resources")
	}
}
func TestDNSPersistenceAndOfflineUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dns.json")
	store := newDNSStore(path)
	n, err := store.importJSON([]byte(`{"youtube.com":["142.250.1.1"],"example.ir":["1.1.1.1"],"private.example":["10.1.2.3"]}`))
	if err != nil || n != 1 {
		t.Fatalf("import %d: %v", n, err)
	}
	loaded := newDNSStore(path)
	if ips, ok := loaded.lookup("YOUTUBE.COM.", true); !ok || ips[0].String() != "142.250.1.1" {
		t.Fatalf("offline cache lost: %v", ips)
	}
	engine := newFrontEngine(frontSettings{BlackoutMode: true})
	engine.dnsStore = loaded
	if _, err := engine.resolveHost(context.Background(), "youtube.com"); err != nil {
		t.Fatal(err)
	}
	if engine.dnsQueries.Load() != 0 {
		t.Fatal("offline cache used network DNS")
	}
}
func TestMiniDNSServesUDPAndTCP(t *testing.T) {
	store := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	store.put("youtube.com", []net.IP{net.ParseIP("142.250.1.1")}, "test")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := ln.Addr().String()
	ln.Close()
	if err = store.startServer(ctx, address); err != nil {
		t.Fatal(err)
	}
	q, _ := buildDNSQuery("youtube.com")
	for _, protocol := range []string{"udp", "tcp"} {
		conn, err := net.DialTimeout(protocol, address, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(time.Second))
		if protocol == "tcp" {
			length := []byte{byte(len(q) >> 8), byte(len(q))}
			conn.Write(append(length, q...))
		} else {
			conn.Write(q)
		}
		var answer []byte
		if protocol == "tcp" {
			var size [2]byte
			if _, err = io.ReadFull(conn, size[:]); err != nil {
				t.Fatal(err)
			}
			answer = make([]byte, binary.BigEndian.Uint16(size[:]))
			_, err = io.ReadFull(conn, answer)
		} else {
			buf := make([]byte, 4096)
			var n int
			n, err = conn.Read(buf)
			answer = buf[:n]
		}
		conn.Close()
		if err != nil {
			t.Fatal(err)
		}
		ips, err := parseDNSAnswerIPs(answer)
		if err != nil || len(ips) != 1 || ips[0].String() != "142.250.1.1" {
			t.Fatalf("%s DNS answer: %v %v", protocol, ips, err)
		}
	}
}
func TestNetworkClassification(t *testing.T) {
	for _, c := range []struct {
		edges    int
		dns, doh bool
		expected string
	}{{0, false, false, "offline"}, {1, false, false, "blackout"}, {1, true, false, "restricted"}, {1, false, true, "restricted"}, {2, false, false, "restricted"}, {3, false, false, "restricted"}, {4, false, false, "restricted"}, {5, false, true, "normal"}, {5, false, false, "restricted"}} {
		if got := classifyNetwork(c.edges, c.dns, c.doh); got != c.expected {
			t.Errorf("%+v: %s", c, got)
		}
	}
}
func TestSingleIPSettingsSurviveReload(t *testing.T) {
	s := settingsFromDefaults("127.0.0.1:5555", "https://script.google.com/macros/s/test/exec", "key")
	s.NetworkMode = "single-ip"
	s.GoogleEdgeIPs = []string{"1.1.1.1"}
	s = s.normalized()
	s.WorkerURL = "https://worker.example"
	s.GASDailyLimit = 300
	s.PreferredDoH = dohProviders[4]
	path := filepath.Join(t.TempDir(), "settings.json")
	data, _ := json.Marshal(savedGUIState{Version: settingsVersion, Settings: s})
	os.WriteFile(path, data, 0600)
	loaded, _, _, err := loadSavedState(path, relaySettings{})
	if err != nil || loaded.NetworkMode != "single-ip" || len(loaded.GoogleEdgeIPs) != 1 || loaded.GoogleEdgeIPs[0] != defaultBlackoutIP || loaded.WorkerURL != s.WorkerURL || loaded.GASDailyLimit != 300 || loaded.PreferredDoH != s.PreferredDoH {
		t.Fatalf("settings lost: %+v %v", loaded, err)
	}
}
func TestProxyRestoreOwnershipAndPartialRetry(t *testing.T) {
	old := map[string]proxyRegistryValue{"ProxyServer": {Kind: 1, Text: "before", Present: true}, "ProxyEnable": {Kind: 4, Number: 0, Present: true}}
	applied := map[string]proxyRegistryValue{"ProxyServer": {Kind: 1, Text: "medofront", Present: true}, "ProxyEnable": {Kind: 4, Number: 1, Present: true}}
	partial := map[string]proxyRegistryValue{"ProxyServer": old["ProxyServer"], "ProxyEnable": applied["ProxyEnable"]}
	plan := proxyRestorePlan(partial, old, applied)
	if len(plan) != 1 || plan["ProxyEnable"].Number != 0 {
		t.Fatal(plan)
	}
	external := map[string]proxyRegistryValue{"ProxyServer": {Kind: 1, Text: "another-app", Present: true}, "ProxyEnable": applied["ProxyEnable"]}
	if len(proxyRestorePlan(external, old, applied)) != 0 {
		t.Fatal("external proxy settings would be overwritten")
	}
}
func TestUsagePersistsAndBudgetsNeverUnderflow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	l := newUsageLedger(path)
	l.record("gas")
	l.record("gas")
	l.record("worker")
	l.flush()
	loaded := newUsageLedger(path)
	s := loaded.snapshot(relaySettings{GASDailyLimit: 1})
	if s.GASAttempts != 2 || s.GASRemaining == nil || *s.GASRemaining != 0 || s.WorkerRemaining != nil {
		t.Fatalf("bad usage: %+v", s)
	}
}
func TestRelayHistoryAutomaticDedup(t *testing.T) {
	h := rememberURL(nil, "https://script.google.com/macros/s/a/exec")
	h = rememberURL(h, h[0])
	h = rememberURL(h, "not-a-url")
	if len(h) != 1 {
		t.Fatal(h)
	}
}
func TestSocketMaskedFramesAndFragmentLimits(t *testing.T) {
	masked := []byte{0x81, 0x82, 1, 2, 3, 4, 'h' ^ 1, 'i' ^ 2}
	op, fin, data, err := readSocketFrame(bytes.NewReader(masked))
	if err != nil || op != 1 || !fin || string(data) != "hi" {
		t.Fatalf("frame: %d %t %q %v", op, fin, data, err)
	}
	if _, _, _, err := readSocketFrame(bytes.NewReader([]byte{0x81, 0x02, 'h', 'i'})); err == nil {
		t.Fatal("unmasked browser frame accepted")
	}
	var output bytes.Buffer
	if err := writeSocketFrame(&output, 2, make([]byte, 70000)); err != nil || output.Bytes()[1] != 127 {
		t.Fatal("large server frame encoding failed")
	}
}
func TestSocketHandshakeUsesRFC6455Accept(t *testing.T) {
	r := httptest.NewRequest("GET", "https://example.com/socket", nil)
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	if err := validateSocketHandshake(r); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	socketHandshake(&output, r, "")
	if !strings.Contains(output.String(), "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=") {
		t.Fatal(output.String())
	}
}

type partialWriteConn struct {
	net.Conn
	writes atomic.Int64
}

func (c *partialWriteConn) Write(b []byte) (int, error) {
	c.writes.Add(1)
	return 1, errors.New("partial write")
}
func TestFrontTransportNeverReplaysPartiallyWrittenPOST(t *testing.T) {
	client, server := net.Pipe()
	defer server.Close()
	defer client.Close()
	bad := &partialWriteConn{Conn: client}
	engine := newFrontEngine(frontSettings{})
	var dials atomic.Int64
	engine.dialOverride = func(context.Context, *FrontProfile) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("must not redial")
	}
	pool := newFrontTransport(engine, "")
	front := pool.frontFor("script.google.com")
	pool.put("script.google.com|"+front.ID, &frontedConn{Conn: bad, br: bufio.NewReader(bad)})
	r := mustRequest(t, "https://script.google.com/macros/s/x/exec")
	if _, err := pool.RoundTrip(r); err == nil {
		t.Fatal("partial POST write must fail")
	}
	if dials.Load() != 0 || bad.writes.Load() != 1 {
		t.Fatalf("POST was replayed: dials %d writes %d", dials.Load(), bad.writes.Load())
	}
}
func TestPinnedGoogleRouteCarriesOtherWebsitesAndRedirects(t *testing.T) {
	ca := newCAManager(t.TempDir(), "", "")
	if _, err := ca.Generate(""); err != nil {
		t.Fatal(err)
	}
	root, key, _, _ := ca.Load(false)
	certApp := &proxyApp{caCert: root, caKey: key}
	leaf, err := certApp.issueHostCert("www.google.com")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var hosts, targets, addresses []string
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hosts = append(hosts, r.Host)
		mu.Unlock()
		if r.Host == "script.google.com" {
			var input relayRequest
			json.NewDecoder(r.Body).Decode(&input)
			mu.Lock()
			targets = append(targets, input.URL)
			mu.Unlock()
			w.Header().Set("Location", "https://script.googleusercontent.com/macros/echo?result=one")
			w.WriteHeader(302)
			return
		}
		sendEnvelope(w, 200, map[string]string{}, []byte("any website"))
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}, NextProtos: []string{"http/1.1"}}
	server.StartTLS()
	defer server.Close()
	s := relaySettings{NetworkMode: "single-ip", GASURL: "https://script.google.com/macros/s/test/exec", AuthKey: "key"}.normalized()
	engine := newFrontEngine(s.frontSettings())
	engine.rootCAs = x509.NewCertPool()
	engine.rootCAs.AddCert(root)
	engine.dialOverride = func(ctx context.Context, f *FrontProfile) (net.Conn, error) {
		mu.Lock()
		addresses = append(addresses, f.DialHost)
		mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}
	pool := newFrontTransport(engine, s.relayFrontID())
	defer pool.CloseIdleConnections()
	app := &proxyApp{scriptURL: s.GASURL, key: s.AuthKey, http: &http.Client{Transport: pool, CheckRedirect: relayRedirectPolicy(true)}, engine: engine, baseCtx: context.Background(), memBudget: newByteBudget(responseMemoryBudget)}
	for _, target := range []string{"https://www.youtube.com/", "https://web.whatsapp.com/", "https://github.com/"} {
		r := httptest.NewRequest("GET", target, nil)
		resp, err := app.relay(r, target)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	mu.Lock()
	defer mu.Unlock()
	if len(targets) != 3 || len(hosts) < 6 {
		t.Fatalf("incomplete relay: %v %v", targets, hosts)
	}
	for _, ip := range addresses {
		if ip != defaultBlackoutIP {
			t.Fatalf("wrong network hop %s", ip)
		}
	}
	if engine.dnsQueries.Load() != 0 {
		t.Fatal("direct DNS was used")
	}
}
