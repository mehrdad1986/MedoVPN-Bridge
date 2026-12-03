package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

func relayDoHEndpoint(s relaySettings) string {
	for _, provider := range dohProviders {
		if provider == s.PreferredDoH {
			return provider
		}
	}
	return dohProviders[0]
}

func (d *dnsStore) startPreferredServer(ctx context.Context, requested string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d.mu.RLock()
	running := d.udp != nil || d.tcp != nil
	d.mu.RUnlock()
	if running {
		return fmt.Errorf("mini DNS listener is already running")
	}
	host, _, err := net.SplitHostPort(requested)
	if err != nil || !isLoopback(host) {
		return fmt.Errorf("mini DNS listener must use a loopback address")
	}
	d.mu.Lock()
	d.listenRequested = requested
	d.mu.Unlock()
	firstErr := d.startServer(ctx, requested)
	err = firstErr
	if firstErr != nil && ctx.Err() == nil {
		for attempt := 0; attempt < 4; attempt++ {
			err = d.startServer(ctx, net.JoinHostPort(host, "0"))
			if err == nil || ctx.Err() != nil {
				break
			}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.listenNotice, d.listenError = "", ""
	if err == nil && (d.udp == nil || d.tcp == nil) {
		err = ctx.Err()
		if err == nil {
			err = fmt.Errorf("mini DNS listener stopped during startup")
		}
	}
	if err != nil {
		d.listenError = err.Error()
		return err
	}
	if firstErr != nil {
		d.listenNotice = fmt.Sprintf("Configured DNS port %s was unavailable; using %s for both UDP and TCP. Windows DNS settings were not changed.", requested, d.tcp.Addr().String())
	}
	return nil
}

func (ui *clientUI) saveDNSProvider(provider string) error {
	valid := false
	for _, listed := range dohProviders {
		valid = valid || provider == listed
	}
	if !valid {
		return fmt.Errorf("select a listed DNS-over-HTTPS provider")
	}
	ui.mu.Lock()
	defer ui.mu.Unlock()
	s := ui.defaults
	s.PreferredDoH = provider
	if err := ui.writeSavedState(s, ui.profiles, ui.activeProfileID); err != nil {
		return err
	}
	ui.defaults = s
	return nil
}

// This reports operational resolution, separately from optional explicit
// reachability probes. Destination websites are resolved at the remote fetch;
// mini-DNS cache misses and updates use the displayed DoH through the relay.
func (ui *clientUI) resolverStatus(includeRecords bool) map[string]any {
	s := ui.currentSettings()
	mode, route, active := "relayed", "Persistent cache -> Apps Script -> Worker -> DoH", relayDoHEndpoint(s)
	if ui.standaloneActive() {
		mode, route, active = "standalone-fronted", "Browsing: persistent cache -> fronted DoH; Apps Script relay stopped. Mini DNS listener: saved answers only.", "dns.google (8.8.8.8 / 8.8.4.4), cloudflare-dns.com fallback"
	}
	status := map[string]any{
		"mode": mode, "route": route, "activeDoH": active, "configuredDoH": relayDoHEndpoint(s), "directDNS": false,
		"destinationDNS":     "Relay websites are resolved by the remote Worker fetch, not by a client DNS server.",
		"relayEntryDNS":      "Selected Google IPv4 addresses; no client DNS lookup for the relay entry.",
		"configuredListener": s.DNSListen, "listener": s.DNSListen, "listening": false,
		"seedDomains": len(uniqueStrings(seedDomains)), "providers": dohProviders,
	}
	if mode == "standalone-fronted" {
		status["destinationDNS"] = "Standalone browsing resolves new CDN names through TLS-fronted DoH on TCP 443 without Apps Script or system DNS. Video requests use the actual video CDN."
		status["relayEntryDNS"] = "Apps Script relay is stopped."
		if ui.controller != nil {
			if e := ui.controller.engineSnapshot(); e != nil {
				status["frontedQueries"], status["frontedFailures"] = e.dnsQueries.Load(), e.dnsFailures.Load()
			}
		}
	}
	if ui.dns == nil {
		return status
	}
	d := ui.dns
	address, listening := d.listenerStatus()
	if address != "" {
		status["listener"] = address
	}
	status["listening"] = listening
	d.mu.RLock()
	status["count"], status["listenerNotice"], status["listenerError"] = len(d.records), d.listenNotice, d.listenError
	d.mu.RUnlock()
	status["cacheHits"], status["relayQueries"], status["relayFailures"] = d.cacheHits.Load(), d.remoteQueries.Load(), d.remoteFailures.Load()
	status["lastSource"], status["lastError"] = d.lastSource.Load(), d.lastError.Load()
	status["refreshing"], status["lastRefresh"], status["saveError"] = d.refreshing.Load(), d.lastRefresh.Load(), d.saveError.Load()
	status["restricted"] = d.restricted.Load()
	if includeRecords {
		status["records"] = d.snapshot()
	}
	return status
}

type destinationResponse struct {
	Status    int    `json:"status"`
	Host      string `json:"host"`
	Message   string `json:"message"`
	CheckedAt string `json:"checkedAt"`
}

func destinationMessage(host string, response *http.Response) string {
	message := fmt.Sprintf("%s returned HTTP %d through the relay.", host, response.StatusCode)
	if response.StatusCode == 403 {
		if strings.EqualFold(response.Header.Get("Cf-Mitigated"), "challenge") {
			return message + " The destination returned an access challenge for the remote exit; the relay connection succeeded. Changing local DNS does not change that exit."
		}
		return message + " The destination refused access. This is a website response, not a DNS or relay-connection failure."
	}
	if response.StatusCode == 429 {
		return message + " The destination is rate-limiting the remote exit."
	}
	return message
}

func (p *proxyApp) recordDestinationStatus(target string, response *http.Response) {
	u, err := url.Parse(target)
	if err != nil {
		return
	}
	if response.StatusCode < 400 {
		if previous := p.destinationStatus(); previous.Host == u.Hostname() {
			p.lastDestination.Store(destinationResponse{})
		}
		return
	}
	p.lastDestination.Store(destinationResponse{response.StatusCode, u.Hostname(), destinationMessage(u.Hostname(), response), time.Now().UTC().Format(time.RFC3339)})
}

func (p *proxyApp) destinationStatus() destinationResponse {
	if status := p.lastDestination.Load(); status != nil {
		return status.(destinationResponse)
	}
	return destinationResponse{}
}

var errorURLPattern = regexp.MustCompile(`https?://[^\s"<>]+`)
var logUUIDPattern = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func safeURLLog(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "[URL]"
	}
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	if isRelayHost(u.Hostname()) {
		return u.Scheme + "://" + u.Host + "/[relay]"
	}
	u.Path = logUUIDPattern.ReplaceAllString(u.Path, "[id]")
	u.RawPath = ""
	if len(u.Path) > 160 {
		u.Path = u.Path[:160] + "..."
	}
	return u.String()
}

func safeErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	return errorURLPattern.ReplaceAllStringFunc(err.Error(), safeURLLog)
}
