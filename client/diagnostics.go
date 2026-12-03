package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func rememberURL(history []string, raw string) []string {
	raw = strings.TrimSpace(raw)
	if (relaySettings{GASURL: raw}).validateGASURL() != nil {
		return history
	}
	for _, old := range history {
		if old == raw {
			return history
		}
	}
	return append(history, raw)
}
func loadRelayHistory(path string) []string {
	var state savedGUIState
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &state)
	}
	history := append([]string(nil), state.RelayHistory...)
	history = rememberURL(history, state.Settings.GASURL)
	for _, p := range state.Profiles {
		history = rememberURL(history, p.GASURL)
	}
	return history
}
func (ui *clientUI) rememberRelay(raw string) error {
	if err := (relaySettings{GASURL: raw}).validateGASURL(); err != nil {
		return err
	}
	ui.mu.Lock()
	defer ui.mu.Unlock()
	ui.relayHistory = rememberURL(ui.relayHistory, raw)
	return ui.writeSavedState(ui.defaults, ui.profiles, ui.activeProfileID)
}

type diagnosticCheck struct {
	Name    string  `json:"name"`
	OK      bool    `json:"ok"`
	Status  string  `json:"status"`
	Message string  `json:"message"`
	Latency float64 `json:"latencyMs,omitempty"`
}

func (ui *clientUI) runDiagnostics(ctx context.Context, target string) map[string]any {
	s := ui.currentSettings()
	s.Standalone = false
	if active, running := ui.controller.activeSettings(); running {
		s = active
	}
	checks := []diagnosticCheck{}
	add := func(name string, ok bool, msg string) {
		status := "failed"
		if ok {
			status = "passed"
		}
		checks = append(checks, diagnosticCheck{Name: name, OK: ok, Status: status, Message: msg})
	}
	conflicts := activeVPNConflicts()
	add("VPN conflicts", len(conflicts) == 0, strings.Join(conflicts, ", "))
	if len(conflicts) == 0 {
		checks[len(checks)-1].Message = "No known active VPN adapter found. Unknown/custom adapters may need manual inspection."
	}
	err := s.validate()
	add("Configuration", err == nil, errorMessage(err, "Relay and network settings are valid."))
	ca := ui.ca.Status()
	add("HTTPS certificate", ca.Exists, "Check Certificate tab for trust status. A generated certificate must be trusted by the browser.")
	address := ui.controller.browserAddress()
	if address != "" {
		add("Browser listener", true, "Listening at "+address)
	} else {
		listener, listenErr := net.Listen("tcp", s.browserAddress())
		if listenErr == nil {
			listener.Close()
		}
		add("Browser listener port", listenErr == nil, errorMessage(listenErr, "Port is available; press Start to enable browsing."))
	}
	if ui.systemProxy != nil {
		on, msg := ui.systemProxy.Status()
		checks = append(checks, diagnosticCheck{Name: "Windows proxy", OK: on, Status: "info", Message: msg})
	}
	e := ui.controller.buildEngine(s)
	if _, running := ui.controller.activeSettings(); running {
		e = ui.controller.engineSnapshot()
	}
	if s.Standalone {
		front := testFronting(ctx, e, s)
		for _, d := range front.Destinations {
			message := fmt.Sprintf("%s: HTTP %d (%d bytes) through %s", d.URL, d.Status, d.Bytes, d.Profile)
			if d.Error != "" {
				message += ": " + d.Error
			}
			checks = append(checks, diagnosticCheck{Name: "Fronting " + d.URL, OK: d.OK, Status: passStatus(d.OK), Message: message})
		}
		if len(front.Destinations) == 0 {
			add("Fronting destinations", false, front.Message)
		}
		if target != "" {
			d := testFrontingDestinations(ctx, e, []string{target})
			add("Website test", d.OK, d.Message)
		}
	} else {
		front := testRelayAnchor(ctx, e, s)
		checks = append(checks, diagnosticCheck{Name: "Google edge TLS", OK: front.FrontWorking, Status: passStatus(front.FrontWorking), Message: front.Message, Latency: front.LatencyMS})
	}
	if !s.Standalone {
		start := time.Now()
		probe, _ := http.NewRequestWithContext(ctx, "GET", "https://www.gstatic.com/generate_204", nil)
		resp, relayErr := ui.relayControl(probe)
		code := 0
		if resp != nil {
			code = resp.StatusCode
			resp.Body.Close()
		}
		good := relayErr == nil && code == 204
		checks = append(checks, diagnosticCheck{Name: "Apps Script → Worker → internet", OK: good, Status: passStatus(good), Message: errorMessage(relayErr, fmt.Sprintf("Remote HTTP %d", code)), Latency: ms(time.Since(start))})
		workerReq, _ := http.NewRequestWithContext(ctx, "GET", "https://medofront.internal/health", nil)
		workerResp, workerErr := ui.relayControl(workerReq)
		workerText := ""
		if workerResp != nil {
			b, _ := io.ReadAll(io.LimitReader(workerResp.Body, 4096))
			workerText = string(b)
			workerResp.Body.Close()
		}
		add("Worker capabilities", workerErr == nil && strings.Contains(workerText, "medofront-worker"), errorMessage(workerErr, workerText))
		if s.WorkerURL != "" {
			health, healthErr := ui.configuredWorkerHealth(ctx, s.WorkerURL, s.WorkerKey)
			add("Configured Worker (Apps Script → Worker)", healthErr == nil, errorMessage(healthErr, health))
		}
		if target != "" {
			u, parseErr := url.Parse(target)
			if parseErr != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
				add("Website test", false, "Enter an absolute http:// or https:// URL.")
			} else {
				r, _ := http.NewRequestWithContext(ctx, "GET", target, nil)
				response, requestErr := ui.relayControl(r)
				code := 0
				size := int64(0)
				message := ""
				if response != nil {
					code = response.StatusCode
					size = response.ContentLength
					if code >= 400 {
						message = destinationMessage(u.Hostname(), response)
					}
					response.Body.Close()
				}
				if message == "" {
					message = fmt.Sprintf("%s returned HTTP %d (%d bytes) through Apps Script.", u.Hostname(), code, size)
				}
				add("Website test", requestErr == nil && code >= 200 && code < 400, errorMessage(requestErr, message))
			}
		}
	}
	if ui.dns != nil {
		records := ui.dns.snapshot()
		address, listening := ui.dns.listenerStatus()
		resolver := ui.resolverStatus(false)
		listenerMessage := "UDP/TCP " + address
		if notice, _ := resolver["listenerNotice"].(string); notice != "" {
			listenerMessage += ". " + notice
		}
		if bindError, _ := resolver["listenerError"].(string); bindError != "" {
			listenerMessage += ". " + bindError
		}
		add("Mini DNS listener", listening, listenerMessage)
		add("Persistent DNS cache", len(records) > 0, fmt.Sprintf("%d validated domains saved; %d domains in refresh manifest. Missing records are not fabricated.", len(records), len(uniqueStrings(seedDomains))))
		message := fmt.Sprint(resolver["route"])
		if provider, _ := resolver["activeDoH"].(string); provider != "" {
			message += ". Mini-DNS provider: " + provider
		}
		message += ". " + fmt.Sprint(resolver["destinationDNS"]) + " No direct DNS or DoH fallback is used for browsing."
		checks = append(checks, diagnosticCheck{Name: "DNS route", OK: true, Status: "info", Message: message})
	}
	all := true
	for _, c := range checks {
		if c.Status == "failed" {
			all = false
		}
	}
	return map[string]any{"ok": true, "healthy": all, "checks": checks, "checkedAt": time.Now().UTC().Format(time.RFC3339), "note": "Checks use the active browsing mode. HTTP responses do not verify login flows, video playback, or support for every website."}
}
func errorMessage(err error, success string) string {
	if err != nil {
		return err.Error()
	}
	return success
}
func passStatus(ok bool) string {
	if ok {
		return "passed"
	}
	return "failed"
}

func (ui *clientUI) queryProvider(ctx context.Context, provider, action string) (any, error) {
	s := ui.currentSettings()
	method := "GET"
	endpoint, token := "", ""
	var payload any
	switch provider {
	case "cloudflare":
		token = s.CloudflareAPIToken
		if token == "" {
			return nil, errors.New("enter a Cloudflare API token with read permissions")
		}
		base := "https://api.cloudflare.com/client/v4/accounts/" + url.PathEscape(s.CloudflareAccountID) + "/workers/scripts/" + url.PathEscape(s.CloudflareWorkerName)
		switch action {
		case "verify":
			endpoint = "https://api.cloudflare.com/client/v4/user/tokens/verify"
		case "settings":
			endpoint = base + "/settings"
		case "deployments":
			endpoint = base + "/deployments"
		case "logs":
			method = "POST"
			endpoint = "https://api.cloudflare.com/client/v4/accounts/" + url.PathEscape(s.CloudflareAccountID) + "/workers/observability/telemetry/query"
			now := time.Now()
			payload = map[string]any{"queryId": "medofront-recent-logs", "dry": true, "view": "events", "limit": 50, "timeframe": map[string]int64{"from": now.Add(-time.Hour).UnixMilli(), "to": now.UnixMilli()}, "parameters": map[string]any{"datasets": []string{}, "filterCombination": "and", "filters": []any{map[string]any{"key": "$metadata.service", "operation": "eq", "type": "string", "value": s.CloudflareWorkerName}}}}
		case "analytics":
			method = "POST"
			endpoint = "https://api.cloudflare.com/client/v4/graphql"
			now := time.Now().UTC()
			payload = map[string]any{"query": `query($accountTag: string, $start: string, $end: string, $script: string) { viewer { accounts(filter: {accountTag: $accountTag}) { workersInvocationsAdaptive(limit: 100, filter: {scriptName: $script, datetime_geq: $start, datetime_leq: $end}) { sum { requests errors subrequests } dimensions { datetime status } } } } }`, "variables": map[string]string{"accountTag": s.CloudflareAccountID, "script": s.CloudflareWorkerName, "start": now.Truncate(24 * time.Hour).Format(time.RFC3339), "end": now.Format(time.RFC3339)}}
		default:
			return nil, errors.New("supported Cloudflare actions: verify, settings, deployments, analytics")
		}
	case "google":
		token = s.GoogleAccessToken
		if token == "" || s.GoogleScriptID == "" {
			return nil, errors.New("enter the Apps Script project ID and an OAuth access token with script.processes/project read scopes")
		}
		switch action {
		case "processes":
			endpoint = "https://script.googleapis.com/v1/processes:listScriptProcesses?scriptId=" + url.QueryEscape(s.GoogleScriptID) + "&pageSize=50"
		case "deployments":
			endpoint = "https://script.googleapis.com/v1/projects/" + url.PathEscape(s.GoogleScriptID) + "/deployments"
		default:
			return nil, errors.New("supported Google actions: processes, deployments")
		}
	default:
		return nil, errors.New("choose cloudflare or google")
	}
	var body io.Reader
	if payload != nil {
		b, _ := json.Marshal(payload)
		body = bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Accept", "application/json")
	if payload != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := ui.relayControl(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	var result any
	if json.Unmarshal(data, &result) != nil {
		return nil, fmt.Errorf("provider returned HTTP %d and non-JSON content", resp.StatusCode)
	}
	return map[string]any{"httpStatus": resp.StatusCode, "data": result}, nil
}
