package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func blackoutDNSReply(query []byte, code byte, ips ...net.IP) []byte {
	out := append([]byte(nil), query...)
	out[2], out[3] = 0x81, 0x80|code
	typ := binary.BigEndian.Uint16(query[len(query)-4:])
	for _, ip := range ips {
		addr := ip.To4()
		if typ == 28 {
			addr = ip.To16()
		}
		out = append(out, 0xc0, 0x0c, 0, byte(typ), 0, 1, 0, 0, 0, 60, 0, byte(len(addr)))
		out = append(out, addr...)
	}
	binary.BigEndian.PutUint16(out[6:8], uint16(len(ips)))
	return out
}

func TestMiniDNSRelaysActualQuestionAndPreservesOtherFamily(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	t.Cleanup(func() { _ = d.save() })
	d.put("dual-stack.example.com", []net.IP{net.ParseIP("1.1.1.1")}, "test")
	var calls atomic.Int64
	d.lookupWireRemote = func(_ context.Context, query []byte) ([]byte, error) {
		calls.Add(1)
		question, err := readDNSQuestion(query)
		if err != nil || question.typ != 28 || question.name != "dual-stack.example.com" {
			t.Fatal("AAAA query was replaced by an A lookup", question, err)
		}
		return blackoutDNSReply(query, 0, net.ParseIP("2606:4700:4700::1111")), nil
	}
	query, _ := buildDNSQuery("dual-stack.example.com")
	binary.BigEndian.PutUint16(query[len(query)-4:], 28)
	for i := 0; i < 2; i++ {
		answer := d.answer(context.Background(), query)
		ips, err := parseDNSAnswerIPs(answer)
		if err != nil || len(ips) != 1 || ips[0].To4() != nil {
			t.Fatal("AAAA result missing", ips, err)
		}
	}
	ips, _ := d.lookup("dual-stack.example.com", true)
	if calls.Load() != 1 || !dnsHasFamily(ips, 1) || !dnsHasFamily(ips, 28) {
		t.Fatal("AAAA refresh discarded cached IPv4 or did not cache IPv6", ips, calls.Load())
	}
}

func TestMiniDNSPreservesRemoteNegativeResponseCodes(t *testing.T) {
	for _, code := range []byte{0, 2, 3, 5} {
		t.Run(string(rune('0'+code)), func(t *testing.T) {
			d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
			d.lookupWireRemote = func(_ context.Context, q []byte) ([]byte, error) { return blackoutDNSReply(q, code), nil }
			q, _ := buildDNSQuery("negative.example.com")
			answer := d.answer(context.Background(), q)
			if validateDNSReply(q, answer) != nil || answer[3]&15 != code || binary.BigEndian.Uint16(answer[6:8]) != 0 {
				t.Fatal("valid remote NODATA/NXDOMAIN/error code was changed", code)
			}
			if _, ok := d.lookup("negative.example.com", true); ok {
				t.Fatal("a negative response created a cached address")
			}
		})
	}
}

func TestMiniDNSWireFailureDoesNotFallBackOrExposePrivateAnswers(t *testing.T) {
	for _, private := range []bool{false, true} {
		d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
		var fallback atomic.Int64
		d.lookupRemote = func(context.Context, string) ([]net.IP, error) {
			fallback.Add(1)
			return []net.IP{net.ParseIP("1.1.1.1")}, nil
		}
		d.lookupWireRemote = func(_ context.Context, q []byte) ([]byte, error) {
			if private {
				return blackoutDNSReply(q, 0, net.ParseIP("127.0.0.1")), nil
			}
			return nil, errors.New("relay unavailable")
		}
		q, _ := buildDNSQuery("not-cached.example.com")
		answer := d.answer(context.Background(), q)
		if answer[3]&15 != 2 || binary.BigEndian.Uint16(answer[6:8]) != 0 || fallback.Load() != 0 {
			t.Fatal("an unavailable/unsafe DNS response used fallback or fabricated an address")
		}
	}
}

func TestMiniDNSCoalescedWireRepliesKeepTransactionIDs(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	t.Cleanup(func() { _ = d.save() })
	var calls atomic.Int64
	entered, release := make(chan struct{}), make(chan struct{})
	d.lookupWireRemote = func(_ context.Context, q []byte) ([]byte, error) {
		if calls.Add(1) == 1 {
			close(entered)
		}
		<-release
		return blackoutDNSReply(q, 0, net.ParseIP("1.1.1.1")), nil
	}
	const count = 8
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(id uint16) {
			defer wg.Done()
			q, _ := buildDNSQuery("coalesced-wire.example.com")
			binary.BigEndian.PutUint16(q, id)
			answer := d.answer(context.Background(), q)
			if err := validateDNSReply(q, answer); err != nil {
				t.Error("a shared reply had another client's transaction ID", err)
			}
		}(uint16(i + 1))
	}
	<-entered
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("concurrent wire DNS lookups were not coalesced", calls.Load())
	}
}

func TestMiniDNSLargeWireReplyTruncatesForUDPButNotTCP(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	t.Cleanup(func() { _ = d.save() })
	d.lookupWireRemote = func(_ context.Context, q []byte) ([]byte, error) {
		ips := make([]net.IP, 40)
		for i := range ips {
			ips[i] = net.IPv4(1, 1, 1, byte(i+1))
		}
		return blackoutDNSReply(q, 0, ips...), nil
	}
	q, _ := buildDNSQuery("large-wire.example.com")
	udp := d.answerWithLimit(context.Background(), q, 512)
	if len(udp) > 512 || udp[2]&2 == 0 {
		t.Fatal("oversized remote DNS reply was not truncated for UDP")
	}
	tcp := d.answerWithLimit(context.Background(), q, 65535)
	if tcp[2]&2 != 0 || binary.BigEndian.Uint16(tcp[6:8]) != 40 {
		t.Fatal("TCP retry did not return the complete saved answer")
	}
}

func TestMiniDNSWireQueryRetainsEDNSRecord(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	t.Cleanup(func() { _ = d.save() })
	q, _ := buildDNSQuery("edns-wire.example.com")
	binary.BigEndian.PutUint16(q[10:12], 1)
	q = append(q, 0, 0, 41, 4, 208, 0, 0, 0, 0, 0, 0)
	d.lookupWireRemote = func(_ context.Context, actual []byte) ([]byte, error) {
		if !bytes.Equal(actual, q) {
			t.Fatal("EDNS additional record was stripped without fixing ARCOUNT")
		}
		question, _ := readDNSQuestion(actual)
		plain := append([]byte(nil), actual[:question.end]...)
		binary.BigEndian.PutUint16(plain[10:12], 0)
		return blackoutDNSReply(plain, 0, net.ParseIP("1.1.1.1")), nil
	}
	if ips, err := parseDNSAnswerIPs(d.answer(context.Background(), q)); err != nil || len(ips) != 1 {
		t.Fatal("EDNS query did not receive a usable answer", err)
	}
}

func TestDNSManifestRefreshRetainsSavedIPv6(t *testing.T) {
	d := newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	t.Cleanup(func() { _ = d.save() })
	d.put("manifest-dual.example.com", []net.IP{net.ParseIP("2606:4700:4700::1111")}, "test")
	d.lookupRemote = func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("1.1.1.1")}, nil }
	if _, err := d.refreshHost(context.Background(), "manifest-dual.example.com"); err != nil {
		t.Fatal(err)
	}
	ips, _ := d.lookup("manifest-dual.example.com", true)
	if !dnsHasFamily(ips, 1) || !dnsHasFamily(ips, 28) {
		t.Fatal("manifest's A refresh overwrote saved AAAA records", ips)
	}
}

func TestNormalStopDoesNotLogOwnedListenerClosureAsFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	defer server.Close()
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	response, err := client.Get("http://" + listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	c := newController(nil)
	c.server, c.listener, c.state = server, listener, "running"
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	c.stop(ctx)
	<-done
	if strings.Contains(logs.String(), "stop the browser proxy:") || c.snapshot().State != "stopped" {
		t.Fatal("normal close was logged as a stop failure", logs.String())
	}
}
