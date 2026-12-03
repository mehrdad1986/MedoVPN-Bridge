package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

type networkSnapshot struct {
	State        string     `json:"state"`
	Mode         string     `json:"mode"`
	Checking     bool       `json:"checking"`
	Restricted   bool       `json:"restricted"`
	DNSWorking   bool       `json:"dnsWorking"`
	DoHWorking   bool       `json:"dohWorking"`
	DNSChecked   bool       `json:"dnsChecked"`
	PreferredDoH string     `json:"preferredDoH"`
	Edges        []radarHit `json:"edges"`
	CheckedAt    string     `json:"checkedAt"`
	Message      string     `json:"message"`
}
type networkMonitor struct {
	mu         sync.RWMutex
	state      networkSnapshot
	ui         *clientUI
	cancel     context.CancelFunc
	generation uint64
}

func newNetworkMonitor(ui *clientUI) *networkMonitor {
	return &networkMonitor{ui: ui, state: networkSnapshot{State: "checking", Restricted: true, Message: "Checking the last saved Google edge; relay traffic is pinned to Google IPv4:443."}}
}
func (m *networkMonitor) snapshot() networkSnapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := m.state
	s.Edges = append([]radarHit(nil), s.Edges...)
	return s
}
func (m *networkMonitor) invalidate() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.generation++
	m.state.Checking = false
}
func classifyNetwork(edges int, dns, doh bool) string {
	if edges == 0 {
		return "offline"
	}
	if edges == 1 && !dns && !doh {
		return "blackout"
	}
	if edges >= 5 && (dns || doh) {
		return "normal"
	}
	return "restricted"
}
func (m *networkMonitor) start(parent context.Context) {
	m.check(parent, false)
	go func() {
		ticker := time.NewTicker(3 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-parent.Done():
				m.mu.Lock()
				if m.cancel != nil {
					m.cancel()
				}
				m.mu.Unlock()
				return
			case <-ticker.C:
				m.check(parent, false)
			}
		}
	}()
}
func (m *networkMonitor) check(parent context.Context, full bool, probeResolvers ...bool) {
	// Background edge monitoring never sends DNS/DoH outside the relay.
	// Only the explicit network-condition diagnostic requests direct probes.
	checkResolvers := len(probeResolvers) > 0 && probeResolvers[0]
	m.mu.Lock()
	// A wide scan can outlast the periodic interval. Let it finish instead of
	// cancelling it every three minutes and remaining in "checking" forever.
	if m.state.Checking && !full {
		m.mu.Unlock()
		return
	}
	if m.cancel != nil {
		m.cancel()
	}
	ctx, cancel := context.WithTimeout(parent, 4*time.Minute)
	m.cancel = cancel
	m.generation++
	generation := m.generation
	m.state.Checking = true
	m.state.Message = "Checking saved Google IPs and network reachability…"
	m.mu.Unlock()
	go func() {
		defer cancel()
		s := m.ui.currentSettings()
		engine := newFrontEngine(s.frontSettings())
		if m.ui.dns != nil {
			engine.dnsStore = m.ui.dns
		}
		forced := s.NetworkMode != "auto"
		if forced {
			engine.setNetworkRoute(true, s.GoogleEdgeIPs)
		}
		var dnsOK, dohOK bool
		provider := s.PreferredDoH
		var detect sync.WaitGroup
		if !forced && checkResolvers {
			detect.Add(2)
			go func() {
				defer detect.Done()
				c, stop := context.WithTimeout(ctx, 3*time.Second)
				defer stop()
				dnsOK = probeDirectDNS(c, []string{"1.1.1.1:53", "8.8.8.8:53"})
			}()
			go func() {
				defer detect.Done()
				c, stop := context.WithTimeout(ctx, 9*time.Second)
				defer stop()
				transport := directProbeTransport()
				defer transport.CloseIdleConnections()
				dohOK, provider = probeDoHProviders(c, uniqueStrings(append([]string{s.PreferredDoH}, dohProviders[:2]...)), transport)
				if provider == "" {
					provider = s.PreferredDoH
				}
			}()
		}
		candidates := append([]string(nil), s.GoogleEdgeIPs...)
		if s.NetworkMode == "single-ip" {
			candidates = []string{defaultBlackoutIP}
		} else {
			candidates = uniqueStrings(append(candidates, defaultBlackoutIP, "216.239.32.120", "216.239.34.120", "216.239.36.120", "142.250.185.100", "142.251.36.100"))
		}
		hits := probeCandidates(ctx, engine, candidates[:1])
		if len(candidates) > 1 {
			hits = mergeRadarHits(hits, probeCandidates(ctx, engine, candidates[1:]))
		}
		if s.NetworkMode != "single-ip" && (len(hits) == 0 || full || (!forced && len(hits) < 5)) {
			scan := &radarScan{}
			if err := scan.Start(ctx, engine, "", "www.google.com"); err == nil {
				ticker := time.NewTicker(300 * time.Millisecond)
			wait:
				for {
					select {
					case <-ctx.Done():
						hits = mergeRadarHits(hits, scan.Snapshot().Found)
						scan.Stop()
						break wait
					case <-ticker.C:
						snap := scan.Snapshot()
						if !snap.Running {
							hits = mergeRadarHits(hits, snap.Found)
							break wait
						}
						m.mu.Lock()
						if m.generation == generation {
							m.state.Message = fmt.Sprintf("Detecting network condition: %d/%d Google candidates checked, %d reachable. DNS and DoH are checked separately.", snap.Done, snap.Total, len(snap.Found))
						}
						m.mu.Unlock()
					}
				}
				ticker.Stop()
			}
		}
		detect.Wait()
		m.mu.RLock()
		current := generation == m.generation
		m.mu.RUnlock()
		if !current {
			return
		}
		if ctx.Err() != nil && len(hits) == 0 {
			m.apply(generation, networkSnapshot{State: "offline", Mode: s.NetworkMode, Restricted: true, Message: "No verified Google edge found before the scan deadline. Results are incomplete; check the connection and run detection again."})
			return
		}
		state := classifyNetwork(len(hits), dnsOK, dohOK)
		if !forced && !checkResolvers && state == "blackout" {
			state = "restricted" // Unchecked resolvers are not failed resolvers.
		}
		if ctx.Err() == context.DeadlineExceeded && state == "blackout" {
			state = "restricted"
		}
		locked := state != "normal" || forced
		message := fmt.Sprintf("%s: %d Google edge(s), DNS=%t, DoH=%t. Websites are relayed through Apps Script; no destination allowlist.", state, len(hits), dnsOK, dohOK)
		if !forced && !checkResolvers {
			message = fmt.Sprintf("%s: %d Google edge(s). Background monitoring does not use direct DNS/DoH. Browsing DNS uses cache/relay; press Detect the network condition for explicit reachability probes.", state, len(hits))
		}
		if m.ui.standaloneActive() {
			message += " Domain fronting remains active; the relay VPN is stopped."
		}
		if ctx.Err() == context.DeadlineExceeded {
			message += " The scan reached its deadline; these are partial results, not a confirmed blackout."
		}
		if forced {
			state = "forced-blackout"
			message = "Forced blackout: no direct DNS/DoH or public-IP probes. All relay and DNS-refresh traffic uses selected Google IPs on TCP 443."
			if s.NetworkMode == "single-ip" {
				message = "Single-IP test: only 216.239.38.120:443 is permitted for network traffic. DNS refresh goes through Apps Script."
			}
		}
		if len(hits) == 0 {
			state = "offline"
			message = "No verified Google edge is reachable. The selected route remains pinned; run Radar or check the connection."
		}
		if ctx.Err() == context.Canceled {
			return
		}
		if !m.apply(generation, networkSnapshot{State: state, Mode: s.NetworkMode, Restricted: locked, DNSWorking: dnsOK, DoHWorking: dohOK, DNSChecked: !forced && checkResolvers, PreferredDoH: provider, Edges: hits, Message: message}) {
			return
		}
	}()
}

// Hold the generation lock across applying a route and publishing the state.
// Cancellation/new modes cannot interleave between a stale check and its write.
func (m *networkMonitor) apply(generation uint64, state networkSnapshot) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if generation != m.generation || m.ui.currentSettings().NetworkMode != state.Mode {
		return false
	}
	ips := []string{}
	for _, hit := range state.Edges {
		ips = append(ips, hit.IP)
		if len(ips) == 5 {
			break
		}
	}
	if state.Mode == "single-ip" {
		ips = []string{defaultBlackoutIP}
	}
	if len(ips) > 0 {
		m.ui.controller.setDetectedRoute(state.Mode, state.Restricted, ips)
		m.ui.persistDetectedEdges(ips, state.PreferredDoH)
	} else {
		// Losing all scan hits must not leave a previously normal relay route
		// unlocked. Keep saved edges as unverified fallback candidates.
		m.ui.controller.setDetectedRoute(state.Mode, state.Restricted, m.ui.currentSettings().GoogleEdgeIPs)
	}
	if m.ui.dns != nil {
		m.ui.dns.restricted.Store(state.Restricted)
	}
	state.Checking, state.CheckedAt = false, time.Now().UTC().Format(time.RFC3339)
	m.state = state
	return true
}
func (m *networkMonitor) finish(generation uint64, s networkSnapshot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if generation != m.generation {
		return
	}
	s.Checking = false
	s.CheckedAt = time.Now().UTC().Format(time.RFC3339)
	m.state = s
}
func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			out = append(out, s)
			seen[s] = true
		}
	}
	return out
}
func directProbeTransport() *http.Transport {
	return &http.Transport{Proxy: nil, DisableKeepAlives: true, TLSHandshakeTimeout: 3 * time.Second, DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext}
}
func probeCandidates(ctx context.Context, engine *frontEngine, ips []string) []radarHit {
	var mu sync.Mutex
	out := []radarHit{}
	var wg sync.WaitGroup
	for _, ip := range uniqueStrings(ips) {
		ip := ip
		wg.Add(1)
		go func() {
			defer wg.Done()
			duration, err := radarProbe(ctx, engine, ip, "www.google.com")
			if err == nil {
				mu.Lock()
				out = append(out, radarHit{IP: ip, LatencyMS: ms(duration)})
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return out[i].LatencyMS < out[j].LatencyMS })
	return out
}
func mergeRadarHits(a, b []radarHit) []radarHit {
	m := map[string]radarHit{}
	for _, hit := range append(a, b...) {
		if old, ok := m[hit.IP]; !ok || hit.LatencyMS < old.LatencyMS {
			m[hit.IP] = hit
		}
	}
	out := []radarHit{}
	for _, hit := range m {
		out = append(out, hit)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LatencyMS < out[j].LatencyMS })
	return out
}

func (ui *clientUI) persistDetectedEdges(ips []string, _ string) {
	ui.mu.Lock()
	defer ui.mu.Unlock()
	s := ui.defaults
	if s.NetworkMode == "single-ip" {
		ips = []string{defaultBlackoutIP}
	}
	s.GoogleEdgeIPs = normalizeEdgeIPs(ips, "")
	if s.NetworkMode != "auto" {
		s.FrontDialHost = s.GoogleEdgeIPs[0]
	}
	// Direct reachability probes are diagnostics, not provider selection.
	// In particular a delayed scan must not overwrite a saved relay provider.
	if err := ui.writeSavedState(s, ui.profiles, ui.activeProfileID); err == nil {
		ui.defaults = s
	}
}
