package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestManualGoogleAnchorSurvivesDetectedRoutes(t *testing.T) {
	for _, update := range []bool{false, true} {
		t.Run(fmt.Sprint("update=", update), func(t *testing.T) {
			ui, s := testModeUI(t)
			s.FrontID, s.FrontSNI, s.FrontDialHost = "custom", "www.google.com", "216.239.32.120"
			if !update {
				ui.controller.setDetectedRoute("auto", true, []string{defaultBlackoutIP})
			}
			if _, r := modePost(t, ui, "/api/start", s); r["ok"] != true {
				t.Fatal(r)
			}
			if update {
				ui.controller.setDetectedRoute("auto", true, []string{defaultBlackoutIP})
			}
			_, ips := ui.controller.engineSnapshot().networkRoute()
			if len(ips) == 0 || ips[0] != s.FrontDialHost {
				t.Fatalf("detector replaced the custom Google entry: %v", ips)
			}
		})
	}
}

func TestRelayControlsHonorManualGoogleAnchor(t *testing.T) {
	ui, s := testModeUI(t)
	s.FrontID, s.FrontSNI, s.FrontDialHost = "custom", "www.google.com", "216.239.32.120"
	ui.defaults = s
	ui.network = newNetworkMonitor(ui)
	ui.network.state = networkSnapshot{Mode: "auto", State: "restricted", Restricted: true, Edges: []radarHit{{IP: defaultBlackoutIP}}}
	p, cleanup, err := ui.controlProxy(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	_, ips := p.engine.networkRoute()
	if len(ips) == 0 || ips[0] != s.FrontDialHost {
		t.Fatalf("control traffic ignored the custom Google entry: %v", ips)
	}
}

func TestCanceledStartDoesNotWaitForCertificateLoading(t *testing.T) {
	ui, s := testModeUI(t)
	if _, err := ui.controller.ca.Generate(""); err != nil {
		t.Fatal(err)
	}
	ca := ui.controller.ca
	ca.mu.Lock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, _, err := ui.switchListener(ctx, s); done <- err }()
	deadline := time.Now().Add(time.Second)
	for {
		ui.controller.mu.Lock()
		starting := ui.controller.state == "starting"
		ui.controller.mu.Unlock()
		if starting {
			break
		}
		if time.Now().After(deadline) {
			ca.mu.Unlock()
			t.Fatal("start never reached certificate loading")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	returned := false
	select {
	case err := <-done:
		returned = true
		if !errors.Is(err, context.Canceled) {
			t.Error("start did not retain cancellation cause", err)
		}
	case <-time.After(250 * time.Millisecond):
		t.Error("start ignored cancellation while waiting for the CA")
	}
	ca.mu.Unlock()
	if !returned {
		<-done
	}
	if ui.controller.snapshot().Running {
		t.Error("canceled start left the listener running")
	}
}

func TestDNSImportAcceptsSingleWindowsCacheRecord(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	n, err := d.importJSON([]byte(`{"host":"one.example.com","ips":["1.1.1.1"],"source":"Windows DNS cache"}`))
	if err != nil || n != 1 {
		t.Fatalf("a one-record cache export failed: count=%d err=%v", n, err)
	}
	if ips, ok := d.lookup("one.example.com", false); !ok || ips[0].String() != "1.1.1.1" {
		t.Fatal("single imported record was not saved")
	}
}

func TestFrontedDoHCancelsWhileWaitingForReply(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	s := standaloneSettings(relaySettings{FrontSNI: "www.microsoft.com", FrontDialHost: "1.1.1.1"})
	e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(entered)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := e.dohQuery(ctx, "example.com"); done <- err }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("DoH query never reached the edge")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled DoH query succeeded")
		}
	case <-time.After(250 * time.Millisecond):
		t.Error("DoH continued waiting after cancellation")
		once.Do(func() { close(release) })
		<-done
	}
}

func followupDNSName(host string) []byte {
	var out []byte
	for _, label := range strings.Split(host, ".") {
		out = append(out, byte(len(label)))
		out = append(out, label...)
	}
	return append(out, 0)
}

func followupDNSRecord(owner []byte, typ uint16, data []byte) []byte {
	r := append([]byte(nil), owner...)
	r = append(r, byte(typ>>8), byte(typ), 0, 1, 0, 0, 0, 60, byte(len(data)>>8), byte(len(data)))
	return append(r, data...)
}

func followupDNSReply(t *testing.T, host string, records ...[]byte) []byte {
	t.Helper()
	q, err := buildDNSQuery(host)
	if err != nil {
		t.Fatal(err)
	}
	q[2], q[3] = 0x81, 0x80
	binary.BigEndian.PutUint16(q[6:8], uint16(len(records)))
	for _, rr := range records {
		q = append(q, rr...)
	}
	return q
}

func TestDNSWireQueryRejectsAReplyForAnotherQuestion(t *testing.T) {
	raw := followupDNSReply(t, "different.example.com", followupDNSRecord([]byte{0xc0, 0x0c}, 1, []byte{1, 1, 1, 1}))
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		q, _ := io.ReadAll(r.Body)
		answer := append([]byte(nil), raw...)
		copy(answer[:2], q[:2]) // A matching ID alone does not match the question.
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(answer))}, nil
	})
	if ips, err := dnsWireQuery(context.Background(), "https://resolver.example/dns-query", "example.com", transport); err == nil {
		t.Fatal("wrong-question DNS response was accepted", ips)
	}
}

func TestDirectDNSProbeRejectsAReplyForAnotherQuestion(t *testing.T) {
	listener, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	raw := followupDNSReply(t, "different.example.com", followupDNSRecord([]byte{0xc0, 0x0c}, 1, []byte{1, 1, 1, 1}))
	go func() {
		buf := make([]byte, 512)
		n, addr, err := listener.ReadFrom(buf)
		if err == nil && n >= 2 {
			copy(raw[:2], buf[:2])
			listener.WriteTo(raw, addr)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if probeDirectDNS(ctx, []string{listener.LocalAddr().String()}) {
		t.Fatal("network detection trusted an unrelated DNS response")
	}
}

func TestDNSParserOnlyUsesTheQuestionAndItsCNAMEChain(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprint("linked=", linked), func(t *testing.T) {
			rr := [][]byte{followupDNSRecord(followupDNSName("unrelated.example.com"), 1, []byte{8, 8, 4, 4})}
			if linked {
				rr = append(rr, followupDNSRecord([]byte{0xc0, 0x0c}, 5, followupDNSName("cdn.example.com")), followupDNSRecord(followupDNSName("cdn.example.com"), 1, []byte{1, 1, 1, 1}))
			}
			ips, err := parseDNSAnswerIPs(followupDNSReply(t, "example.com", rr...))
			if err != nil {
				t.Fatal(err)
			}
			if linked && (len(ips) != 1 || ips[0].String() != "1.1.1.1") || !linked && len(ips) != 0 {
				t.Fatal("DNS accepted an address outside the requested alias chain", ips)
			}
		})
	}
}

func TestDNSParserRejectsCyclicCompressionAndTruncatedReplies(t *testing.T) {
	base := followupDNSReply(t, "example.com")
	self := len(base)
	cycle := followupDNSRecord([]byte{0xc0 | byte(self>>8), byte(self)}, 1, []byte{1, 1, 1, 1})
	binary.BigEndian.PutUint16(base[6:8], 1)
	cyclic := append(append([]byte(nil), base...), cycle...)
	truncated := followupDNSReply(t, "example.com", followupDNSRecord([]byte{0xc0, 0x0c}, 1, []byte{1, 1, 1, 1}))
	truncated[2] |= 2
	for _, raw := range [][]byte{cyclic, truncated} {
		if ips, err := parseDNSAnswerIPs(raw); err == nil {
			t.Fatal("malformed/incomplete DNS reply was accepted", ips)
		}
	}
}

func TestDNSQueryRejectsAnOverlongFullName(t *testing.T) {
	name := strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("b", 63)
	if _, err := buildDNSQuery(name); err == nil {
		t.Fatal("query exceeded the DNS wire-name length limit")
	}
}

func TestRadarOverlappingRangesDoNotDuplicateCandidates(t *testing.T) {
	ips, err := radarTargets("192.0.2.0/30,192.0.2.0/31,192.0.2.0/30", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) != 4 || len(uniqueStrings(ips)) != len(ips) {
		t.Fatal("overlapping ranges inflated scan results", ips)
	}
}

func TestMiniDNSLargeAnswerUsesUDPTruncationAndCompleteTCP(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	var ips []net.IP
	for i := 1; i <= 100; i++ {
		ips = append(ips, net.ParseIP(fmt.Sprintf("8.1.1.%d", i)))
	}
	d.put("many.example.com", ips, "test")
	q, _ := buildDNSQuery("many.example.com")
	udp := d.answer(context.Background(), q)
	if len(udp) > 512 || udp[2]&2 == 0 {
		t.Errorf("oversized UDP answer did not request TCP: length=%d TC=%t", len(udp), udp[2]&2 != 0)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := ln.Addr().String()
	ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := d.startServer(ctx, address); err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	conn.Write(append([]byte{byte(len(q) >> 8), byte(len(q))}, q...))
	var size [2]byte
	if _, err := io.ReadFull(conn, size[:]); err != nil {
		t.Fatal(err)
	}
	response := make([]byte, int(binary.BigEndian.Uint16(size[:])))
	if _, err := io.ReadFull(conn, response); err != nil {
		t.Fatal(err)
	}
	if count := int(binary.BigEndian.Uint16(response[6:8])); count != len(ips) || response[2]&2 != 0 {
		t.Fatalf("TCP DNS silently omitted addresses: count=%d want=%d", count, len(ips))
	}
}

func TestCanceledModePreflightKeepsExistingListener(t *testing.T) {
	ui, s := testModeUI(t)
	if _, r := modePost(t, ui, "/api/start", s); r["ok"] != true {
		t.Fatal(r)
	}
	active := ui.controller.runningApp()
	ca := ui.controller.ca
	ca.mu.Lock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		_, _, err := ui.switchListener(&dnsWaitContext{Context: ctx, entered: entered}, standaloneSettings(s))
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		ca.mu.Unlock()
		t.Fatal("preflight did not enter its cancellable wait")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	case <-time.After(time.Second):
		ca.mu.Unlock()
		<-done
		t.Fatal("mode preflight ignored cancellation")
	}
	ca.mu.Unlock()
	if ui.controller.runningApp() != active || active.baseCtx.Err() != nil {
		t.Fatal("canceled preflight interrupted browsing")
	}
}

func TestDNSParserAcceptsCompressedCNAMEsInEitherRecordOrder(t *testing.T) {
	// "example.com" starts at offset 16 in the question "www.example.com".
	alias := append([]byte{3, 'c', 'd', 'n'}, 0xc0, 0x10)
	cname := followupDNSRecord([]byte{0xc0, 0x0c}, 5, alias)
	address := followupDNSRecord(followupDNSName("cdn.example.com"), 1, []byte{1, 1, 1, 1})
	for _, records := range [][][]byte{{cname, address}, {address, cname}} {
		ips, err := parseDNSAnswerIPs(followupDNSReply(t, "www.example.com", records...))
		if err != nil || len(ips) != 1 || ips[0].String() != "1.1.1.1" {
			t.Fatal("valid compressed CNAME reply was rejected", ips, err)
		}
	}
}

func TestMiniDNSClosesExistingTCPConnectionsOnServiceCancellation(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	d.put("stop.example.com", []net.IP{net.ParseIP("1.1.1.1")}, "test")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := ln.Addr().String()
	ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := d.startServer(ctx, address); err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	q, _ := buildDNSQuery("stop.example.com")
	conn.Write(append([]byte{byte(len(q) >> 8), byte(len(q))}, q...))
	var size [2]byte
	if _, err := io.ReadFull(conn, size[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(io.Discard, conn, int64(binary.BigEndian.Uint16(size[:]))); err != nil {
		t.Fatal(err)
	}
	cancel()
	conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
	_, err = conn.Read(size[:])
	if err == nil || isTimeoutErr(err) {
		t.Fatal("DNS shutdown left the existing TCP connection open", err)
	}
}

func FuzzDNSWireParsing(f *testing.F) {
	q, _ := buildDNSQuery("example.com")
	a := append([]byte(nil), q...)
	a[2], a[3] = 0x81, 0x80
	binary.BigEndian.PutUint16(a[6:8], 1)
	a = append(a, followupDNSRecord([]byte{0xc0, 0x0c}, 1, []byte{1, 1, 1, 1})...)
	f.Add(q)
	f.Add(a)
	f.Add([]byte{0xc0, 0})
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 65535 {
			return
		}
		_, _ = readDNSQuestion(raw)
		_ = validateDNSReply(q, raw)
		ips, err := parseDNSAnswerIPs(raw)
		if err == nil && len(raw) >= 3 && raw[2]&2 != 0 && len(ips) != 0 {
			t.Fatal("truncated response supplied usable addresses")
		}
	})
}
