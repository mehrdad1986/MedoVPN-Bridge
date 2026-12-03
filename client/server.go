// MedoFront Bridge - local control panel (HTTP API + UI).
//
// The API deliberately keeps the shape the MedoVPN GUI used where it still
// makes sense, so behaviour is familiar, but every V2RayNG endpoint is gone:
// there is nothing to probe, connect or configure outside this process.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type clientUI struct {
	mu              sync.RWMutex
	controlMu       sync.Mutex
	relayMu         sync.Mutex
	relayContext    context.Context
	relayCancel     context.CancelFunc
	relaySuspended  atomic.Bool
	defaults        relaySettings
	profiles        []gasProfile
	activeProfileID string
	settingsLocked  error
	controller      *proxyController
	systemProxy     systemProxyControl
	ca              *caManager
	engine          *frontEngine
	logs            *logBuffer
	guiAddress      string
	probeToken      string
	settingsFile    string
	quit            chan struct{}
	quitOnce        sync.Once
	closing         atomic.Bool
	serviceCtx      context.Context
	serviceCancel   context.CancelFunc
	dns             *dnsStore
	usage           *usageLedger
	network         *networkMonitor
	relayHistory    []string
}

// ---------------------------------------------------------------------------
// Routing
// ---------------------------------------------------------------------------

func (ui *clientUI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !localRequestHost(r.Host) {
		http.Error(w, "the control panel accepts loopback requests only", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	// Serialize configuration/lifecycle mutations without making diagnostics or
	// status polling hold this lock while they wait for the network.
	if r.Method == http.MethodPost {
		switch r.URL.Path {
		case "/api/start", "/api/fronting/start", "/api/fronting/stop", "/api/stop", "/api/quit", "/api/network/check", "/api/settings/save", "/api/settings/import", "/api/profiles/save", "/api/profiles/select", "/api/profiles/delete", "/api/radar/start", "/api/radar/stop", "/api/radar/pin", "/api/system-proxy", "/api/ca/generate", "/api/ca/upload", "/api/ca/forget", "/api/ca/install", "/api/dns/provider":
			ui.controlMu.Lock()
			defer ui.controlMu.Unlock()
		}
	}
	// Check after taking controlMu as well: a Start queued behind Quit must
	// not recreate the listener after shutdown has already stopped it.
	if r.Method == http.MethodPost && r.URL.Path != "/api/quit" && ui.closing.Load() {
		ui.writeJSONError(w, http.StatusServiceUnavailable, "MedoFront is closing")
		return
	}
	if ui.serviceCtx != nil {
		ctx, cancel := context.WithCancel(r.Context())
		stop := context.AfterFunc(ui.serviceCtx, cancel)
		defer func() { stop(); cancel() }()
		r = r.WithContext(ctx)
	}
	if ui.serveExtendedAPI(w, r) {
		return
	}
	switch r.URL.Path {
	case "/":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		ui.servePage(w)
	case "/api/status":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		snapshot := ui.controller.snapshot()
		snapshot.CA = ui.ca.Status()
		if ui.systemProxy != nil {
			snapshot.SystemProxyEnabled, snapshot.SystemProxyMessage = ui.systemProxy.Status()
		}
		ui.writeJSON(w, snapshot)
	case "/api/logs":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		ui.writeJSON(w, map[string]any{"lines": ui.logs.snapshot()})
	case "/api/fronts":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		ui.writeJSON(w, map[string]any{"fronts": builtInFronts()})
	case "/api/ui-log":
		if !ui.requireJSONPost(w, r) {
			return
		}
		var report struct {
			Message string `json:"message"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 2048)).Decode(&report); err != nil {
			http.Error(w, "invalid log message", http.StatusBadRequest)
			return
		}
		message := strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(report.Message))
		if message == "" {
			http.Error(w, "log message is empty", http.StatusBadRequest)
			return
		}
		if len(message) > 1200 {
			message = message[:1200]
		}
		log.Printf("[GUI] %s", message)
		ui.writeJSON(w, map[string]any{"ok": true})

	// ---- certificate ------------------------------------------------------
	case "/api/ca":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		ui.writeJSON(w, ui.ca.Status())
	case "/api/ca/generate":
		if !ui.requireJSONPost(w, r) {
			return
		}
		var request struct {
			CommonName string `json:"commonName"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&request)
		if ui.running() {
			ui.writeJSON(w, map[string]any{"ok": false, "message": "Stop MedoFront before replacing the certificate."})
			return
		}
		cert, err := ui.ca.Generate(request.CommonName)
		if err != nil {
			log.Printf("[ca] generate failed: %v", err)
			ui.writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		log.Printf("[ca] generated a new CA valid until %s", cert.NotAfter.Format(time.RFC3339))
		ui.writeJSON(w, map[string]any{
			"ok":      true,
			"message": "A new certificate was generated. Install it in your browser (or press Install certificate), then start MedoFront.",
			"ca":      ui.ca.Status(),
		})
	case "/api/ca/upload":
		if r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		if !ui.sameOrigin(r) {
			http.Error(w, "same-origin request required", http.StatusForbidden)
			return
		}
		if ui.running() {
			ui.writeJSON(w, map[string]any{"ok": false, "message": "Stop MedoFront before uploading a different certificate."})
			return
		}
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			ui.writeJSON(w, map[string]any{"ok": false, "message": "Could not read the uploaded files: " + err.Error()})
			return
		}
		certBytes, err := readUploadedFile(r, "caCert", 5<<20)
		if err != nil {
			ui.writeJSON(w, map[string]any{"ok": false, "message": "Certificate: " + err.Error()})
			return
		}
		keyBytes, err := readUploadedFile(r, "caKey", 5<<20)
		if err != nil {
			ui.writeJSON(w, map[string]any{"ok": false, "message": "Private key: " + err.Error()})
			return
		}
		path, err := ui.ca.Import(certBytes, keyBytes)
		if err != nil {
			log.Printf("[ca] upload failed: %v", err)
			ui.writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		ui.writeJSON(w, map[string]any{
			"ok": true, "path": path, "ca": ui.ca.Status(),
			"message": "Certificate and matching key accepted. MedoFront will use this pair.",
		})
	case "/api/ca/forget":
		if !ui.requireJSONPost(w, r) {
			return
		}
		if ui.running() {
			ui.writeJSON(w, map[string]any{"ok": false, "message": "Stop MedoFront first."})
			return
		}
		if err := ui.ca.Forget(); err != nil {
			ui.writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		ui.writeJSON(w, map[string]any{"ok": true, "message": "The uploaded pair was removed.", "ca": ui.ca.Status()})
	case "/api/ca/cert":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		status := ui.ca.Status()
		if !status.Exists || status.PEM == "" {
			http.Error(w, "there is no certificate yet; generate one first", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		w.Header().Set("Content-Disposition", `attachment; filename="medofront-ca.crt"`)
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, status.PEM)
	case "/api/ca/install":
		if !ui.requireJSONPost(w, r) {
			return
		}
		message, err := ui.ca.Install()
		if err != nil {
			log.Printf("[ca] install failed: %v", err)
			ui.writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		ui.writeJSON(w, map[string]any{"ok": true, "message": message})

	// ---- run / stop -------------------------------------------------------
	case "/api/start", "/api/fronting/start":
		if !ui.requireJSONPost(w, r) {
			return
		}
		var settings relaySettings
		if r.URL.Path == "/api/fronting/start" {
			if ui.currentSettings().NetworkMode != "auto" {
				ui.writeJSONError(w, 409, "Domain fronting cannot run in a forced blackout or single-IP mode. Detect the network condition first to return to automatic mode.")
				return
			}
			if err := json.NewDecoder(r.Body).Decode(&settings); err != nil {
				ui.writeJSONError(w, 400, "invalid fronting settings")
				return
			}
			settings = standaloneSettings(settings)
		} else {
			var ok bool
			settings, ok = ui.readSettings(w, r)
			if !ok {
				return
			}
			settings.Standalone = false
		}
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		oldMode := ui.currentSettings().NetworkMode
		proxyWasEnabled, _ := ui.proxyStatus()
		address, caPath, err := ui.switchListener(ctx, settings)
		if err != nil {
			log.Printf("[run] failed: %v", err)
			var se *startError
			if errors.As(err, &se) && se.component == "gas" {
				ui.controller.recordRelay(false, err.Error())
			}
			ui.writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		saveErr := ui.saveSettings(settings)
		if saveErr != nil {
			log.Printf("[settings] could not save settings: %v", saveErr)
			ui.mu.Lock()
			ui.defaults = settings
			ui.mu.Unlock()
		}
		message := fmt.Sprintf("MedoFront is listening at %s. Point your browser proxy there; HTTPS works once the certificate is trusted (%s).", address, caPath)
		if settings.Standalone {
			message = fmt.Sprintf("Relay VPN is stopped. Only Domain fronting is running at %s. It can open compatible websites; it will not work with every website. Trust the HTTPS certificate and connect the browser proxy.", address)
		}
		if saveErr != nil {
			message += " The running configuration could not be saved; check the logs before closing the app."
		}
		if ui.network != nil && oldMode != settings.NetworkMode {
			ui.network.invalidate()
			ui.network.check(ui.serviceContext(), false)
		}
		if (settings.AutoSystemProxy || proxyWasEnabled) && ui.systemProxy != nil {
			if proxyErr := ui.systemProxy.Enable(address); proxyErr != nil {
				message += " Windows proxy was not changed: " + proxyErr.Error()
			} else {
				message += " Windows proxy connected."
			}
		}
		ui.writeJSON(w, map[string]any{"ok": true, "message": message, "persisted": saveErr == nil, "address": address, "mode": ui.controller.snapshot().Mode, "settings": settings})
	case "/api/stop", "/api/fronting/stop":
		if !ui.requireJSONPost(w, r) {
			return
		}
		if r.URL.Path == "/api/fronting/stop" && !ui.controller.snapshot().Standalone {
			ui.writeJSONError(w, 409, "Domain fronting is not running. The relay VPN was left unchanged.")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		defer cancel()
		ui.controller.stop(ctx)
		ui.relaySuspended.Store(false)
		if err := ui.disableSystemProxy(); err != nil {
			log.Printf("[system-proxy] restore failed: %v", err)
			ui.writeJSON(w, map[string]any{"ok": false, "message": "MedoFront stopped, but Windows proxy restoration failed: " + err.Error()})
			return
		}
		ui.writeJSON(w, map[string]any{"ok": true, "message": "Browsing stopped. The previous Windows proxy settings were restored. Neither the relay VPN nor Domain fronting is running."})
	case "/api/quit":
		if !ui.requireJSONPost(w, r) {
			return
		}
		ui.beginShutdown()
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		ui.controller.stop(ctx)
		if ui.dns != nil {
			_ = ui.dns.stopRefresh(ctx)
		}
		cancel()
		ui.relaySuspended.Store(false)
		if err := ui.disableSystemProxy(); err != nil {
			log.Printf("[system-proxy] restore during quit failed: %v", err)
		}
		ui.writeJSON(w, map[string]any{"ok": true, "message": "MedoFront is closing."})
		ui.quitOnce.Do(func() {
			if ui.quit != nil {
				close(ui.quit)
			}
		})
	case "/api/system-proxy":
		if !ui.requireJSONPost(w, r) {
			return
		}
		var request struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&request); err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, "invalid system-proxy request")
			return
		}
		if request.Enabled && !ui.running() {
			ui.writeJSONError(w, http.StatusConflict, "start the MedoFront browser listener before enabling the Windows system proxy")
			return
		}
		if ui.systemProxy == nil {
			ui.writeJSONError(w, 503, "System proxy control is unavailable. Configure the browser proxy manually.")
			return
		}
		var err error
		if request.Enabled {
			err = ui.systemProxy.Enable(ui.controller.browserAddress())
		} else {
			err = ui.systemProxy.Disable()
		}
		if err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		active, message := ui.systemProxy.Status()
		ui.writeJSON(w, map[string]any{"ok": true, "enabled": active, "message": message})

	// ---- settings and profiles -------------------------------------------
	case "/api/settings/save":
		if !ui.requireJSONPost(w, r) {
			return
		}
		var settings relaySettings
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&settings); err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, "invalid settings JSON")
			return
		}
		settings = ui.constrainRequestSettings(settings)
		if err := ui.saveSettings(settings); err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		ui.writeJSON(w, map[string]any{"ok": true, "message": "Settings saved."})
	case "/api/settings/export":
		if !ui.requireJSONPost(w, r) {
			return
		}
		settings := ui.currentSettings()
		profiles, activeID := ui.currentProfiles()
		ui.mu.RLock()
		history := append([]string(nil), ui.relayHistory...)
		ui.mu.RUnlock()
		backup := savedGUIState{Version: settingsVersion, Settings: settings, Profiles: profiles, ActiveProfileID: activeID, RelayHistory: history}
		ui.writeJSON(w, map[string]any{
			"ok":      true,
			"message": "Backup created. It contains your AUTH_KEY — store it like a password.",
			"export":  backup,
		})
	case "/api/settings/import":
		if !ui.requireJSONPost(w, r) {
			return
		}
		if ui.running() {
			ui.writeJSONError(w, http.StatusConflict, "stop the listener before restoring a backup so its route matches the imported settings")
			return
		}
		var backup savedGUIState
		if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&backup); err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, "not a valid MedoFront backup file (expected JSON with settings/profiles)")
			return
		}
		profiles, activeID, err := ui.restoreSettings(backup.Settings, backup.Profiles, backup.ActiveProfileID, backup.RelayHistory...)
		if err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		log.Printf("[settings] restored %d profile(s) from a backup", len(profiles))
		if ui.network != nil {
			ui.network.check(ui.serviceContext(), false)
		}
		ui.writeJSON(w, map[string]any{
			"ok":              true,
			"message":         fmt.Sprintf("Backup restored: settings and %d saved profile(s). Start the proxy to apply it.", len(profiles)),
			"settings":        ui.currentSettings(),
			"profiles":        profiles,
			"activeProfileID": activeID,
		})
	case "/api/profiles/save":
		if !ui.requireJSONPost(w, r) {
			return
		}
		var request struct {
			ID       string        `json:"id"`
			Name     string        `json:"name"`
			Settings relaySettings `json:"settings"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&request); err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, "invalid profile data")
			return
		}
		profile, profiles, activeID, err := ui.saveProfile(request.Settings, request.Name, request.ID)
		if err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		ui.writeJSON(w, map[string]any{"ok": true, "message": "Profile saved.", "profile": profile, "profiles": profiles, "activeProfileID": activeID})
	case "/api/profiles/select":
		if !ui.requireJSONPost(w, r) {
			return
		}
		var request struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&request); err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, "invalid profile selection")
			return
		}
		profile, profiles, err := ui.selectProfile(request.ID)
		if err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		ui.writeJSON(w, map[string]any{"ok": true, "profile": profile, "profiles": profiles, "activeProfileID": profile.ID})
	case "/api/profiles/delete":
		if !ui.requireJSONPost(w, r) {
			return
		}
		var request struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&request); err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, "invalid profile selection")
			return
		}
		profile, profiles, activeID, err := ui.deleteProfile(request.ID)
		if err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		ui.writeJSON(w, map[string]any{"ok": true, "message": "Profile deleted.", "profile": profile, "profiles": profiles, "activeProfileID": activeID})

	// ---- tests and IP -----------------------------------------------------
	case "/api/dns/flush":
		if !ui.requireJSONPost(w, r) {
			return
		}
		engine := ui.controller.engineSnapshot()
		if engine == nil {
			ui.writeJSON(w, map[string]any{"ok": true, "flushed": 0, "message": "Fronting is not started yet; there is nothing to flush."})
			return
		}
		n := engine.flushDNS()
		log.Printf("[dns] cleared %d temporary anchor cache entries; persistent DNS records retained", n)
		ui.writeJSON(w, map[string]any{"ok": true, "flushed": n, "message": fmt.Sprintf("Cleared %d temporary anchor cache entries. Saved DNS records are retained. Use Refresh through relay to update saved answers.", n)})
	case "/api/radar/start":
		if !ui.requireJSONPost(w, r) {
			return
		}
		var request struct {
			CIDRs string `json:"cidrs"`
			SNI   string `json:"sni"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&request)
		if ui.currentSettings().NetworkMode == "single-ip" {
			request.CIDRs = defaultBlackoutIP + "/32"
		}
		request.SNI = "www.google.com"
		engine := ui.controller.engineSnapshot()
		if engine == nil {
			engine = newFrontEngine(frontSettings{Fronts: builtInFronts()})
		}
		mode := ui.currentSettings().NetworkMode
		var generation uint64
		if ui.network != nil {
			ui.network.invalidate()
			ui.network.mu.RLock()
			generation = ui.network.generation
			ui.network.mu.RUnlock()
		}
		if err := radar.Start(ui.serviceContext(), engine, request.CIDRs, request.SNI, func(hits []radarHit) {
			if ui.network == nil {
				return
			}
			state := ui.network.snapshot()
			state.Mode, state.Edges = mode, hits
			state.State = classifyNetwork(len(hits), state.DNSWorking, state.DoHWorking)
			state.Restricted = mode != "auto" || state.State != "normal"
			state.Message = "Radar completed. The fastest five verified Google edges are selected for new relay connections."
			ui.network.apply(generation, state)
		}); err != nil {
			ui.writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		ui.writeJSON(w, map[string]any{"ok": true, "message": "Radar scan started."})
	case "/api/radar/stop":
		if !ui.requireJSONPost(w, r) {
			return
		}
		if radar.Stop() {
			ui.writeJSON(w, map[string]any{"ok": true, "message": "Stopping the scan..."})
			return
		}
		ui.writeJSON(w, map[string]any{"ok": true, "message": "No scan is running."})
	case "/api/radar/status":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		ui.writeJSON(w, radar.Snapshot())
	case "/api/radar/pin":
		if !ui.requireJSONPost(w, r) {
			return
		}
		var request struct {
			IP  string   `json:"ip"`
			IPs []string `json:"ips"`
			SNI string   `json:"sni"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 2048)).Decode(&request); err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if len(request.IPs) == 0 && strings.TrimSpace(request.IP) != "" {
			request.IPs = []string{request.IP}
		}
		if len(request.IPs) == 0 || len(request.IPs) > 5 {
			ui.writeJSONError(w, http.StatusBadRequest, "select between one and five Radar results")
			return
		}
		ips := make([]string, 0, len(request.IPs))
		seen := make(map[string]bool, len(request.IPs))
		for _, rawIP := range request.IPs {
			parsed := net.ParseIP(strings.TrimSpace(rawIP))
			if parsed == nil || parsed.To4() == nil {
				ui.writeJSONError(w, http.StatusBadRequest, "a selected Radar result is not a valid IPv4 address")
				return
			}
			ip := parsed.To4().String()
			if !seen[ip] {
				if !radar.containsVerifiedIP(ip) {
					ui.writeJSONError(w, http.StatusBadRequest, "only IPs verified by the latest Google Search Radar scan can be selected")
					return
				}
				seen[ip] = true
				ips = append(ips, ip)
			}
		}
		settings := ui.currentSettings()
		settings.FrontID = "custom"
		settings.FrontSNI = "www.google.com"
		settings.FrontDialHost = ips[0]
		if settings.NetworkMode == "single-ip" {
			for _, ip := range ips {
				if ip != defaultBlackoutIP {
					ui.writeJSONError(w, 400, "single-IP test only permits 216.239.38.120")
					return
				}
			}
		}
		settings.GoogleEdgeIPs = ips
		if ui.network != nil {
			ui.network.invalidate()
		}
		radar.Stop()
		if err := ui.saveSettings(settings); err != nil {
			ui.writeJSON(w, map[string]any{"ok": false, "message": "Could not save the anchor: " + err.Error()})
			return
		}
		locked := settings.BlackoutMode
		if engine := ui.controller.engineSnapshot(); engine != nil {
			locked = engine.isBlackout()
		}
		ui.controller.pinRelayRoute(settings, locked)
		log.Printf("[radar] selected %d verified edge address(es): %s", len(ips), strings.Join(ips, ", "))
		ui.writeJSON(w, map[string]any{
			"ok":       true,
			"message":  fmt.Sprintf("Selected %d Radar-verified Google edge IP(s) on TCP 443. New relay connections use them immediately.", len(ips)),
			"settings": settings,
		})
	case "/api/test":
		if !ui.requireJSONPost(w, r) {
			return
		}
		var request struct {
			Mode     string         `json:"mode"` // "fronting" or "relay"
			Settings *relaySettings `json:"settings"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&request); err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, "invalid test request")
			return
		}
		settings := ui.currentSettings()
		if request.Settings != nil {
			settings = ui.constrainRequestSettings(*request.Settings)
		}
		engine := ui.controller.buildEngine(settings)
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		generation := ui.controller.probeGeneration()
		if request.Mode == "relay" && ui.standaloneActive() {
			ui.writeJSONError(w, 409, "The relay VPN is stopped while Domain fronting is active. Start the relay VPN before testing it.")
			return
		}
		var result gasTestResult
		if request.Mode == "relay" {
			relayCtx, cleanup, err := ui.relayScope(ctx)
			if err != nil {
				ui.writeJSONError(w, 409, err.Error())
				return
			}
			defer cleanup()
			result = testRelay(relayCtx, engine, settings)
		} else if request.Mode == "fronting" {
			if ui.currentSettings().NetworkMode != "auto" {
				ui.writeJSONError(w, 409, "Standalone fronting tests cannot run in a forced blackout or single-IP mode.")
				return
			}
			settings = standaloneSettings(settings)
			engine = newFrontEngine(settings.frontSettings())
			engine.dnsStore = ui.dns
			result = testFronting(ctx, engine, settings)
		} else {
			ui.writeJSONError(w, 400, "test mode must be fronting or relay")
			return
		}
		ui.controller.recordProbeResult(generation, result)
		ui.writeJSON(w, result)
	case "/api/public-ip":
		if !ui.requireJSONPost(w, r) {
			return
		}
		var request struct {
			Route    string         `json:"route"`
			Settings *relaySettings `json:"settings"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&request); err != nil {
			ui.writeJSONError(w, http.StatusBadRequest, "invalid public IP request")
			return
		}
		if request.Route != "direct" && request.Route != "vpn" {
			ui.writeJSONError(w, http.StatusBadRequest, "the route must be direct or vpn")
			return
		}
		settings := ui.currentSettings()
		if request.Settings != nil {
			settings = ui.constrainRequestSettings(*request.Settings)
		}
		engine := ui.controller.buildEngine(settings)
		if request.Route == "vpn" {
			if active, running := ui.controller.activeSettings(); running {
				settings = active
				engine = ui.controller.engineSnapshot()
			}
		}
		if request.Route == "direct" && (ui.currentSettings().NetworkMode != "auto" || (ui.network != nil && ui.network.snapshot().Restricted)) {
			ui.writeJSONError(w, http.StatusConflict, "direct IP checks are disabled in forced modes")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 14*time.Second)
		defer cancel()
		var ip, how string
		var err error
		if request.Route == "vpn" && ui.standaloneActive() {
			ip, how, err = lookupFrontingPublicIP(ctx, ui.controller.engineSnapshot())
		} else {
			if request.Route == "vpn" {
				relayCtx, cleanup, scopeErr := ui.relayScope(ctx)
				if scopeErr != nil {
					ui.writeJSONError(w, 409, scopeErr.Error())
					return
				}
				defer cleanup()
				ctx = relayCtx
			}
			ip, how, err = lookupPublicIP(ctx, request.Route, engine, settings)
		}
		if err != nil {
			log.Printf("[public-ip] %s lookup failed: %v", request.Route, err)
			ui.writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		ui.writeJSON(w, map[string]any{
			"ok": true, "route": request.Route, "ip": ip, "via": how,
			"checkedAt": time.Now().Format(time.RFC3339),
		})
	default:
		http.NotFound(w, r)
	}
}

func methodNotAllowed(w http.ResponseWriter) {
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

func (ui *clientUI) running() bool {
	return ui.controller.snapshot().Running
}

// currentProfiles returns a copy of the saved profiles and the active ID.
func (ui *clientUI) currentProfiles() ([]gasProfile, string) {
	ui.mu.RLock()
	defer ui.mu.RUnlock()
	return append([]gasProfile(nil), ui.profiles...), ui.activeProfileID
}

// restoreSettings validates a backup end to end and swaps the persisted
// settings, profiles and active selection in one atomic write. It deliberately
// does not touch a running engine: like the rest of the panel, changes apply
// on the next Start.
func (ui *clientUI) restoreSettings(settings relaySettings, profiles []gasProfile, activeProfileID string, history ...string) ([]gasProfile, string, error) {
	settings = ui.constrainRequestSettings(settings)
	if err := settings.validate(); err != nil {
		return nil, "", fmt.Errorf("the backed-up settings did not validate: %w", err)
	}
	cleaned := make([]gasProfile, 0, len(profiles))
	for i := range profiles {
		p := profiles[i]
		p.GASURL = strings.TrimSpace(p.GASURL)
		p.AuthKey = strings.TrimSpace(p.AuthKey)
		p.Name = strings.TrimSpace(p.Name)
		if err := (relaySettings{GASURL: p.GASURL}).validateGASURL(); err != nil {
			return nil, "", fmt.Errorf("profile %d: %w", i+1, err)
		}
		if p.AuthKey == "" {
			return nil, "", fmt.Errorf("profile %d is missing the AUTH_KEY", i+1)
		}
		if strings.TrimSpace(p.ID) == "" {
			p.ID = fmt.Sprintf("gas-%d", time.Now().UnixNano()+int64(i))
		}
		if p.Name == "" {
			p.Name = engineHost(relaySettings{GASURL: p.GASURL})
		}
		cleaned = append(cleaned, p)
	}
	if activeProfileID != builtInProfileID {
		found := false
		for _, p := range cleaned {
			if p.ID == activeProfileID {
				found = true
				break
			}
		}
		if !found {
			activeProfileID = builtInProfileID
		}
	}
	if activeProfileID == "" {
		activeProfileID = builtInProfileID
	}
	cleaned = normalizeProfiles(cleaned)
	activeProfileID = matchingProfileSelection(settings, cleaned, activeProfileID)
	if ui.network != nil {
		ui.network.invalidate()
	}
	ui.mu.Lock()
	defer ui.mu.Unlock()
	oldHistory := append([]string(nil), ui.relayHistory...)
	for _, raw := range history {
		ui.relayHistory = rememberURL(ui.relayHistory, raw)
	}
	ui.relayHistory = rememberURL(ui.relayHistory, settings.GASURL)
	for _, p := range cleaned {
		ui.relayHistory = rememberURL(ui.relayHistory, p.GASURL)
	}
	if err := ui.writeSavedState(settings, cleaned, activeProfileID); err != nil {
		ui.relayHistory = oldHistory
		return nil, "", err
	}
	ui.defaults = settings
	ui.profiles = cleaned
	ui.activeProfileID = activeProfileID
	return cleaned, activeProfileID, nil
}

func (ui *clientUI) currentSettings() relaySettings {
	ui.mu.RLock()
	defer ui.mu.RUnlock()
	return ui.defaults.normalized()
}

// ---------------------------------------------------------------------------
// Settings and profiles persistence
// ---------------------------------------------------------------------------

func (ui *clientUI) writeSavedState(settings relaySettings, profiles []gasProfile, activeProfileID string) error {
	if ui.settingsLocked != nil {
		return fmt.Errorf("saved settings could not be read at startup, so they are not overwritten this session: %w", ui.settingsLocked)
	}
	history := rememberURL(append([]string(nil), ui.relayHistory...), settings.GASURL)
	for _, profile := range profiles {
		history = rememberURL(history, profile.GASURL)
	}
	state := savedGUIState{
		Version: settingsVersion, Settings: settings,
		Profiles: profiles, ActiveProfileID: activeProfileID,
		RelayHistory: history,
	}
	// Browsing mode belongs to the running listener, never to a saved file.
	state.Settings.Standalone = false
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepathDir(ui.settingsFile), 0700); err != nil {
		return err
	}
	if err := atomicWriteFile(ui.settingsFile, append(data, '\n'), 0600); err != nil {
		return err
	}
	ui.relayHistory = history
	return nil
}

func filepathDir(path string) string {
	if i := strings.LastIndexAny(path, `/\`); i > 0 {
		return path[:i]
	}
	return "."
}

func (ui *clientUI) saveSettings(settings relaySettings) error {
	settings = settings.normalized()
	if err := settings.validateNetwork(); err != nil {
		return err
	}
	if err := settings.validateFronting(); err != nil {
		return err
	}
	ui.mu.Lock()
	defer ui.mu.Unlock()
	next := settings
	activeID := matchingProfileSelection(next, ui.profiles, ui.activeProfileID)
	if err := ui.writeSavedState(next, ui.profiles, activeID); err != nil {
		return err
	}
	ui.defaults = next
	ui.activeProfileID = activeID
	return nil
}

func (ui *clientUI) saveProfile(settings relaySettings, name, id string) (gasProfile, []gasProfile, string, error) {
	settings = settings.normalized()
	if strings.TrimSpace(name) == "" {
		name = engineHost(settings)
	}
	if err := settings.validateGASURL(); err != nil {
		return gasProfile{}, nil, "", err
	}
	if strings.TrimSpace(settings.AuthKey) == "" {
		return gasProfile{}, nil, "", errors.New("the AUTH_KEY is required to save a profile")
	}
	ui.mu.Lock()
	defer ui.mu.Unlock()
	name, id = strings.TrimSpace(name), strings.TrimSpace(id)
	if id == "" || id == builtInProfileID {
		id = ""
		for _, existing := range ui.profiles {
			if existing.GASURL == settings.GASURL && existing.AuthKey == settings.AuthKey && strings.EqualFold(existing.Name, name) {
				id = existing.ID
				break
			}
		}
		if id == "" {
			id = fmt.Sprintf("gas-%d", time.Now().UnixNano())
		}
	}
	profile := gasProfile{ID: id, Name: strings.TrimSpace(name), GASURL: settings.GASURL, AuthKey: settings.AuthKey}
	profiles := append([]gasProfile(nil), ui.profiles...)
	replaced := false
	for i := range profiles {
		if profiles[i].ID == id {
			profiles[i] = profile
			replaced = true
			break
		}
	}
	if !replaced {
		profiles = append(profiles, profile)
	}
	profiles = normalizeProfiles(profiles)
	next := ui.defaults
	next.GASURL, next.AuthKey = settings.GASURL, settings.AuthKey
	if err := ui.writeSavedState(next, profiles, id); err != nil {
		return gasProfile{}, nil, "", err
	}
	ui.profiles, ui.activeProfileID, ui.defaults = profiles, id, next
	log.Printf("[profiles] saved %q (%s)", profile.Name, profile.GASURL)
	return profile, profileChoices(next.GASURL, next.AuthKey, profiles), id, nil
}

func (ui *clientUI) selectProfile(id string) (gasProfile, []gasProfile, error) {
	ui.mu.Lock()
	defer ui.mu.Unlock()
	if id == builtInProfileID {
		if err := ui.writeSavedState(ui.defaults, ui.profiles, id); err != nil {
			return gasProfile{}, nil, err
		}
		ui.activeProfileID = id
		return gasProfile{ID: id, Name: "Current settings", GASURL: ui.defaults.GASURL, AuthKey: ui.defaults.AuthKey},
			profileChoices(ui.defaults.GASURL, ui.defaults.AuthKey, ui.profiles), nil
	}
	profile, ok := findProfile(ui.profiles, id)
	if !ok {
		return gasProfile{}, nil, errors.New("that profile no longer exists")
	}
	next := ui.defaults
	next.GASURL, next.AuthKey = profile.GASURL, profile.AuthKey
	if err := ui.writeSavedState(next, ui.profiles, id); err != nil {
		return gasProfile{}, nil, err
	}
	ui.defaults, ui.activeProfileID = next, id
	return profile, profileChoices(next.GASURL, next.AuthKey, ui.profiles), nil
}

func (ui *clientUI) deleteProfile(id string) (gasProfile, []gasProfile, string, error) {
	ui.mu.Lock()
	defer ui.mu.Unlock()
	profile, ok := findProfile(ui.profiles, id)
	if !ok {
		return gasProfile{}, nil, "", errors.New("that profile no longer exists")
	}
	profiles := make([]gasProfile, 0, len(ui.profiles))
	for _, p := range ui.profiles {
		if p.ID != id {
			profiles = append(profiles, p)
		}
	}
	activeID := ui.activeProfileID
	if activeID == id {
		activeID = builtInProfileID
	}
	if err := ui.writeSavedState(ui.defaults, profiles, activeID); err != nil {
		return gasProfile{}, nil, "", err
	}
	ui.profiles, ui.activeProfileID = profiles, activeID
	return profile, profileChoices(ui.defaults.GASURL, ui.defaults.AuthKey, profiles), activeID, nil
}

// ---------------------------------------------------------------------------
// Request helpers
// ---------------------------------------------------------------------------

func (ui *clientUI) requireJSONPost(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return false
	}
	if !ui.sameOrigin(r) {
		http.Error(w, "same-origin request required", http.StatusForbidden)
		return false
	}
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		http.Error(w, "application/json required", http.StatusUnsupportedMediaType)
		return false
	}
	return true
}

func (ui *clientUI) sameOrigin(r *http.Request) bool {
	origin, err := url.Parse(r.Header.Get("Origin"))
	return err == nil && origin.Scheme == "http" && strings.EqualFold(origin.Host, r.Host)
}

func (ui *clientUI) readSettings(w http.ResponseWriter, r *http.Request) (relaySettings, bool) {
	var settings relaySettings
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&settings); err != nil {
		http.Error(w, "invalid settings JSON", http.StatusBadRequest)
		return relaySettings{}, false
	}
	if settings.Standalone {
		ui.writeJSONError(w, http.StatusBadRequest, "use the Domain fronting Start control to activate its separate browsing mode")
		return relaySettings{}, false
	}
	return ui.constrainRequestSettings(settings), true
}

func (ui *clientUI) writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(value)
}

func (ui *clientUI) writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "message": message})
}

func localRequestHost(hostport string) bool {
	host := hostport
	if parsed, _, err := net.SplitHostPort(hostport); err == nil {
		host = parsed
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func openSystemBrowser(address string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", address)
	case "darwin":
		cmd = exec.Command("open", address)
	default:
		cmd = exec.Command("xdg-open", address)
	}
	if err := cmd.Start(); err != nil {
		log.Printf("could not open the GUI in a browser (%v); open %s manually", err, address)
		return
	}
	go func() { _ = cmd.Wait() }()
}

// ---------------------------------------------------------------------------
// Page render
// ---------------------------------------------------------------------------

func (ui *clientUI) servePage(w http.ResponseWriter) {
	ui.mu.RLock()
	settings := ui.defaults
	profiles := profileChoices(ui.defaults.GASURL, ui.defaults.AuthKey, ui.profiles)
	activeProfileID := ui.activeProfileID
	ui.mu.RUnlock()
	ca := ui.ca.Status()
	boot, err := json.Marshal(map[string]any{
		"version":         appVersion,
		"settings":        settings,
		"ca":              ca,
		"fronts":          builtInFronts(),
		"profiles":        profiles,
		"activeProfileID": activeProfileID,
	})
	if err != nil {
		http.Error(w, "cannot prepare the GUI", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	_, _ = io.WriteString(w, strings.Replace(dashboardHTML, "__BOOT_DATA__", string(boot), 1))
}
