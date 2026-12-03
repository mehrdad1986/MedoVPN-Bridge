package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestStandaloneVideoUsesVideoCDNInsteadOfPinnedSearchIP(t *testing.T) {
	s := standaloneSettings(relaySettings{NetworkMode: "auto", FrontSNI: "www.google.com", FrontDialHost: defaultBlackoutIP})
	e := newFrontEngine(s.frontSettings())
	pool := newFrontTransport(e, "")
	const video = "rr5---sn-aj3pm5-5h.googlevideo.com"
	front := pool.frontFor(video)
	if front.SNI != "www.google.com" || front.DialHost != video {
		t.Fatalf("video traffic is routed to the Search-only edge: %+v", front)
	}
	for _, host := range []string{"www.youtube.com", "googlevideo.com.attacker.example"} {
		if got := pool.frontFor(host); got.DialHost != defaultBlackoutIP {
			t.Fatalf("unrelated destination changed its selected anchor: %s %+v", host, got)
		}
	}
	s.Standalone = false
	relay := newFrontTransport(newFrontEngine(s.frontSettings()), s.relayFrontID())
	if got := relay.frontFor(video); got.DialHost != defaultBlackoutIP {
		t.Fatal("standalone media routing changed the relay entry IP")
	}
}

func TestStandaloneResolvesNewHostsThroughFrontedDNSWithoutRelay(t *testing.T) {
	s := standaloneSettings(relaySettings{NetworkMode: "auto", FrontSNI: "www.google.com", FrontDialHost: defaultBlackoutIP})
	var queries atomic.Int64
	e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) {
		queries.Add(1)
		if r.Host != "dns.google" || r.URL.Path != "/dns-query" || r.Header.Get("Content-Type") != "application/dns-message" {
			t.Errorf("unexpected DNS route: host=%s path=%s", r.Host, r.URL.Path)
		}
		query, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/dns-message")
		w.Write(blackoutDNSReply(query, 0, net.ParseIP("1.1.1.1")))
	})
	dial := e.dialOverride
	e.dialOverride = func(ctx context.Context, front *FrontProfile) (net.Conn, error) {
		if front.DialHost != "8.8.8.8" {
			t.Errorf("fronted DNS used an unexpected next hop: %s", front.DialHost)
		}
		return dial(ctx, front)
	}
	e.dnsStore = newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
	t.Cleanup(func() { _ = e.dnsStore.save() })
	e.dnsStore.lookupRemote = func(context.Context, string) ([]net.IP, error) {
		t.Error("standalone DNS attempted to use the stopped Apps Script relay")
		return nil, context.Canceled
	}
	for i := 0; i < 2; i++ {
		ips, err := e.resolveHost(context.Background(), "uncached-video.example.com")
		if err != nil || len(ips) != 1 || !ips[0].Equal(net.ParseIP("1.1.1.1")) {
			t.Fatalf("standalone cannot resolve a new video hostname: %v %v", ips, err)
		}
	}
	if queries.Load() != 1 {
		t.Fatal("fronted DNS result was not cached", queries.Load())
	}
}

func TestStandaloneVideoKeepsSignedURLAndStreamsOriginalResponse(t *testing.T) {
	app := &proxyApp{standalone: true, engine: newFrontEngine(frontSettings{})}
	const target = "https://rr5---sn-test.googlevideo.com/videoplayback?sig=keep%2Bthis&range=0-99"
	app.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != target || r.Header.Get("Range") != "bytes=0-99" {
			t.Error("standalone media rewrote a signed URL or browser range")
		}
		return &http.Response{StatusCode: 206, ContentLength: 5, Body: io.NopCloser(strings.NewReader("video")),
			Header: http.Header{"Content-Range": {"bytes 0-4/5"}, "Access-Control-Allow-Origin": {"https://www.youtube.com"}}}, nil
	})}
	r := httptest.NewRequest("GET", target, nil)
	r.Header.Set("Range", "bytes=0-99")
	resp, err := app.relay(r, target)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 206 || resp.Header.Get("Access-Control-Allow-Origin") != "https://www.youtube.com" {
		t.Fatal("standalone media lost status or CORS metadata")
	}
}

func TestStandaloneDNSFailsClosedAndKeepsOfflineSavedAnswers(t *testing.T) {
	for _, name := range []string{"uncached", "stale", "canceled", "blackout"} {
		t.Run(name, func(t *testing.T) {
			s := standaloneSettings(relaySettings{NetworkMode: "auto"})
			e := newFrontEngine(s.frontSettings())
			e.dnsStore = newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
			const host = "offline-video.example.com"
			if name == "stale" {
				e.dnsStore.addRecord(storedDNSRecord{Host: host, IPs: []string{"1.1.1.1"}, Expires: time.Now().Add(-time.Hour)})
			}
			var dials atomic.Int64
			e.dialOverride = func(context.Context, *FrontProfile) (net.Conn, error) {
				dials.Add(1)
				return nil, errors.New("fronted DNS is offline")
			}
			e.dnsStore.lookupRemote = func(context.Context, string) ([]net.IP, error) {
				t.Error("stopped relay was called")
				return nil, errors.New("relay stopped")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if name == "canceled" {
				cancel()
			}
			if name == "blackout" {
				e.setNetworkRoute(true, []string{defaultBlackoutIP})
			}
			ips, err := e.resolveHost(ctx, host)
			if name == "stale" {
				if err != nil || len(ips) != 1 || ips[0].String() != "1.1.1.1" {
					t.Fatal("offline saved answer was lost", ips, err)
				}
			} else if err == nil {
				t.Fatal("unavailable DNS was reported as success")
			}
			if (name == "canceled" || name == "blackout") && dials.Load() != 0 {
				t.Fatal("canceled/forced-blackout lookup dialed a DNS provider")
			}
		})
	}
}

func TestStandaloneDNSRejectsPrivateAddresses(t *testing.T) {
	s := standaloneSettings(relaySettings{NetworkMode: "auto", FrontSNI: "www.google.com"})
	e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) {
		query, _ := io.ReadAll(r.Body)
		w.Write(blackoutDNSReply(query, 0, net.ParseIP("10.0.0.1")))
	})
	var dials atomic.Int64
	dial := e.dialOverride
	e.dialOverride = func(ctx context.Context, front *FrontProfile) (net.Conn, error) {
		if dials.Add(1) > 1 {
			return nil, errors.New("other providers offline")
		}
		return dial(ctx, front)
	}
	if ips, err := e.resolveHost(context.Background(), "private-answer.example.com"); err == nil || len(ips) != 0 {
		t.Fatal("private DNS answer was accepted", ips, err)
	}
}

func TestStandaloneDNSCombinesConcurrentVideoLookups(t *testing.T) {
	s := standaloneSettings(relaySettings{NetworkMode: "auto", FrontSNI: "www.google.com"})
	entered, release := make(chan struct{}, 1), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	var queries atomic.Int64
	e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) {
		queries.Add(1)
		query, _ := io.ReadAll(r.Body)
		entered <- struct{}{}
		<-release
		w.Write(blackoutDNSReply(query, 0, net.ParseIP("1.1.1.1")))
	})
	const host = "concurrent-video.example.com"
	done := make(chan error, 6)
	go func() { _, err := e.resolveHost(context.Background(), host); done <- err }()
	<-entered
	waiting := make(chan struct{}, 5)
	for i := 0; i < 5; i++ {
		go func() {
			ips, err := e.resolveHost(&dnsWaitContext{Context: context.Background(), entered: waiting}, host)
			if err == nil && (len(ips) != 1 || ips[0].String() != "1.1.1.1") {
				err = errors.New("caller received a different DNS result")
			}
			done <- err
		}()
	}
	for i := 0; i < 5; i++ {
		select {
		case <-waiting:
		case <-time.After(time.Second):
			once.Do(func() { close(release) })
			t.Fatal("concurrent DNS caller did not join the pending query")
		}
	}
	once.Do(func() { close(release) })
	for i := 0; i < 6; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if queries.Load() != 1 {
		t.Fatal("concurrent video lookups issued duplicate fronted DNS exchanges", queries.Load())
	}
}

func TestStandaloneDNSWaiterSurvivesCanceledLeader(t *testing.T) {
	s := standaloneSettings(relaySettings{NetworkMode: "auto", FrontSNI: "www.google.com"})
	e := auditFrontEngine(t, s, func(w http.ResponseWriter, r *http.Request) {
		query, _ := io.ReadAll(r.Body)
		w.Write(blackoutDNSReply(query, 0, net.ParseIP("1.1.1.1")))
	})
	dial := e.dialOverride
	started := make(chan struct{})
	var dials atomic.Int64
	e.dialOverride = func(ctx context.Context, front *FrontProfile) (net.Conn, error) {
		if dials.Add(1) == 1 {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return dial(ctx, front)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 2)
	go func() { _, err := e.resolveHost(ctx, "canceled-leader.example.com"); done <- err }()
	<-started
	waiting := make(chan struct{}, 1)
	go func() {
		_, err := e.resolveHost(&dnsWaitContext{Context: context.Background(), entered: waiting}, "canceled-leader.example.com")
		done <- err
	}()
	<-waiting
	cancel()
	var canceled, survived bool
	for i := 0; i < 2; i++ {
		select {
		case err := <-done:
			canceled = canceled || errors.Is(err, context.Canceled)
			survived = survived || err == nil
		case <-time.After(time.Second):
			t.Fatal("surviving standalone DNS caller never recovered")
		}
	}
	if !canceled || !survived {
		t.Fatal("one canceled caller failed a different browser request")
	}
}
