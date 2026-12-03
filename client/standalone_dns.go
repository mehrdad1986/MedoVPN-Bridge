package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"
)

// Standalone browsing must resolve newly selected CDN hosts without restarting
// Apps Script. Each DNS hop is TLS-fronted to a literal IP on TCP 443; it never
// uses the OS resolver, UDP DNS, or the selected Search-only relay entry.
func (e *frontEngine) resolveStandaloneDNS(parent context.Context, host string) ([]net.IP, error) {
	// Browsers open several sockets for a new CDN hostname at once. One
	// fronted DNS exchange serves all surviving callers in this engine.
	var flight *dnsLookup
	for {
		if err := parent.Err(); err != nil {
			return nil, err
		}
		e.dnsMu.Lock()
		if cached, ok := e.dnsCache[host]; ok && time.Now().Before(cached.expires) {
			e.dnsMu.Unlock()
			return copyDNSIPs(cached.ips), nil
		}
		if active := e.dnsInflight[host]; active != nil {
			e.dnsMu.Unlock()
			select {
			case <-parent.Done():
				return nil, parent.Err()
			case <-active.done:
				if errors.Is(active.err, context.Canceled) || errors.Is(active.err, context.DeadlineExceeded) {
					continue
				}
				return copyDNSIPs(active.ips), active.err
			}
		}
		flight = &dnsLookup{done: make(chan struct{})}
		if e.dnsInflight == nil {
			e.dnsInflight = map[string]*dnsLookup{}
		}
		e.dnsInflight[host] = flight
		e.dnsMu.Unlock()
		break
	}
	defer func() { e.dnsMu.Lock(); delete(e.dnsInflight, host); close(flight.done); e.dnsMu.Unlock() }()
	flight.ips, flight.err = e.lookupStandaloneDNS(parent, host)
	return copyDNSIPs(flight.ips), flight.err
}

func (e *frontEngine) lookupStandaloneDNS(parent context.Context, host string) ([]net.IP, error) {
	if e.isBlackout() || !globalDNSHost(host) {
		return nil, errors.New("standalone DNS requires a global hostname and an unrestricted fronting mode")
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	google := FrontProfile{ID: "standalone-dns", SNI: "www.google.com", VerifyAs: []string{"www.google.com", "dns.google"}}
	providers := []struct {
		front FrontProfile
		host  string
	}{
		{google, "dns.google"}, {google, "dns.google"}, {dnsFront, "cloudflare-dns.com"},
	}
	providers[0].front.DialHost = "8.8.8.8"
	providers[1].front.DialHost = "8.8.4.4"
	e.dnsQueries.Add(1)
	var lastErr error
	for _, provider := range providers {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		attempt, stop := context.WithTimeout(ctx, 2500*time.Millisecond)
		ips, err := e.queryDNSFront(attempt, host, provider.front, provider.host)
		stop()
		if err == nil {
			for _, ip := range ips {
				if !publicDNSIP(ip) {
					err = errors.New("fronted DNS returned a private or blocked address")
					break
				}
			}
		}
		if err == nil {
			e.dnsMu.Lock()
			e.dnsCache[host] = dnsCacheEntry{ips: copyDNSIPs(ips), expires: time.Now().Add(5 * time.Minute)}
			e.dnsMu.Unlock()
			if e.dnsStore != nil {
				e.dnsStore.cacheDNSFamily(host, 1, ips, "standalone fronted DoH")
				e.dnsStore.lastSource.Store("Standalone fronted DoH (" + provider.host + ")")
				e.dnsStore.lastError.Store("")
				e.dnsStore.scheduleSave()
			}
			return copyDNSIPs(ips), nil
		}
		lastErr = err
		if errors.Is(err, errNoRecords) {
			return nil, err // An authoritative negative answer must not revive stale data.
		}
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}
	if e.dnsStore != nil {
		if ips, ok := e.dnsStore.lookup(host, true); ok {
			e.dnsStore.cacheHits.Add(1)
			e.dnsStore.lastSource.Store("persistent DNS cache (fronted DNS unavailable)")
			return ips, nil
		}
	}
	e.dnsFailures.Add(1)
	if e.dnsStore != nil {
		e.dnsStore.lastError.Store(safeErrorMessage(lastErr))
	}
	return nil, fmt.Errorf("standalone fronted DNS: %w", lastErr)
}
