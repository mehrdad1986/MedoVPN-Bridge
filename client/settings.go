// MedoFront Bridge - persisted settings and saved relay profiles.
//
// Unlike the older MedoVPN client there is no V2RayNG block here at all: the
// upstream is the embedded domain fronting engine, so what remains is the
// browser listener, the Apps Script relay credentials and the fronting
// preferences.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	defaultBrowserProxy = "127.0.0.1:5555"
	defaultGUIAddress   = "127.0.0.1:5560"
	defaultBlackoutIP   = "216.239.38.120"
	builtInProfileID    = "builtin-default"
	settingsVersion     = 5
)

// relaySettings is both the JSON payload of the GUI forms and the saved file.
type relaySettings struct {
	BrowserIP   string `json:"browserIP"`
	BrowserPort int    `json:"browserPort"`
	GASURL      string `json:"gasURL"`
	AuthKey     string `json:"authKey"`
	// FrontID is "auto" (pick per destination host) or a built-in profile id.
	FrontID string `json:"frontID"`
	// Optional overrides for a custom anchor domain.
	FrontSNI      string `json:"frontSNI"`
	FrontDialHost string `json:"frontDialHost"`
	// Comma separated suffixes that must bypass fronting (.ir, LAN names).
	LocalDNSSuffixes     string   `json:"localDNSSuffixes"`
	BlockAds             bool     `json:"blockAds"`
	BlackoutMode         bool     `json:"blackoutMode"`
	GoogleEdgeIPs        []string `json:"googleEdgeIPs"`
	NetworkMode          string   `json:"networkMode"` // auto (default), blackout, single-ip
	Standalone           bool     `json:"standalone"`
	AutoSystemProxy      bool     `json:"autoSystemProxy"`
	WorkerURL            string   `json:"workerURL"`
	WorkerKey            string   `json:"workerKey"`
	PreferredDoH         string   `json:"preferredDoH"`
	DNSListen            string   `json:"dnsListen"`
	GASDailyLimit        uint64   `json:"gasDailyLimit"`
	WorkerDailyLimit     uint64   `json:"workerDailyLimit"`
	CloudflareAccountID  string   `json:"cloudflareAccountID"`
	CloudflareWorkerName string   `json:"cloudflareWorkerName"`
	CloudflareAPIToken   string   `json:"cloudflareAPIToken"`
	GoogleScriptID       string   `json:"googleScriptID"`
	GoogleAccessToken    string   `json:"googleAccessToken"`
}

type gasProfile struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	GASURL  string `json:"gasURL"`
	AuthKey string `json:"authKey"`
}

type savedGUIState struct {
	Version         int           `json:"version"`
	Settings        relaySettings `json:"settings"`
	Profiles        []gasProfile  `json:"profiles"`
	ActiveProfileID string        `json:"activeProfileID"`
	RelayHistory    []string      `json:"relayHistory"`
}

func isZeroRelaySettings(s relaySettings) bool {
	return s.BrowserIP == "" && s.BrowserPort == 0 && s.GASURL == "" && s.AuthKey == "" &&
		s.FrontID == "" && s.FrontSNI == "" && s.FrontDialHost == "" &&
		s.LocalDNSSuffixes == "" && !s.BlockAds && !s.BlackoutMode && len(s.GoogleEdgeIPs) == 0
}

func (s relaySettings) browserAddress() string {
	return net.JoinHostPort(strings.TrimSpace(s.BrowserIP), strconv.Itoa(s.BrowserPort))
}

func (s relaySettings) normalized() relaySettings {
	s.BrowserIP = strings.TrimSpace(s.BrowserIP)
	s.GASURL = strings.TrimSpace(s.GASURL)
	s.AuthKey = strings.TrimSpace(s.AuthKey)
	s.FrontID = strings.TrimSpace(s.FrontID)
	s.FrontSNI = strings.TrimSpace(s.FrontSNI)
	s.FrontDialHost = strings.TrimSpace(s.FrontDialHost)
	s.LocalDNSSuffixes = strings.TrimSpace(s.LocalDNSSuffixes)
	s.WorkerURL = strings.TrimSpace(s.WorkerURL)
	s.PreferredDoH = strings.TrimSpace(s.PreferredDoH)
	if s.NetworkMode == "" {
		if s.BlackoutMode {
			s.NetworkMode = "blackout"
		} else {
			s.NetworkMode = "auto"
		}
	}
	s.BlackoutMode = s.NetworkMode == "blackout" || s.NetworkMode == "single-ip"
	if s.NetworkMode == "single-ip" {
		s.GoogleEdgeIPs = []string{defaultBlackoutIP}
		s.FrontDialHost = defaultBlackoutIP
		s.FrontSNI = "www.google.com"
	}
	edgePrimary := ""
	if s.BlackoutMode || s.customGoogleAnchor() {
		edgePrimary = s.FrontDialHost
	} else if s.FrontSNI != "" && s.FrontDialHost != "" {
		// Older saves mixed the standalone dial address into relay candidates.
		// A non-Google anchor address must never replace the Apps Script edge.
		primary := net.ParseIP(s.FrontDialHost)
		edges := make([]string, 0, len(s.GoogleEdgeIPs))
		for _, raw := range s.GoogleEdgeIPs {
			if primary == nil || !primary.Equal(net.ParseIP(raw)) {
				edges = append(edges, raw)
			}
		}
		s.GoogleEdgeIPs = edges
	}
	s.GoogleEdgeIPs = normalizeEdgeIPs(s.GoogleEdgeIPs, edgePrimary)
	if s.DNSListen == "" {
		s.DNSListen = "127.0.0.1:5353"
	}
	if s.PreferredDoH == "" {
		s.PreferredDoH = "https://cloudflare-dns.com/dns-query"
	}
	if s.BrowserIP == "" {
		s.BrowserIP = "127.0.0.1"
	}
	if s.BrowserPort == 0 {
		s.BrowserPort = 5555
	}
	if s.FrontID == "" {
		s.FrontID = "auto"
	}
	if s.LocalDNSSuffixes == "" {
		s.LocalDNSSuffixes = "ir,localhost,local,lan,internal"
	}
	if s.BlackoutMode {
		s.FrontID = "custom"
		if s.FrontSNI == "" {
			s.FrontSNI = "www.google.com"
		}
		if s.FrontDialHost == "" {
			s.FrontDialHost = defaultBlackoutIP
		}
		s.GoogleEdgeIPs = normalizeEdgeIPs(s.GoogleEdgeIPs, s.FrontDialHost)
		s.FrontDialHost = s.GoogleEdgeIPs[0]
	}
	return s
}

func normalizeEdgeIPs(values []string, primary string) []string {
	out := make([]string, 0, 5)
	seen := make(map[string]bool, 5)
	add := func(value string) {
		ip := net.ParseIP(strings.TrimSpace(value))
		if ip == nil || ip.To4() == nil {
			return
		}
		value = ip.To4().String()
		if !seen[value] && len(out) < 5 {
			seen[value] = true
			out = append(out, value)
		}
	}
	add(primary)
	for _, value := range values {
		add(value)
	}
	if len(out) == 0 {
		out = append(out, defaultBlackoutIP)
	}
	return out
}

// Detection supplies verified fallbacks, but an explicitly configured Google
// entry address must remain first for this particular relay configuration.
func (s relaySettings) relayEdgeCandidates(detected []string) []string {
	if s.NetworkMode == "auto" && s.customGoogleAnchor() {
		if ip := net.ParseIP(s.FrontDialHost); ip != nil && ip.To4() != nil {
			return normalizeEdgeIPs(detected, ip.To4().String())
		}
	}
	return append([]string(nil), detected...)
}

func (s relaySettings) localDNSSuffixList() []string {
	var out []string
	for _, part := range strings.Split(s.LocalDNSSuffixes, ",") {
		if part = strings.ToLower(strings.TrimSpace(part)); part != "" {
			out = append(out, strings.TrimPrefix(part, "."))
		}
	}
	return out
}

func settingsFromDefaults(listenAddress, scriptURL, key string) relaySettings {
	browserIP, browserPort := splitAddressDefaults(listenAddress, "127.0.0.1", 5555)
	return relaySettings{
		BrowserIP: browserIP, BrowserPort: browserPort,
		GASURL: scriptURL, AuthKey: key,
		FrontID:          "auto",
		LocalDNSSuffixes: "ir,localhost,local,lan,internal",
		BlockAds:         false,
		AutoSystemProxy:  true,
	}.normalized()
}

func splitAddressDefaults(address, defaultHost string, defaultPort int) (string, int) {
	address = strings.TrimSpace(address)
	if address == "" {
		return defaultHost, defaultPort
	}
	if host, portText, err := net.SplitHostPort(address); err == nil {
		if port, err := strconv.Atoi(portText); err == nil && port > 0 && port <= 65535 {
			return host, port
		}
		return host, defaultPort
	}
	if ip := net.ParseIP(strings.Trim(address, "[]")); ip != nil {
		return ip.String(), defaultPort
	}
	return defaultHost, defaultPort
}

func (s relaySettings) validateNetwork() error {
	if s.NetworkMode != "" && s.NetworkMode != "auto" && s.NetworkMode != "blackout" && s.NetworkMode != "single-ip" {
		return errors.New("network mode must be auto, blackout, or single-ip")
	}
	if s.Standalone && (s.BlackoutMode || s.NetworkMode == "single-ip") {
		return errors.New("standalone fronting cannot run in a forced blackout or single-IP mode; use the Apps Script relay")
	}
	if s.DNSListen != "" {
		host, port, err := net.SplitHostPort(s.DNSListen)
		p, portErr := strconv.Atoi(port)
		if err != nil || !isLoopback(host) || portErr != nil || p < 1 || p > 65535 {
			return errors.New("mini DNS must use a loopback IP and a nonzero port")
		}
	}
	if net.ParseIP(strings.TrimSpace(s.BrowserIP)) == nil || !isLoopback(strings.TrimSpace(s.BrowserIP)) {
		return errors.New("the browser proxy bind IP must be a loopback address such as 127.0.0.1 or ::1")
	}
	if s.BrowserPort < 1 || s.BrowserPort > 65535 {
		return errors.New("the browser proxy port must be between 1 and 65535")
	}
	return nil
}

func (s relaySettings) validateGASURL() error {
	u, err := url.Parse(strings.TrimSpace(s.GASURL))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("the Apps Script URL must be an https:// URL")
	}
	if u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return errors.New("the Apps Script URL must not contain credentials or a non-443 port")
	}
	if !strings.HasSuffix(u.Path, "/exec") {
		return errors.New("the Apps Script URL must end in /exec (use the web app deployment URL)")
	}
	if !strings.EqualFold(u.Hostname(), "script.google.com") {
		return errors.New("the Apps Script deployment URL must be hosted on script.google.com")
	}
	return nil
}

func (s relaySettings) validateFronting() error {
	if s.BlackoutMode {
		if !strings.EqualFold(s.FrontSNI, "www.google.com") {
			return errors.New("blackout mode requires the Google Search anchor SNI www.google.com")
		}
		if ip := net.ParseIP(s.FrontDialHost); ip == nil || ip.To4() == nil {
			return errors.New("blackout mode must dial a selected Google edge IPv4 address directly")
		}
		if len(s.GoogleEdgeIPs) == 0 || len(s.GoogleEdgeIPs) > 5 {
			return errors.New("blackout mode requires between one and five Google edge IPv4 addresses")
		}
		for _, value := range s.GoogleEdgeIPs {
			ip := net.ParseIP(strings.TrimSpace(value))
			if ip == nil || ip.To4() == nil {
				return errors.New("every blackout-mode edge candidate must be an IPv4 address")
			}
		}
	}
	if s.FrontID != "" && s.FrontID != "auto" {
		found := false
		for _, f := range builtInFronts() {
			if f.ID == s.FrontID {
				found = true
				break
			}
		}
		if !found && s.FrontSNI == "" {
			return errors.New("choose a front domain profile, or type a custom anchor SNI")
		}
	}
	if s.FrontSNI != "" && strings.ContainsAny(s.FrontSNI, "/\\ \t\r\n") {
		return errors.New("the anchor SNI must be a bare host name, without a scheme or path")
	}
	if s.FrontDialHost != "" && strings.ContainsAny(s.FrontDialHost, "/\\ \t\r\n") {
		return errors.New("the anchor address must be a bare host name or IP, without a scheme or path")
	}
	return nil
}

func (s relaySettings) validate() error {
	if err := s.validateNetwork(); err != nil {
		return err
	}
	if err := s.validateFronting(); err != nil {
		return err
	}
	if s.Standalone {
		return nil
	}
	if err := s.validateGASURL(); err != nil {
		return err
	}
	if strings.TrimSpace(s.AuthKey) == "" {
		return errors.New("the Apps Script AUTH_KEY is required")
	}
	return nil
}

// frontSettings builds the engine configuration from the saved settings.
func (s relaySettings) frontSettings() frontSettings {
	s = s.normalized()
	settings := frontSettings{
		ForceFront:    s.FrontID,
		LocalDNS:      s.localDNSSuffixList(),
		BlockAds:      s.BlockAds,
		Verbose:       verboseFronting,
		BlackoutMode:  s.BlackoutMode,
		GoogleEdgeIPs: append([]string(nil), s.GoogleEdgeIPs...),
		CacheOnlyDNS:  s.Standalone,
		StandaloneDNS: s.Standalone,
	}
	if s.Standalone {
		settings.GoogleEdgeIPs = nil
	}
	if s.FrontID == "auto" {
		settings.ForceFront = ""
	}
	fronts := builtInFronts()
	if s.FrontSNI != "" {
		custom := FrontProfile{
			ID: "custom", Name: "Custom anchor (" + s.FrontSNI + ")",
			SNI: s.FrontSNI, DialHost: s.FrontDialHost,
			VerifyAs: []string{s.FrontSNI},
		}
		if s.FrontDialHost == "" {
			custom.DialHost = s.FrontSNI
		}
		fronts = append(fronts, custom)
		settings.ForceFront = "custom"
	}
	settings.Fronts = fronts
	return settings
}

// ---------------------------------------------------------------------------
// Persistence
// ---------------------------------------------------------------------------

func backupCorruptSettings(path string, data []byte, cause error) error {
	// Exclusive creation preserves every recovery copy, even when restarts or
	// repeated loads happen within the same second.
	backup, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".corrupt-"+time.Now().Format("20060102-150405")+"-*")
	if err != nil {
		return fmt.Errorf("saved settings are invalid (%v) and cannot be backed up: %w", cause, err)
	}
	name := backup.Name()
	if _, err = backup.Write(data); err == nil {
		err = backup.Sync()
	}
	if closeErr := backup.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("saved settings are invalid (%v) and cannot be backed up: %w", cause, err)
	}
	log.Printf("saved settings ignored (%v); the unreadable file was kept at %s", cause, name)
	return nil
}

// loadSavedState returns loadErr != nil when the file exists but could not be
// read; the caller must then refuse to overwrite it.
func loadSavedState(path string, defaults relaySettings) (relaySettings, []gasProfile, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return defaults, nil, builtInProfileID, nil
		}
		log.Printf("saved settings could not be read (%v); they will not be overwritten this session", err)
		return defaults, nil, builtInProfileID, err
	}
	var state savedGUIState
	if err := json.Unmarshal(data, &state); err != nil {
		backupErr := backupCorruptSettings(path, data, err)
		return defaults, nil, builtInProfileID, backupErr
	}
	saved := state.Settings
	if isZeroRelaySettings(saved) && len(state.Profiles) == 0 {
		// A file written by MedoVPN-Bridge: it has v2rayIP/v2rayPort fields.
		// Those are meaningless now, but the Apps Script URL, AUTH_KEY and the
		// saved profiles are worth keeping.
		var legacy struct {
			BrowserIP       string       `json:"browserIP"`
			BrowserPort     int          `json:"browserPort"`
			GASURL          string       `json:"gasURL"`
			AuthKey         string       `json:"authKey"`
			Profiles        []gasProfile `json:"profiles"`
			ActiveProfileID string       `json:"activeProfileID"`
		}
		if err := json.Unmarshal(data, &legacy); err != nil {
			backupErr := backupCorruptSettings(path, data, err)
			return defaults, nil, builtInProfileID, backupErr
		}
		saved = relaySettings{
			BrowserIP: legacy.BrowserIP, BrowserPort: legacy.BrowserPort,
			GASURL: legacy.GASURL, AuthKey: legacy.AuthKey,
		}
		state.Profiles = legacy.Profiles
		state.ActiveProfileID = legacy.ActiveProfileID
		log.Printf("migrated a MedoVPN settings file: kept the Apps Script URL, key and profiles; V2RayNG fields were dropped because fronting is built in now")
	}
	if saved.BrowserIP != "" {
		defaults.BrowserIP = saved.BrowserIP
	}
	if saved.BrowserPort > 0 {
		defaults.BrowserPort = saved.BrowserPort
	}
	if saved.GASURL != "" {
		defaults.GASURL = saved.GASURL
	}
	if saved.AuthKey != "" {
		defaults.AuthKey = saved.AuthKey
	}
	if saved.FrontID != "" {
		defaults.FrontID = saved.FrontID
	}
	if saved.FrontSNI != "" {
		defaults.FrontSNI = saved.FrontSNI
	}
	if saved.FrontDialHost != "" {
		defaults.FrontDialHost = saved.FrontDialHost
	}
	if saved.LocalDNSSuffixes != "" {
		defaults.LocalDNSSuffixes = saved.LocalDNSSuffixes
	}
	defaults.BlockAds = saved.BlockAds
	defaults.NetworkMode, defaults.BlackoutMode = saved.NetworkMode, saved.BlackoutMode
	defaults.GoogleEdgeIPs = saved.GoogleEdgeIPs
	defaults.Standalone, defaults.AutoSystemProxy = false, saved.AutoSystemProxy
	defaults.WorkerURL, defaults.WorkerKey = saved.WorkerURL, saved.WorkerKey
	defaults.PreferredDoH, defaults.DNSListen = saved.PreferredDoH, saved.DNSListen
	defaults.GASDailyLimit, defaults.WorkerDailyLimit = saved.GASDailyLimit, saved.WorkerDailyLimit
	defaults.CloudflareAccountID, defaults.CloudflareWorkerName, defaults.CloudflareAPIToken = saved.CloudflareAccountID, saved.CloudflareWorkerName, saved.CloudflareAPIToken
	defaults.GoogleScriptID, defaults.GoogleAccessToken = saved.GoogleScriptID, saved.GoogleAccessToken
	if state.Version < 5 {
		defaults.NetworkMode = "auto"
		defaults.BlackoutMode = false
		defaults.AutoSystemProxy = true
		defaults.BlockAds = false
	}
	if state.Version == 0 {
		defaults.BlockAds = true
	}
	profiles := normalizeProfiles(state.Profiles)
	activeProfileID := state.ActiveProfileID
	if activeProfileID == "" {
		for _, profile := range profiles {
			if profile.GASURL == defaults.GASURL {
				activeProfileID = profile.ID
				break
			}
		}
	}
	if activeProfileID == "" {
		activeProfileID = builtInProfileID
	}
	if activeProfileID != builtInProfileID {
		if profile, ok := findProfile(profiles, activeProfileID); ok {
			if state.Version < settingsVersion {
				defaults.GASURL, defaults.AuthKey = profile.GASURL, profile.AuthKey
			} else if defaults.GASURL != profile.GASURL || defaults.AuthKey != profile.AuthKey {
				// A manual settings save is newer than an old profile selection.
				activeProfileID = builtInProfileID
			}
		} else {
			activeProfileID = builtInProfileID
		}
	}
	return defaults.normalized(), profiles, activeProfileID, nil
}

func normalizeProfiles(profiles []gasProfile) []gasProfile {
	clean := make([]gasProfile, 0, len(profiles))
	seen := make(map[string]struct{}, len(profiles))
	for _, profile := range profiles {
		profile.ID = strings.TrimSpace(profile.ID)
		profile.Name = strings.TrimSpace(profile.Name)
		profile.GASURL = strings.TrimSpace(profile.GASURL)
		profile.AuthKey = strings.TrimSpace(profile.AuthKey)
		if profile.ID == "" || profile.ID == builtInProfileID || profile.GASURL == "" || profile.Name == "" {
			continue
		}
		if _, dup := seen[profile.ID]; dup {
			continue
		}
		seen[profile.ID] = struct{}{}
		clean = append(clean, profile)
	}
	return clean
}

func findProfile(profiles []gasProfile, id string) (gasProfile, bool) {
	for _, profile := range profiles {
		if profile.ID == id {
			return profile, true
		}
	}
	return gasProfile{}, false
}

func matchingProfileSelection(settings relaySettings, profiles []gasProfile, activeID string) string {
	if p, ok := findProfile(profiles, activeID); ok && p.GASURL == settings.GASURL && p.AuthKey == settings.AuthKey {
		return activeID
	}
	return builtInProfileID
}

// profileChoices is the list the GUI's profile dropdown shows.
func profileChoices(defaultGASURL, defaultAuthKey string, profiles []gasProfile) []gasProfile {
	out := []gasProfile{{
		ID: builtInProfileID, Name: "Current settings", GASURL: defaultGASURL, AuthKey: defaultAuthKey,
	}}
	out = append(out, profiles...)
	return out
}

// settingsHash fingerprints what a running proxy was started with, so the GUI
// can warn when the form no longer matches the running configuration.
func settingsHash(s relaySettings, frontKey string) string {
	s = s.normalized()
	h := hashString(strings.Join([]string{
		s.GASURL, s.AuthKey, s.browserAddress(), s.FrontID, s.FrontSNI,
		s.FrontDialHost, s.LocalDNSSuffixes, strconv.FormatBool(s.BlockAds), frontKey,
		s.NetworkMode, strconv.FormatBool(s.Standalone), s.WorkerURL,
		strconv.FormatBool(s.BlackoutMode), strings.Join(s.GoogleEdgeIPs, ","),
	}, "\x00"))
	return h[:16]
}

// hashString returns the hex SHA-256 of s.
func hashString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// verboseFronting is set by -v; it logs every fronted host.
var verboseFronting bool
