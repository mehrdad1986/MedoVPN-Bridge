package main

import (
	"net"
	"sort"
	"strings"
)

// Inspect active network adapters rather than merely installed VPN services.
// Detection is advisory outside Start and never kills or disconnects a VPN.
func activeVPNConflicts() []string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	found := []string{}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		name := strings.ToLower(iface.Name)
		vpn := false
		for _, marker := range []string{"wireguard", "wintun", "tailscale", "cloudflare", "warp", "openvpn", "nordlynx", "protonvpn", "mullvad", "vpn", "tun0", "tap-windows"} {
			if strings.Contains(name, marker) {
				vpn = true
				break
			}
		}
		if !vpn {
			continue
		}
		addrs, _ := iface.Addrs()
		if len(addrs) > 0 {
			found = append(found, iface.Name)
		}
	}
	sort.Strings(found)
	return found
}

type proxyRegistryValue struct {
	Kind    uint32 `json:"kind"`
	Text    string `json:"text"`
	Number  uint64 `json:"number"`
	Present bool   `json:"present"`
}

func sameRegistryValue(a, b proxyRegistryValue) bool {
	return a.Present == b.Present && (!a.Present || (a.Kind == b.Kind && a.Text == b.Text && a.Number == b.Number))
}

// Restore only values still owned by this application. Values already
// restored after a partial failure are safe; external edits are preserved.
func proxyRestorePlan(current, previous, applied map[string]proxyRegistryValue) map[string]proxyRegistryValue {
	out := map[string]proxyRegistryValue{}
	server := current["ProxyServer"]
	if !sameRegistryValue(server, applied["ProxyServer"]) && !sameRegistryValue(server, previous["ProxyServer"]) {
		return out
	}
	for name, old := range previous {
		if sameRegistryValue(current[name], applied[name]) {
			out[name] = old
		}
	}
	return out
}
