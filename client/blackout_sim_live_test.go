//go:build medofrontlive

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// This is an application transport simulation, not a Windows firewall/DPI
// test. The existing observer runs immediately before real engine TCP dials;
// a policy violation panics before a socket is opened. The actual DNS store,
// DNS UDP/TCP server, browser CONNECT/MITM, TLS verification, Apps Script and
// Worker are exercised. Resolver misses use the running app's relay pool,
// rather than creating the separate short-lived control-plane pool.
type blackoutSimulationPolicy struct {
	mu      sync.Mutex
	single  bool
	attempt []string
}

type blackoutSimulationLog struct{ io.Writer }

func (w blackoutSimulationLog) Write(p []byte) (int, error) {
	_, err := io.WriteString(w.Writer, errorURLPattern.ReplaceAllStringFunc(string(p), safeURLLog))
	return len(p), err
}

func (p *blackoutSimulationPolicy) check(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil || net.ParseIP(host) == nil || port != "443" {
		return fmt.Errorf("blackout simulation refuses non-IP TCP:443 destination %q", address)
	}
	if p.single && host != defaultBlackoutIP {
		return fmt.Errorf("blackout simulation refuses destination outside %s:443", defaultBlackoutIP)
	}
	return nil
}

func (p *blackoutSimulationPolicy) observe(address string) {
	if err := p.check(address); err != nil {
		panic(err) // Fail closed before dialFrontRaw's actual DialContext call.
	}
	p.mu.Lock()
	p.attempt = append(p.attempt, address)
	p.mu.Unlock()
}

func simulationDNSQuery(ctx context.Context, network, address, host string, typ uint16) ([]byte, error) {
	query, err := buildDNSQuery(host)
	if err != nil {
		return nil, err
	}
	binary.BigEndian.PutUint16(query[len(query)-4:], typ)
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	if network == "tcp" {
		var frame [2]byte
		binary.BigEndian.PutUint16(frame[:], uint16(len(query)))
		if _, err = conn.Write(append(frame[:], query...)); err != nil {
			return nil, err
		}
		if _, err = io.ReadFull(conn, frame[:]); err != nil {
			return nil, err
		}
		answer := make([]byte, binary.BigEndian.Uint16(frame[:]))
		_, err = io.ReadFull(conn, answer)
		if err == nil {
			err = validateDNSReply(query, answer)
		}
		return answer, err
	}
	if _, err = conn.Write(query); err != nil {
		return nil, err
	}
	buffer := make([]byte, 4096)
	n, err := conn.Read(buffer)
	if err == nil {
		err = validateDNSReply(query, buffer[:n])
	}
	return buffer[:n], err
}

func TestLiveBlackoutSimulation(t *testing.T) {
	previousLog := log.Writer()
	log.SetOutput(blackoutSimulationLog{previousLog})
	t.Cleanup(func() { log.SetOutput(previousLog) })
	saved, _, _, err := loadSavedState(filepath.Join(defaultStateDir(), "medofront-settings.json"), settingsFromDefaults(defaultBrowserProxy, "", ""))
	if err != nil || saved.GASURL == "" || saved.AuthKey == "" {
		t.Fatal("blackout simulation needs readable existing relay credentials; no settings are changed")
	}
	denied := errors.New("simulation: direct DNS/HTTP disabled")
	var localDNSCalls, defaultHTTPCalls atomic.Uint64
	previousResolver, previousTransport := net.DefaultResolver, http.DefaultTransport
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		localDNSCalls.Add(1)
		return nil, denied
	}}
	http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		defaultHTTPCalls.Add(1)
		return nil, denied
	})
	t.Cleanup(func() { net.DefaultResolver, http.DefaultTransport = previousResolver, previousTransport })
	if _, err := net.DefaultResolver.LookupIP(context.Background(), "ip4", "blackout-negative-control.invalid"); err == nil || localDNSCalls.Load() == 0 {
		t.Fatal("the test's blocked local resolver did not actually reject a lookup")
	}
	if _, err := http.Get("https://1.1.1.1/dns-query"); !errors.Is(err, denied) {
		t.Fatal("the test's direct HTTP/DoH sentinel did not reject a request")
	}
	dnsBaseline, httpBaseline := localDNSCalls.Load(), defaultHTTPCalls.Load()

	for _, single := range []bool{false, true} {
		name := "tcp443_only_no_client_dns"
		if single {
			name = "one_google_ip_tcp443_no_client_dns_or_direct_doh"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 110*time.Second)
			defer cancel()
			ui, s := testModeUI(t)
			s.GASURL, s.AuthKey = saved.GASURL, saved.AuthKey
			s.PreferredDoH = "https://dns.google/dns-query"
			s.NetworkMode, s.BlackoutMode = "blackout", true
			s.GoogleEdgeIPs = []string{defaultBlackoutIP, "216.239.34.120", "216.239.36.120"}
			if single {
				s.NetworkMode = "single-ip"
			}
			s = s.normalized()
			ui.defaults = s
			d := ui.dns
			// Start completely cold: do not let bundled records mask bootstrap.
			d.mu.Lock()
			d.records = map[string]storedDNSRecord{}
			d.mu.Unlock()
			d.restricted.Store(true)
			if _, _, err := ui.controller.start(s, "127.0.0.1:5560", "simulation", nil); err != nil {
				t.Fatal("start isolated browser proxy:", safeErrorMessage(err))
			}
			app := ui.controller.runningApp()
			policy := &blackoutSimulationPolicy{single: single}
			for _, address := range []string{"8.8.8.8:53", "1.1.1.1:853", "example.com:443", defaultBlackoutIP + ":80"} {
				if policy.check(address) == nil {
					t.Fatal("network policy accepted a prohibited negative control", address)
				}
			}
			if single && policy.check("1.1.1.1:443") == nil {
				t.Fatal("single-IP policy accepted a direct DoH IP")
			}
			app.engine.dialObserver = policy.observe
			d.lookupRemote = func(c context.Context, host string) ([]net.IP, error) {
				return dnsWireQuery(c, relayDoHEndpoint(s), host, roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return app.relayBuffered(r, r.URL.String())
				}))
			}
			d.lookupWireRemote = func(c context.Context, q []byte) ([]byte, error) {
				return dnsWireExchange(c, relayDoHEndpoint(s), q, roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return app.relayBuffered(r, r.URL.String())
				}))
			}
			if err := d.startPreferredServer(ctx, "127.0.0.1:0"); err != nil {
				t.Fatal(err)
			}
			dnsAddress, _ := d.listenerStatus()
			ask := func(network, host string, typ uint16) []byte {
				t.Helper()
				answer, err := simulationDNSQuery(ctx, network, dnsAddress, host, typ)
				if err != nil {
					t.Fatalf("mini-DNS %s %s: %s", network, host, safeErrorMessage(err))
				}
				return answer
			}

			for _, network := range []string{"udp", "tcp"} {
				answer := ask(network, "www.iana.org", 1)
				ips, err := parseDNSAnswerIPs(answer)
				if err != nil || len(ips) == 0 {
					t.Fatalf("cold DNS could not bootstrap over %s: %v; remote error=%v", network, err, d.lastError.Load())
				}
				t.Logf("Cold/repeated %s DNS: %d addresses for www.iana.org; remote queries=%d", network, len(ips), d.remoteQueries.Load())
			}
			if d.remoteQueries.Load() != 1 {
				t.Fatal("repeated UDP/TCP answer did not use the saved DNS cache")
			}
			if err := d.save(); err != nil {
				t.Fatal(err)
			}
			reloaded := newDNSStore(d.path)
			reloaded.lookupRemote = func(context.Context, string) ([]net.IP, error) { return nil, denied }
			if ips, err := reloaded.resolve(ctx, "www.iana.org"); err != nil || len(ips) == 0 || reloaded.remoteQueries.Load() != 0 {
				t.Fatal("DNS cache did not survive disk reload with the relay unavailable", err)
			}
			t.Log("Saved DNS survives reload without a working relay.")

			d.addRecord(storedDNSRecord{Host: "stale.blackout.example", IPs: []string{"1.1.1.1"}, Source: "simulation fixture", Updated: time.Now().Add(-2 * time.Hour), Expires: time.Now().Add(-time.Hour)})
			before := d.remoteQueries.Load()
			for _, network := range []string{"udp", "tcp"} {
				if ips, err := parseDNSAnswerIPs(ask(network, "stale.blackout.example", 1)); err != nil || len(ips) != 1 {
					t.Fatal("stale saved DNS failed during blackout", err)
				}
			}
			if d.remoteQueries.Load() != before {
				t.Fatal("stale DNS triggered a network lookup in restricted mode")
			}

			before = d.remoteQueries.Load()
			var wg sync.WaitGroup
			for i := 0; i < 6; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					answer, err := simulationDNSQuery(ctx, "udp", dnsAddress, "www.debian.org", 1)
					if err != nil {
						t.Error("concurrent mini-DNS lookup failed:", safeErrorMessage(err))
						return
					}
					if ips, err := parseDNSAnswerIPs(answer); err != nil || len(ips) == 0 {
						t.Error("concurrent mini-DNS returned no addresses", err)
					}
				}()
			}
			wg.Wait()
			if n := d.remoteQueries.Load() - before; n != 1 {
				t.Fatalf("six concurrent cold lookups made %d remote DNS requests, expected one", n)
			}
			t.Log("Six concurrent cold DNS lookups share one relayed query; stale cached UDP/TCP answers use no relay.")

			aaaa := ask("udp", "www.google.com", 28)
			if ips, err := parseDNSAnswerIPs(aaaa); err != nil || !dnsHasFamily(ips, 28) {
				t.Fatal("cold AAAA DNS did not return a real IPv6 answer", err, d.lastError.Load())
			}
			t.Logf("Cold mini-DNS AAAA verified: rcode=%d answers=%d", aaaa[3]&15, binary.BigEndian.Uint16(aaaa[6:8]))
			nx := ask("udp", "blackout-simulation-no-such-name.invalid", 1)
			if nx[3]&15 != 3 || binary.BigEndian.Uint16(nx[6:8]) != 0 {
				t.Fatal("the remote NXDOMAIN response was lost")
			}
			t.Log("Nonexistent name verified: NXDOMAIN (rcode 3), zero fabricated answers.")

			roots := x509.NewCertPool()
			roots.AddCert(app.caCert)
			proxyAddress := ui.controller.browserAddress()
			proxyURL, _ := url.Parse("http://" + proxyAddress)
			transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), TLSClientConfig: &tls.Config{RootCAs: roots}, DialContext: func(c context.Context, network, address string) (net.Conn, error) {
				if address != proxyAddress {
					return nil, fmt.Errorf("simulation browser refuses a connection outside its local proxy")
				}
				return (&net.Dialer{}).DialContext(c, network, address)
			}}
			defer transport.CloseIdleConnections()
			browser := &http.Client{Transport: transport, Timeout: 40 * time.Second}
			for _, target := range []string{"http://example.com/", "https://example.com/", "https://www.youtube.com/"} {
				r, _ := http.NewRequestWithContext(ctx, "GET", target, nil)
				response, err := browser.Do(r)
				if err != nil {
					t.Fatalf("browser route %s: %s", target, safeErrorMessage(err))
				}
				n, readErr := io.Copy(io.Discard, response.Body)
				response.Body.Close()
				if readErr != nil || response.StatusCode != 200 || n == 0 {
					t.Fatalf("browser route %s: HTTP %d, bytes %d, error %v", target, response.StatusCode, n, readErr)
				}
				t.Logf("Browser proxy %s: HTTP %d, %d bytes", target, response.StatusCode, n)
			}
			if _, ok := d.lookup("example.com", true); ok {
				t.Fatal("website test accidentally relied on the mini-DNS cache")
			}
			remote := d.lookupRemote
			wireRemote := d.lookupWireRemote
			d.lookupRemote = func(context.Context, string) ([]net.IP, error) { return nil, denied }
			d.lookupWireRemote = func(context.Context, []byte) ([]byte, error) { return nil, denied }
			failed := ask("udp", "missing-during-relay-outage.example", 1)
			d.lookupRemote = remote
			d.lookupWireRemote = wireRemote
			if failed[3]&15 != 2 || binary.BigEndian.Uint16(failed[6:8]) != 0 {
				t.Fatal("an uncached name fabricated an answer while relay DNS was unavailable")
			}
			policy.mu.Lock()
			addresses := append([]string(nil), policy.attempt...)
			policy.mu.Unlock()
			if len(addresses) == 0 || localDNSCalls.Load() != dnsBaseline || defaultHTTPCalls.Load() != httpBaseline || app.engine.dnsQueries.Load() != 0 {
				t.Fatal("simulation observed a local DNS/default direct HTTP fallback or no real relay connections")
			}
			t.Logf("Policy verified: %d real TCP:443 dials, destinations=%v; additional local resolver calls=0, default direct HTTP calls=0; DNS failure is closed, with no fabricated IP.", len(addresses), uniqueStrings(addresses))
		})
	}
}
