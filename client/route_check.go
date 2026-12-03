package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

func headlessRouteCheck(s relaySettings, target string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	e := newFrontEngine(s.frontSettings())
	attempted := []string{}
	var dialMu sync.Mutex
	e.dialObserver = func(address string) {
		dialMu.Lock()
		attempted = append(attempted, address)
		dialMu.Unlock()
	}
	pool := newFrontTransport(e, s.relayFrontID())
	defer pool.CloseIdleConnections()
	p := &proxyApp{scriptURL: s.GASURL, key: s.AuthKey, http: &http.Client{Transport: pool, CheckRedirect: relayRedirectPolicy(true)}, engine: e, baseCtx: ctx, memBudget: newByteBudget(responseMemoryBudget), metrics: &relayMetrics{}}
	out := map[string]any{"target": target, "mode": s.NetworkMode, "ok": false}
	var err error
	var response *http.Response
	if err = s.validateGASURL(); err == nil && s.AuthKey != "" {
		var r *http.Request
		r, err = http.NewRequestWithContext(ctx, "GET", target, nil)
		if err == nil {
			response, err = p.relayBuffered(r, target)
		}
	} else if err == nil {
		out["error"] = "Apps Script AUTH_KEY is not configured"
	}
	if err != nil {
		message := err.Error()
		if s.GASURL != "" {
			message = strings.ReplaceAll(message, s.GASURL, "[configured Apps Script deployment]")
		}
		out["error"] = message
	}
	if response != nil {
		if response.StatusCode >= 400 {
			out["destination"] = p.destinationStatus()
		}
		n, readErr := io.Copy(io.Discard, response.Body)
		response.Body.Close()
		out["httpStatus"] = response.StatusCode
		out["bytes"] = n
		out["ok"] = readErr == nil && response.StatusCode >= 200 && response.StatusCode < 400
		if readErr != nil {
			out["error"] = readErr.Error()
		}
	}
	dialMu.Lock()
	attempts := append([]string{}, attempted...)
	dialMu.Unlock()
	out["outbound"] = attempts
	out["dnsQueries"] = e.dnsQueries.Load()
	out["dnsFailures"] = e.dnsFailures.Load()
	if s.NetworkMode == "single-ip" {
		for _, address := range attempts {
			if address != defaultBlackoutIP+":443" {
				out["ok"] = false
				out["error"] = "single-IP route invariant violated"
			}
		}
	}
	data, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(data))
	return out["ok"] == true
}

func headlessDNSRefresh(s relaySettings, path string) bool {
	s = s.normalized()
	if err := s.validate(); err != nil {
		fmt.Printf("DNS refresh configuration is invalid: %v\n", err)
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	ui := &clientUI{defaults: s}
	ui.dns = newDNSStore(path)
	ui.dns.lookupRemote = ui.resolveThroughRelay
	ui.dns.refresh(ctx)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for ui.dns.refreshing.Load() {
		select {
		case <-ticker.C:
			fmt.Printf("Relayed DNS bootstrap: %d domains saved\n", len(ui.dns.snapshot()))
		case <-ctx.Done():
			stopCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
			_ = ui.dns.stopRefresh(stopCtx)
			stop()
			_ = ui.dns.save()
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}
	fresh := ui.dns.freshRecordCount()
	ok := ui.dns.lastRefreshOK.Load() && fresh >= 200
	fmt.Printf("Relayed DNS bootstrap: %d unexpired domains saved to %s; success=%t\n%s\n", fresh, path, ok, ui.dns.lastRefresh.Load())
	return ok
}
