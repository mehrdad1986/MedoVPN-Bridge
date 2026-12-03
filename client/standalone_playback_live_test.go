//go:build medofrontlive

package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Opt-in investigation: no saved credentials, OS resolver, settings writes,
// system proxy changes, or certificate installation.
func TestLiveStandaloneGoogleDNS(t *testing.T) {
	for _, address := range []string{defaultBlackoutIP, "8.8.8.8", "8.8.4.4", "1.1.1.1", ""} {
		t.Run(address, func(t *testing.T) {
			profile := builtInFronts()[0]
			profile.DialHost = address
			endpoint := "https://dns.google/dns-query"
			if address == "1.1.1.1" {
				profile = dnsFront
				profile.ID = "google"
				endpoint = "https://cloudflare-dns.com/dns-query"
			}
			e := newFrontEngine(frontSettings{Fronts: []FrontProfile{profile}, CacheOnlyDNS: true})
			e.dnsStore = newDNSStore(filepath.Join(t.TempDir(), "dns.json"))
			pool := newFrontTransport(e, "google")
			defer pool.CloseIdleConnections()
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			ips, err := dnsWireQuery(ctx, endpoint, "rr5---sn-p5qs7n6y.googlevideo.com", pool)
			t.Logf("Standalone fronted DNS: addresses=%d error=%v", len(ips), err)
			if address == defaultBlackoutIP || address == "" {
				r, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.youtube.com/", nil)
				response, err := (&http.Client{Transport: pool}).Do(r)
				if err != nil {
					t.Log("YouTube homepage:", err)
					return
				}
				io.Copy(io.Discard, io.LimitReader(response.Body, 1024))
				response.Body.Close()
				t.Logf("Same fronting anchor, YouTube homepage: HTTP %d", response.StatusCode)
			}
		})
	}
}

func TestLiveStandaloneYouTubePlayback(t *testing.T) {
	if os.Getenv("MEDOFRONT_PLAYBACK") != "1" {
		t.Skip("set MEDOFRONT_PLAYBACK=1 to run the live browser playback investigation")
	}
	ui, s := testModeUI(t)
	s = standaloneSettings(s)
	s.GASURL, s.AuthKey = "", ""
	s.FrontID, s.FrontSNI, s.FrontDialHost = "custom", "www.google.com", defaultBlackoutIP
	if os.Getenv("MEDOFRONT_PLAYBACK_AUTO") == "1" {
		s.FrontID, s.FrontSNI, s.FrontDialHost = "auto", "", ""
	}
	address, _, err := ui.controller.start(s, ui.guiAddress, "playback-test", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Explicit diagnostic comparison only; never enabled in a release build.
	// Resolve through fronted DoH, then compare the same CDN with its own SNI.
	if os.Getenv("MEDOFRONT_PLAYBACK_COMPARE_SNI") == "1" {
		e := ui.controller.engineSnapshot()
		e.dialOverride = func(ctx context.Context, front *FrontProfile) (net.Conn, error) {
			ips, err := e.resolveHost(ctx, front.DialHost)
			if err != nil {
				return nil, err
			}
			if strings.HasSuffix(front.DialHost, ".googlevideo.com") {
				front.SNI = front.DialHost
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(ips[0].String(), "443"))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 140*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "tools/standalone-playback.cjs", "http://"+address)
	output, err := cmd.CombinedOutput()
	t.Log(string(output))
	if err != nil {
		t.Fatal("live browser investigation failed:", err)
	}
}

func TestLiveStandaloneVideoEdge(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	profile := builtInFronts()[0]
	profile.DialHost = "8.8.8.8"
	dnsEngine := newFrontEngine(frontSettings{Fronts: []FrontProfile{profile}, CacheOnlyDNS: true})
	dnsPool := newFrontTransport(dnsEngine, "google")
	defer dnsPool.CloseIdleConnections()
	const host = "rr5---sn-p5qs7n6y.googlevideo.com"
	ips, err := dnsWireQuery(ctx, "https://dns.google/dns-query", host, dnsPool)
	if err != nil {
		t.Fatal(err)
	}
	for _, fixed := range []bool{true, false} {
		profile = builtInFronts()[0]
		if fixed {
			profile.DialHost = defaultBlackoutIP
		}
		e := newFrontEngine(frontSettings{Fronts: []FrontProfile{profile}, CacheOnlyDNS: true})
		e.dnsCache[host] = dnsCacheEntry{ips: ips, expires: time.Now().Add(time.Minute)}
		pool := newFrontTransport(e, "google")
		for _, path := range []string{"/generate_204", "/videoplayback"} {
			r, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+path, nil)
			response, err := (&http.Client{Transport: pool}).Do(r)
			if err != nil {
				t.Logf("fixedAppsScriptEdge=%t endpoint=%s: %v", fixed, path, err)
				continue
			}
			n, readErr := io.Copy(io.Discard, io.LimitReader(response.Body, 1024))
			response.Body.Close()
			t.Logf("fixedAppsScriptEdge=%t endpoint=%s: HTTP %d bytes=%d error=%v", fixed, path, response.StatusCode, n, readErr)
		}
		pool.CloseIdleConnections()
	}
}
