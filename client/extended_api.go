package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Forms and test payloads may contain stale mode/edge fields. Only the explicit
// network control may relax a forced route; a diagnostic must never do so.
func (ui *clientUI) constrainRequestSettings(s relaySettings) relaySettings {
	active := ui.currentSettings()
	s.NetworkMode, s.BlackoutMode = active.NetworkMode, active.BlackoutMode
	if active.NetworkMode != "auto" {
		s.NetworkMode, s.BlackoutMode = active.NetworkMode, true
		s.GoogleEdgeIPs = append([]string(nil), active.GoogleEdgeIPs...)
		s.FrontID, s.FrontSNI, s.FrontDialHost = active.FrontID, active.FrontSNI, active.FrontDialHost
		s.Standalone = false
	}
	return s.normalized()
}

// Every control-plane request (DNS refresh, provider API, Worker test) uses the
// same Apps Script path as the browser. Never fall back to a direct connection.
func (ui *clientUI) relayControl(r *http.Request) (*http.Response, error) {
	p, closePool, err := ui.controlProxy(r.Context())
	if err != nil {
		return nil, err
	}
	defer closePool()
	return p.relayBuffered(r, r.URL.String())
}
func (ui *clientUI) controlProxy(ctx context.Context) (*proxyApp, func(), error) {
	if ui.standaloneActive() {
		return nil, nil, errors.New("relay VPN is stopped while Domain fronting is active")
	}
	s := ui.currentSettings()
	if ui.controller != nil {
		if active, running := ui.controller.activeSettings(); running {
			s = active
		}
	}
	if err := s.validateGASURL(); err != nil {
		return nil, nil, err
	}
	if s.AuthKey == "" {
		return nil, nil, errors.New("configure the Apps Script AUTH_KEY first")
	}
	ctx, cancelScope, err := ui.relayScope(ctx)
	if err != nil {
		return nil, nil, err
	}
	e := newFrontEngine(s.frontSettings())
	e.dnsStore = ui.dns
	if ui.network != nil {
		state := ui.network.snapshot()
		if state.Mode == s.NetworkMode && len(state.Edges) > 0 {
			ips := []string{}
			for _, hit := range state.Edges {
				ips = append(ips, hit.IP)
			}
			if s.NetworkMode == "auto" {
				e.setNetworkRoute(state.Restricted, s.relayEdgeCandidates(ips))
			}
		}
	}
	pool := newFrontTransport(e, s.relayFrontID())
	p := &proxyApp{scriptURL: s.GASURL, key: s.AuthKey, http: &http.Client{Transport: meteredTransport{base: pool, ledger: ui.usage}, CheckRedirect: relayRedirectPolicy(true)}, engine: e, baseCtx: ctx, metrics: &relayMetrics{}, memBudget: newByteBudget(32 << 20), relaySlots: make(chan struct{}, 2), usage: ui.usage}
	return p, func() { cancelScope(); pool.CloseIdleConnections() }, nil
}
func (ui *clientUI) configuredWorkerHealth(ctx context.Context, workerURL, workerKey string) (string, error) {
	u, err := url.Parse(workerURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return "", errors.New("the optional Worker URL must be an HTTPS URL without credentials")
	}
	p, closePool, err := ui.controlProxy(ctx)
	if err != nil {
		return "", err
	}
	defer closePool()
	encoded, err := json.Marshal(map[string]any{"k": p.key, "u": "https://medofront.internal/health", "m": "GET", "a": "worker-health", "workerURL": workerURL, "workerKey": workerKey})
	if err != nil {
		return "", err
	}
	r, _ := http.NewRequestWithContext(ctx, "GET", "https://medofront.internal/health", nil)
	resp, _, _, err := p.relayOnce(p.baseCtx, r, r.URL.String(), encoded)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil {
		return "", err
	}
	var health struct {
		Service string `json:"service"`
		Host    string `json:"host"`
	}
	if resp.StatusCode != 200 || len(data) > 4096 || json.Unmarshal(data, &health) != nil || health.Service != "medofront-worker" || !strings.EqualFold(health.Host, u.Hostname()) {
		return "", errors.New("the configured Worker health check did not match its hostname; update code.gs and worker.js to enable independent Worker diagnostics")
	}
	return string(data), nil
}
func (ui *clientUI) resolveThroughRelay(ctx context.Context, host string) ([]net.IP, error) {
	s := ui.currentSettings()
	endpoint := relayDoHEndpoint(s)
	return dnsWireQuery(ctx, endpoint, host, roundTripFunc(ui.relayControl))
}

func (ui *clientUI) exchangeDNSThroughRelay(ctx context.Context, query []byte) ([]byte, error) {
	return dnsWireExchange(ctx, relayDoHEndpoint(ui.currentSettings()), query, roundTripFunc(ui.relayControl))
}

func (ui *clientUI) serveExtendedAPI(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	switch path {
	case "/api/dashboard", "/api/network/status", "/api/dns/status", "/api/usage", "/api/relay/history", "/api/dns/export":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return true
		}
	case "/api/network/check", "/api/dns/refresh", "/api/dns/import", "/api/dns/windows", "/api/dns/browser", "/api/dns/test-providers", "/api/dns/provider", "/api/relay/remember", "/api/diagnostics", "/api/provider/query":
		if !ui.requireJSONPost(w, r) {
			return true
		}
	default:
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 75*time.Second)
	defer cancel()
	if ui.standaloneActive() && (path == "/api/dns/refresh" || path == "/api/dns/test-providers" || path == "/api/provider/query") {
		ui.writeJSONError(w, 409, "The relay VPN is stopped while Domain fronting is active. These relay services resume when you start the relay VPN.")
		return true
	}
	switch path {
	case "/api/dashboard":
		ui.mu.RLock()
		history := append([]string(nil), ui.relayHistory...)
		ui.mu.RUnlock()
		var network any
		if ui.network != nil {
			network = ui.network.snapshot()
		}
		dns := ui.resolverStatus(false)
		ui.writeJSON(w, map[string]any{"network": network, "dns": dns, "usage": ui.usage.snapshot(ui.currentSettings()), "providers": dohProviders, "history": history, "googleEdgeIPs": ui.currentSettings().GoogleEdgeIPs})
	case "/api/network/status":
		if ui.network == nil {
			ui.writeJSON(w, map[string]any{"state": "not initialized"})
		} else {
			ui.writeJSON(w, ui.network.snapshot())
		}
	case "/api/network/check":
		var req struct {
			Mode string `json:"mode"`
			Full bool   `json:"full"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			ui.writeJSONError(w, 400, "invalid network request")
			break
		}
		if ui.network == nil {
			ui.writeJSONError(w, 503, "network monitor not initialized")
			break
		}
		if req.Mode != "" && req.Mode != "auto" {
			ui.writeJSONError(w, 400, "network condition is detected automatically; this control does not force a blackout")
			break
		}
		s := ui.currentSettings()
		s.NetworkMode, s.BlackoutMode = "auto", false
		if active, running := ui.controller.activeSettings(); running {
			s.Standalone = active.Standalone
		}
		if err := ui.saveSettings(s); err != nil {
			ui.writeJSONError(w, 400, err.Error())
			break
		}
		ui.network.invalidate()
		radar.Stop()
		ui.controller.adoptAutomaticDetection(s)
		ui.network.check(ui.serviceContext(), req.Full, true)
		ui.writeJSON(w, map[string]any{"ok": true, "message": "Detecting the network condition: searching Google IPs and checking DNS and DoH. One reachable Google IP plus unavailable DNS and DoH is classified as blackout. The current browsing mode stays active.", "settings": s.normalized()})
	case "/api/dns/status":
		if ui.dns == nil {
			ui.writeJSONError(w, 503, "DNS service not initialized")
			break
		}
		ui.writeJSON(w, ui.resolverStatus(true))
	case "/api/dns/provider":
		var req struct {
			Provider string `json:"provider"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			ui.writeJSONError(w, 400, "invalid DNS provider request")
			break
		}
		if err := ui.saveDNSProvider(req.Provider); err != nil {
			ui.writeJSONError(w, 400, err.Error())
			break
		}
		ui.writeJSON(w, map[string]any{"ok": true, "preferredDoH": req.Provider, "message": "DNS provider saved. New mini-DNS cache misses and refreshes use this provider through Apps Script and the Worker. Existing cached answers remain valid."})
	case "/api/dns/export":
		if ui.dns == nil {
			ui.writeJSONError(w, 503, "DNS service not initialized")
			break
		}
		w.Header().Set("Content-Disposition", "attachment; filename=medofront-dns.json")
		ui.writeJSON(w, ui.dns.snapshot())
	case "/api/dns/refresh":
		if ui.dns == nil {
			ui.writeJSONError(w, 503, "DNS service not initialized")
			break
		}
		if ui.dns.refresh(ui.serviceContext()) {
			ui.writeJSON(w, map[string]any{"ok": true, "message": "Refreshing global-site DNS through Apps Script → Worker → DoH. Cached answers remain available offline."})
		} else {
			ui.writeJSON(w, map[string]any{"ok": true, "message": "A DNS refresh is already running."})
		}
	case "/api/dns/import":
		data, err := io.ReadAll(r.Body)
		if err != nil {
			ui.writeJSONError(w, 400, err.Error())
			break
		}
		n, err := ui.dns.importJSON(data)
		if err != nil {
			ui.writeJSONError(w, 400, err.Error())
			break
		}
		ui.writeJSON(w, map[string]any{"ok": true, "message": fmt.Sprintf("Imported %d validated global DNS records; private addresses and .ir names were excluded.", n)})
	case "/api/dns/windows":
		if runtime.GOOS != "windows" {
			ui.writeJSONError(w, 400, "Windows DNS import is available on Windows only")
			break
		}
		cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", `@(Get-DnsClientCache -ErrorAction Stop | Where-Object { $_.Type -eq 1 -or $_.Type -eq 28 } | ForEach-Object { @{host=$_.Entry; ips=@($_.Data); source='Windows DNS cache'} }) | ConvertTo-Json -Depth 4 -Compress`)
		data, err := cmd.Output()
		if err != nil {
			ui.writeJSONError(w, 400, "cannot read Windows DNS cache: "+err.Error())
			break
		}
		if strings.TrimSpace(string(data)) == "" {
			data = []byte("[]")
		}
		n, err := ui.dns.importJSON(data)
		if err != nil {
			ui.writeJSONError(w, 400, err.Error())
			break
		}
		ui.writeJSON(w, map[string]any{"ok": true, "message": fmt.Sprintf("Imported %d public Windows DNS cache records.", n)})
	case "/api/dns/browser":
		data, err := io.ReadAll(r.Body)
		if err != nil {
			ui.writeJSONError(w, 400, err.Error())
			break
		}
		n, err := ui.importBrowserDNS(data)
		if err != nil {
			ui.writeJSONError(w, 400, err.Error())
			break
		}
		ui.writeJSON(w, map[string]any{"ok": true, "message": fmt.Sprintf("Imported %d browser DNS records from the supplied net-export JSON.", n)})
	case "/api/dns/test-providers":
		results := ui.testProviders(ctx)
		ui.writeJSON(w, map[string]any{"ok": true, "providers": results, "route": "Apps Script relay (no direct DoH connections)"})
	case "/api/usage":
		ui.writeJSON(w, ui.usage.snapshot(ui.currentSettings()))
	case "/api/relay/history":
		ui.mu.RLock()
		history := append([]string(nil), ui.relayHistory...)
		ui.mu.RUnlock()
		ui.writeJSON(w, map[string]any{"urls": history})
	case "/api/relay/remember":
		var input struct {
			URL string `json:"url"`
		}
		if json.NewDecoder(r.Body).Decode(&input) != nil {
			ui.writeJSONError(w, 400, "invalid URL request")
			break
		}
		if err := ui.rememberRelay(input.URL); err != nil {
			ui.writeJSONError(w, 400, err.Error())
			break
		}
		ui.writeJSON(w, map[string]any{"ok": true})
	case "/api/diagnostics":
		var input struct {
			Target string `json:"target"`
		}
		_ = json.NewDecoder(r.Body).Decode(&input)
		ui.writeJSON(w, ui.runDiagnostics(ctx, input.Target))
	case "/api/provider/query":
		var input struct {
			Provider string `json:"provider"`
			Action   string `json:"action"`
		}
		if json.NewDecoder(r.Body).Decode(&input) != nil {
			ui.writeJSONError(w, 400, "invalid provider request")
			break
		}
		result, err := ui.queryProvider(ctx, input.Provider, input.Action)
		if err != nil {
			ui.writeJSONError(w, 400, err.Error())
			break
		}
		ui.writeJSON(w, map[string]any{"ok": true, "result": result, "route": "Apps Script relay"})
	}
	return true
}

type providerProbe struct {
	URL     string  `json:"url"`
	OK      bool    `json:"ok"`
	Latency float64 `json:"latencyMs"`
	Error   string  `json:"error,omitempty"`
}

func (ui *clientUI) testProviders(ctx context.Context) []providerProbe {
	results := make([]providerProbe, len(dohProviders))
	slots := make(chan struct{}, 4)
	done := make(chan int, len(results))
	for i, endpoint := range dohProviders {
		i, endpoint := i, endpoint
		go func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				results[i] = providerProbe{URL: endpoint, Error: ctx.Err().Error()}
				done <- i
				return
			}
			start := time.Now()
			_, err := dnsWireQuery(ctx, endpoint, "example.com", roundTripFunc(ui.relayControl))
			result := providerProbe{URL: endpoint, OK: err == nil, Latency: ms(time.Since(start))}
			if err != nil {
				result.Error = err.Error()
			}
			results[i] = result
			done <- i
		}()
	}
	for range results {
		<-done
	}
	return results
}
func (ui *clientUI) importBrowserDNS(data []byte) (int, error) {
	var root any
	if err := json.Unmarshal(data, &root); err != nil {
		return 0, err
	}
	n := 0
	var walk func(any, int)
	walk = func(value any, depth int) {
		if depth > 40 {
			return
		}
		switch v := value.(type) {
		case map[string]any:
			host, _ := v["host"].(string)
			if host == "" {
				host, _ = v["hostname"].(string)
			}
			if strings.Contains(host, "://") {
				if u, err := url.Parse(host); err == nil {
					host = u.Hostname()
				}
			}
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
			ips := []string{}
			for _, key := range []string{"addresses", "ip_addresses", "address_list", "ips"} {
				if values, ok := v[key].([]any); ok {
					for _, a := range values {
						if text, ok := a.(string); ok {
							if h, _, err := net.SplitHostPort(text); err == nil {
								text = h
							}
							ips = append(ips, text)
						}
					}
				}
			}
			if len(ips) > 0 && ui.dns.addRecord(storedDNSRecord{Host: host, IPs: ips, Source: "browser net-export"}) {
				n++
			}
			for _, child := range v {
				walk(child, depth+1)
			}
		case []any:
			for _, child := range v {
				walk(child, depth+1)
			}
		}
	}
	walk(root, 0)
	return n, ui.dns.save()
}
