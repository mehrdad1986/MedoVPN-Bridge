//go:build medofrontlive

package main

import (
	"context"
	"html"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// Explicit opt-in integration check. It reads existing relay credentials and
// performs one DNS lookup, without changing settings, certificates, or proxies.
func TestLiveSingleIPDNSRelay(t *testing.T) {
	settings, _, _, err := loadSavedState(filepath.Join(defaultStateDir(), "medofront-settings.json"), settingsFromDefaults(defaultBrowserProxy, "", ""))
	if err != nil {
		t.Fatal("could not load relay settings:", err)
	}
	if settings.GASURL == "" || settings.AuthKey == "" {
		t.Skip("no saved relay credentials")
	}
	settings.NetworkMode = "single-ip"
	settings = settings.normalized()
	ui := &clientUI{defaults: settings, controller: newController(nil)}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	p, cleanup, err := ui.controlProxy(ctx)
	if err != nil {
		t.Fatal("could not prepare relay control:", err)
	}
	defer cleanup()
	var mu sync.Mutex
	var dials []string
	p.engine.dialObserver = func(address string) { mu.Lock(); dials = append(dials, address); mu.Unlock() }
	ips, err := dnsWireQuery(ctx, "https://dns.google/dns-query", "www.youtube.com", roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return p.relayBuffered(r, r.URL.String())
	}))
	if err != nil {
		message := strings.ReplaceAll(err.Error(), settings.GASURL, "[configured Apps Script deployment]")
		message = strings.ReplaceAll(message, settings.AuthKey, "[configured key]")
		t.Fatal("relayed DNS lookup failed:", message)
	}
	if len(ips) == 0 {
		t.Fatal("relayed DNS returned no addresses")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dials) == 0 {
		t.Fatal("no relay dial was recorded")
	}
	for _, address := range dials {
		if address != defaultBlackoutIP+":443" {
			t.Fatal("relay escaped its single-IP route:", address)
		}
	}
	if p.engine.dnsQueries.Load() != 0 {
		t.Fatal("the client performed a DNS lookup outside the relay payload")
	}
	t.Logf("Validated %d YouTube DNS addresses; %d client dials, all %s:443; no client DNS queries.", len(ips), len(dials), defaultBlackoutIP)
}

// This checks the transport and reports destination access separately. A real
// 403 is evidence of denied access, never a claim that Claude browsing works.
func TestLiveClaudeRelayResponse(t *testing.T) {
	settings, _, _, err := loadSavedState(filepath.Join(defaultStateDir(), "medofront-settings.json"), settingsFromDefaults(defaultBrowserProxy, "", ""))
	if err != nil {
		t.Fatal("could not load relay settings")
	}
	if settings.GASURL == "" || settings.AuthKey == "" {
		t.Skip("no saved relay credentials")
	}
	settings.NetworkMode = "single-ip"
	settings = settings.normalized()
	ui := &clientUI{defaults: settings, controller: newController(nil)}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	p, cleanup, err := ui.controlProxy(ctx)
	if err != nil {
		t.Fatal("could not prepare relay control")
	}
	defer cleanup()
	var mu sync.Mutex
	var dials []string
	p.engine.dialObserver = func(address string) { mu.Lock(); dials = append(dials, address); mu.Unlock() }
	r, _ := http.NewRequestWithContext(ctx, "GET", "https://claude.ai/", nil)
	r.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36")
	r.Header.Set("Accept", "text/html,application/xhtml+xml")
	response, err := p.relayBuffered(r, r.URL.String())
	if err != nil {
		t.Fatal("public Claude transport check:", safeErrorMessage(err))
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		t.Fatal("could not read the public website response")
	}
	title := "(none)"
	if match := regexp.MustCompile(`(?is)<title[^>]*>([^<]*)</title>`).FindSubmatch(body); len(match) > 1 {
		title = strings.Join(strings.Fields(html.UnescapeString(string(match[1]))), " ")
		if len(title) > 160 {
			title = title[:160]
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dials) == 0 || p.engine.dnsQueries.Load() != 0 {
		t.Fatal("relay route was not observed or used client DNS")
	}
	for _, address := range dials {
		if address != defaultBlackoutIP+":443" {
			t.Fatal("public Claude diagnostic escaped the single-IP relay")
		}
	}
	t.Logf("Public Claude response: HTTP %d; access=%t; title=%q; server=%q; cf-mitigated=%q; %d client dials, all %s:443; zero client DNS lookups.", response.StatusCode, response.StatusCode >= 200 && response.StatusCode < 400, title, response.Header.Get("Server"), response.Header.Get("Cf-Mitigated"), len(dials), defaultBlackoutIP)
	if response.StatusCode >= 400 {
		t.Log(destinationMessage("claude.ai", response))
	}
}
