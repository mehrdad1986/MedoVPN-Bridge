// MedoFront Bridge - connectivity tests and the exit-IP lookup.
//
// Everything here runs through the embedded fronting engine, which is what
// makes the old "is V2RayNG running on 10808?" step unnecessary.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type gasTestResult struct {
	standaloneProbe bool
	OK              bool                        `json:"ok"`
	FrontChecked    bool                        `json:"frontChecked"`
	FrontWorking    bool                        `json:"frontWorking"`
	FrontProfile    string                      `json:"frontProfile"`
	RelayChecked    bool                        `json:"relayChecked"`
	RelayWorking    bool                        `json:"relayWorking"`
	LatencyMS       float64                     `json:"latencyMs"`
	LatencyReady    bool                        `json:"latencyReady"`
	Message         string                      `json:"message"`
	Destinations    []frontingDestinationResult `json:"destinations,omitempty"`
}

type frontingDestinationResult struct {
	URL     string `json:"url"`
	Profile string `json:"profile"`
	Status  int    `json:"httpStatus"`
	Bytes   int64  `json:"bytes"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

func testFronting(ctx context.Context, engine *frontEngine, settings relaySettings) gasTestResult {
	if settings.BlackoutMode || (settings.NetworkMode != "" && settings.NetworkMode != "auto") {
		return gasTestResult{FrontChecked: true, standaloneProbe: true, Message: "Standalone fronting tests cannot run in a forced blackout or single-IP mode."}
	}
	if engine == nil {
		engine = newFrontEngine(standaloneSettings(settings).frontSettings())
	}
	return testFrontingDestinations(ctx, engine, []string{
		"https://www.youtube.com/", "https://www.instagram.com/",
		"https://www.google.com/", "https://github.com/",
	})
}

// Fetch actual HTTP responses: a successful TLS handshake alone says nothing
// about whether the edge accepts a different HTTP Host. Each site is reported
// separately, since one compatible site cannot establish universal access.
func testFrontingDestinations(ctx context.Context, engine *frontEngine, targets []string) gasTestResult {
	result := gasTestResult{FrontChecked: true, standaloneProbe: true}
	if engine == nil || engine.isBlackout() {
		result.Message = "Standalone fronting tests cannot run in a forced blackout or single-IP mode."
		return result
	}
	started := time.Now()
	pool := newFrontTransport(engine, "")
	defer pool.CloseIdleConnections()
	client := &http.Client{Transport: pool, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	type indexedResult struct {
		index int
		value frontingDestinationResult
	}
	replies := make(chan indexedResult, len(targets))
	for i, target := range targets {
		go func(i int, target string) {
			r := frontingDestinationResult{URL: target}
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
			if err == nil {
				r.Profile = engine.frontFor(request.URL.Hostname()).Name
				var response *http.Response
				response, err = client.Do(request)
				if response != nil {
					r.Status = response.StatusCode
					r.Bytes, err = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
					response.Body.Close()
					r.OK = err == nil && ((r.Status >= 200 && r.Status < 300 && r.Bytes > 0) || (r.Status >= 300 && r.Status < 400 && response.Header.Get("Location") != ""))
					if err == nil && !r.OK {
						err = fmt.Errorf("HTTP %d did not return a usable page or redirect", r.Status)
					}
				}
			}
			if err != nil {
				r.Error = err.Error()
			}
			replies <- indexedResult{i, r}
		}(i, target)
	}
	result.Destinations = make([]frontingDestinationResult, len(targets))
	passed := 0
	for range targets {
		r := <-replies
		result.Destinations[r.index] = r.value
		if r.value.OK {
			passed++
		}
	}
	result.OK, result.FrontWorking = passed > 0, passed > 0
	result.LatencyMS, result.LatencyReady = ms(time.Since(started)), true
	profiles, details := []string{}, []string{}
	for _, r := range result.Destinations {
		profiles = append(profiles, r.Profile)
		detail := fmt.Sprintf("%s: HTTP %d (%d bytes)", r.URL, r.Status, r.Bytes)
		if r.Error != "" {
			detail += " — " + r.Error
		}
		details = append(details, detail)
	}
	result.FrontProfile = strings.Join(uniqueStrings(profiles), ", ")
	result.Message = fmt.Sprintf("Domain fronting: %d/%d test websites responded through their anchors. This does not verify video playback or login.\n%s", passed, len(targets), strings.Join(details, "\n"))
	return result
}

func relayRedirectPolicy(_ bool) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many Apps Script redirects")
		}
		if req.URL.Scheme != "https" || (req.URL.Port() != "" && req.URL.Port() != "443") {
			return errors.New("Apps Script relay refuses non-HTTPS or non-443 redirects")
		}
		host := strings.ToLower(req.URL.Hostname())
		if host == "script.google.com" {
			return nil
		}
		if host == "script.googleusercontent.com" && strings.HasPrefix(req.URL.Path, "/macros/echo") {
			return nil
		}
		return fmt.Errorf("Apps Script relay refused redirect host %q", host)
	}
}

// testRelayAnchor checks the fronting path only: a fronted TLS handshake to the
// anchor that will carry the Apps Script relay.
func testRelayAnchor(ctx context.Context, engine *frontEngine, settings relaySettings) gasTestResult {
	if engine == nil {
		engine = newFrontEngine(settings.frontSettings())
	}
	anchor := "script.google.com"
	frontID := settings.relayFrontID()
	front, latency, err := engine.probeFront(ctx, anchor, frontID)
	if err != nil {
		message := fmt.Sprintf("Fronting failed for %s: %v", anchor, err)
		log.Printf("[test] %s", message)
		return gasTestResult{FrontChecked: true, FrontProfile: front.Name, LatencyMS: ms(latency), LatencyReady: true, Message: message}
	}
	message := fmt.Sprintf("Fronting works: %s reached through the %s anchor in %.0f ms.", anchor, front.Name, ms(latency))
	log.Printf("[test] %s", message)
	return gasTestResult{
		OK: true, FrontChecked: true, FrontWorking: true, FrontProfile: front.Name,
		LatencyMS: ms(latency), LatencyReady: true, Message: message,
	}
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// testRelay checks the whole path: fronted TLS -> Apps Script -> Worker ->
// internet -> back. It asks for a 204 from gstatic, which exercises both hops.
func testRelay(ctx context.Context, engine *frontEngine, settings relaySettings) gasTestResult {
	result := gasTestResult{FrontChecked: true}
	if engine == nil {
		engine = newFrontEngine(settings.frontSettings())
	}
	if err := settings.validateFronting(); err != nil {
		result.Message = "Fronting settings are invalid: " + err.Error()
		return result
	}
	if err := settings.validateGASURL(); err != nil {
		result.Message = "Fronting is configured, but the Apps Script URL is invalid: " + err.Error()
		return result
	}
	front := newFrontTransport(engine, settings.relayFrontID()).frontFor(engineHost(settings))
	result.FrontProfile = front.Name

	if strings.TrimSpace(settings.AuthKey) == "" {
		front2, latency, err := engine.probeFront(ctx, engineHost(settings), settings.relayFrontID())
		result.FrontProfile = front2.Name
		result.LatencyMS, result.LatencyReady = ms(latency), true
		if err != nil {
			result.Message = fmt.Sprintf("Fronting failed: %v. Enter AUTH_KEY to test the full relay.", err)
			return result
		}
		result.FrontWorking = true
		result.Message = "Fronting works. Enter the Apps Script AUTH_KEY to test the full relay."
		return result
	}

	pool := newFrontTransport(engine, settings.relayFrontID())
	client := &http.Client{Transport: pool, Timeout: 25 * time.Second, CheckRedirect: relayRedirectPolicy(settings.BlackoutMode)}
	defer pool.CloseIdleConnections()

	const probeURL = "https://www.gstatic.com/generate_204"
	payload, err := json.Marshal(relayRequest{
		Key: settings.AuthKey, URL: probeURL, Method: http.MethodGet,
		Headers: map[string]string{"Accept-Encoding": "identity"}, Redirect: false,
	})
	if err != nil {
		result.Message = "Could not encode the test request: " + err.Error()
		return result
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(settings.GASURL), strings.NewReader(string(payload)))
	if err != nil {
		result.Message = "Invalid Apps Script URL: " + err.Error()
		return result
	}
	request.Header.Set("Content-Type", "application/json")
	log.Printf("[test] relaying GET %s through the %s anchor -> Apps Script -> Worker", probeURL, settings.relayFrontID())
	started := time.Now()
	response, err := client.Do(request)
	latency := time.Since(started)
	result.LatencyMS, result.LatencyReady = ms(latency), true
	result.RelayChecked = true
	if err != nil {
		result.Message = "Fronted request to Apps Script failed: " + err.Error()
		return result
	}
	defer response.Body.Close()
	result.FrontWorking = true
	data, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if readErr != nil {
		result.Message = "Apps Script answered, but reading the reply failed: " + readErr.Error()
		return result
	}
	var body relayResponse
	if err := json.Unmarshal(data, &body); err != nil {
		result.Message = fmt.Sprintf("Apps Script is reachable (HTTP %d) but returned non-relay data: %.200s", response.StatusCode, strings.TrimSpace(string(data)))
		return result
	}
	if strings.EqualFold(body.Error, "unauthorized") {
		result.Message = "Apps Script is reachable through fronting but rejected AUTH_KEY. Check that it matches Code.gs."
		return result
	}
	if body.Error != "" {
		result.Message = fmt.Sprintf("AUTH_KEY was accepted, but the relayed request failed: %.200s", body.Error)
		return result
	}
	result.RelayWorking = true
	if body.Status == http.StatusNoContent {
		result.OK = true
		result.Message = fmt.Sprintf("Test passed: a fronted relayed GET returned 204 in %.0f ms, so fronting, Apps Script and the Worker all work.", ms(latency))
		return result
	}
	result.OK = false
	result.Message = fmt.Sprintf("Fronting and AUTH_KEY work, but the relayed GET to gstatic returned HTTP %d instead of 204. Check the Worker URL/secret in Code.gs.", body.Status)
	return result
}

// engineHost is the host the relay has to reach, used for front selection.
func engineHost(settings relaySettings) string {
	if u, err := url.Parse(strings.TrimSpace(settings.GASURL)); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "script.google.com"
}

// lookupPublicIP reports the public IP seen by the internet, before or after
// the proxy.
//
//   - "direct" is a plain request from this machine.
//   - "vpn" uses the relay itself (browser -> fronting -> Apps Script ->
//     Worker -> ipify). A failed relay never falls back to another route.
func lookupPublicIP(ctx context.Context, route string, engine *frontEngine, settings relaySettings) (string, string, error) {
	if route == "direct" && (settings.BlackoutMode || (engine != nil && engine.isBlackout())) {
		return "", "blackout", errors.New("direct public-IP lookup is disabled while the Google route is locked")
	}
	providers := []struct {
		name string
		url  string
	}{
		{"ipify", "https://api.ipify.org?format=json"},
		{"AWS checkip", "https://checkip.amazonaws.com/"},
		{"icanhazip", "https://ipv4.icanhazip.com/"},
	}

	switch route {
	case "direct":
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp4", address)
		}
		client := &http.Client{Timeout: 8 * time.Second, Transport: transport}
		defer client.CloseIdleConnections()
		for _, provider := range providers {
			ip, err := fetchPublicIP(ctx, client, provider.url)
			if err == nil {
				return ip, "direct", nil
			}
		}
		return "", "direct", errors.New("the direct IP lookup failed at every provider")

	case "vpn":
		if engine == nil {
			return "", "relay", errors.New("the fronting engine is not ready yet")
		}
		if strings.TrimSpace(settings.AuthKey) == "" {
			return "", "relay", errors.New("configure the Apps Script AUTH_KEY to check the relay exit IP")
		}
		if err := settings.validateGASURL(); err != nil {
			return "", "relay", err
		}
		pool := newFrontTransport(engine, settings.relayFrontID())
		client := &http.Client{Timeout: 20 * time.Second, Transport: pool, CheckRedirect: relayRedirectPolicy(true)}
		defer pool.CloseIdleConnections()
		var lastErr error
		for _, provider := range providers {
			ip, err := relayedPublicIP(ctx, client, settings, provider.url)
			if err == nil {
				return ip, "relay", nil
			}
			lastErr = err
		}
		return "", "relay", fmt.Errorf("exit-IP check through Apps Script failed: %w", lastErr)
	default:
		return "", "", errors.New("the route must be direct or vpn")
	}
}

func lookupFrontingPublicIP(ctx context.Context, engine *frontEngine) (string, string, error) {
	if engine == nil || engine.isBlackout() {
		return "", "fronting", errors.New("Domain fronting is not active")
	}
	pool := newFrontTransport(engine, "")
	defer pool.CloseIdleConnections()
	client := &http.Client{Transport: pool, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var last error
	for _, target := range []string{"https://api.ipify.org?format=json", "https://checkip.amazonaws.com/", "https://ipv4.icanhazip.com/"} {
		ip, err := fetchPublicIP(ctx, client, target)
		if err == nil {
			return ip, "fronting", nil
		}
		last = err
	}
	return "", "fronting", fmt.Errorf("Domain fronting exit-IP providers were unavailable: %w", last)
}

// relayedPublicIP asks the origin "what is my IP?" through the Apps Script relay.
func relayedPublicIP(ctx context.Context, client *http.Client, settings relaySettings, target string) (string, error) {
	payload, err := json.Marshal(relayRequest{
		Key: settings.AuthKey, URL: target, Method: http.MethodGet,
		Headers:  map[string]string{"Accept": "application/json, text/plain", "Accept-Encoding": "identity"},
		Redirect: false,
	})
	if err != nil {
		return "", err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(settings.GASURL), strings.NewReader(string(payload)))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	var reply relayResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&reply); err != nil {
		return "", err
	}
	if reply.Error != "" {
		return "", errors.New(reply.Error)
	}
	decoded, err := base64.StdEncoding.DecodeString(reply.Body)
	if err != nil {
		return "", err
	}
	return parseIPBody(decoded)
}

// fetchPublicIP performs one plain request to an IP echo provider.
func fetchPublicIP(ctx context.Context, client *http.Client, target string) (string, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Accept", "application/json, text/plain")
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	if err != nil {
		return "", err
	}
	return parseIPBody(data)
}

// parseIPBody accepts either {"ip":"..."} or a bare address.
func parseIPBody(data []byte) (string, error) {
	var parsed struct {
		IP string `json:"ip"`
	}
	text := strings.TrimSpace(string(data))
	if err := json.Unmarshal(data, &parsed); err == nil && strings.TrimSpace(parsed.IP) != "" {
		text = strings.TrimSpace(parsed.IP)
	}
	ip := net.ParseIP(text)
	if ip == nil {
		return "", fmt.Errorf("%.60s is not an IP address", text)
	}
	return ip.String(), nil
}
