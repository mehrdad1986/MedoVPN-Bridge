# 🛡️ MedoFront Bridge v2.2.10

> **Major Release:** Complete architectural refactoring with V2RayNG dependency removed

---

## 🎉 What's New

### ⚠️ BREAKING CHANGES

**Renamed: MedoVPN Bridge → MedoFront Bridge**
- **V2RayNG is no longer required!** Domain fronting is now built directly into the client
- The external V2RayNG dependency has been completely removed
- Settings are automatically migrated from old MedoVPN Bridge installations

---

## 🌟 Major Features

### 1. 🚀 **Embedded Domain Fronting**
No more external dependencies! The domain fronting engine from [Domain-Fronting-app-vpn](https://github.com/mehrdad1986/Domain-Fronting-app-vpn) is now built directly into the client.

**Benefits:**
- ✅ Single executable - no external apps needed
- ✅ Faster performance - no extra network hops
- ✅ More reliable - no external process management
- ✅ Easier setup - one app instead of two

**Built-in Fronting Profiles:**
- Google (`www.google.com`)
- GitHub/Fastly (`github.githubassets.com`)
- Meta (`www.microsoft.com`)
- Cloudflare (`cloudflare.com`)
- **Auto mode** - Automatically selects best profile per destination
- **Custom anchors** - Configure your own SNI/dial host

---

### 2. 🔍 **Radar - Google Edge IP Scanner**
**NEW!** Find live Google edge IPs during network blackouts when DNS is blocked or forged.

**Perfect for:**
- 🇮🇷 Iran's national blackouts
- Network-wide DNS poisoning
- When names resolve to block pages but IPs still work

**How it works:**
1. Scans IPv4 CIDR ranges (default: Google AS15169)
2. Performs real Chrome-fingerprinted TLS handshakes
3. Ranks live IPs by latency
4. Pin the best IP to use as your fronting anchor

**Access:** Fronting tab → Radar section

---

### 3. 🌐 **Standalone Mode**
**NEW!** Browse without Apps Script or Cloudflare Worker relay - direct fronted browsing only.

**Features:**
- Browse using only domain fronting
- Standalone YouTube media playback
- TLS-fronted DNS over HTTPS (DoH)
- Google DNS (8.8.8.8, 8.8.4.4) + Cloudflare fallback
- Never uses system DNS resolver
- Mini-DNS listener on `127.0.0.1:5353`

**When to use:**
- When relay is blocked but fronting still works
- For maximum privacy (no Apps Script relay)
- Testing fronting profiles

**Access:** Fronting tab → Start Standalone

---

### 4. 🌑 **Blackout Mode / Single-IP**
**NEW!** Force all relay traffic through a single pinned Google edge IP.

**Perfect for extreme censorship:**
- Only one known-good IP is reachable
- DNS completely blocked
- Maximum filtering in place

**How it works:**
- All traffic routed through `216.239.38.120:443` (default)
- No DNS lookups performed
- Apps Script requests carried inside TLS connection
- Target websites not limited to Google

**Usage:**
- CLI flag: `--single-ip`
- Or configure in GUI: Network mode → Single-IP

---

### 5. 🔧 **Enhanced DNS System**
Complete DNS system overhaul with relay, wire protocol, and persistent caching.

**Features:**
- DNS relay via Apps Script → Worker → DoH provider
- Wire protocol implementation (RFC 1035)
- Persistent DNS cache with disk storage
- Mini-DNS listener on `127.0.0.1:5353` (UDP/TCP)
- Bulk refresh through relay
- Manual flush: `POST /api/dns/flush`
- DNS status page in GUI

**Files:** `dns_relay.go`, `dns_wire.go`, `dns_store.go`, `standalone_dns.go`

---

### 6. 📡 **Network Monitoring & Diagnostics**
**NEW!** Automatic network condition detection and health monitoring.

**Features:**
- Auto-detect Google edge IPs
- DNS health checks
- DoH provider testing
- Network condition detection
- Real-time diagnostics
- **"Detect network condition"** button in GUI

**Access:** Network tab → Detect network condition

---

### 7. 📊 **Usage Tracking & Quotas**
**NEW!** Monitor your daily API usage to stay within free tier limits.

**Tracks:**
- Google Apps Script requests (free tier: 20,000/day)
- Cloudflare Worker requests (free tier: 100,000/day)
- Real-time usage display
- Quota warnings when approaching limits
- Daily reset at midnight UTC

**Access:** Overview tab → Usage section

---

### 8. 💾 **Settings Backup & Restore**
**NEW!** Export and restore all settings as a single JSON file.

**Features:**
- Export all settings and profiles
- Includes saved relay credentials (AUTH_KEY)
- Cross-machine migration
- Profile history preserved
- One-click restore

**Security:** Backup file is as sensitive as your password - keep it private!

**Access:** Relay tab → Backup & restore

---

### 9. 🖥️ **System Integration**
**NEW!** Automatic system proxy configuration (Windows, macOS, Linux).

**Windows:**
- Auto-configure system proxy via registry
- Backup/restore proxy settings
- Safe configuration - restores on exit

**Unix/macOS:**
- Certificate trust store helpers
- Platform-specific installation

**Files:** `system_proxy_windows.go`, `system_proxy_other.go`, `trust_unix.go`, `trust_windows.go`

---

### 10. 🔌 **WebSocket Session Support**
Enhanced WebSocket upgrade support with Cloudflare Worker `WS_SESSIONS` binding.

**Features:**
- WebSocket session management
- Automatic session expiry handling
- Polling fallback when sessions unavailable
- Worker v4.3 required (included in this release)

---

## 🏗️ Architecture Changes

### From Monolithic to Modular

**Before:** One massive 10,000-line file (`medovpn-bridge.go`)

**After:** 50+ specialized files organized by responsibility:

```
client/
├── Core
│   ├── main.go              # Entry point
│   ├── controller.go        # Proxy lifecycle
│   ├── proxy.go             # HTTP/HTTPS proxy
│   └── server.go            # GUI API server
├── Fronting
│   ├── fronting.go          # Domain fronting engine
│   ├── radar.go             # IP scanner
│   ├── probe.go             # Fronting tests
│   └── httpx.go             # Connection pooling
├── DNS
│   ├── dns_relay.go         # Relay DNS
│   ├── dns_wire.go          # Wire protocol
│   ├── dns_store.go         # Persistent cache
│   └── standalone_dns.go    # Standalone DNS
├── Network
│   ├── network_monitor.go   # Health monitoring
│   ├── network_probes.go    # Connectivity checks
│   ├── diagnostics.go       # System diagnostics
│   └── routing_status.go    # Route verification
├── Integration
│   ├── ca.go                # Certificate management
│   ├── trust_unix.go        # Unix trust store
│   ├── trust_windows.go     # Windows trust store
│   ├── system_proxy_*.go    # System proxy config
│   └── platform_checks.go   # Platform detection
├── Features
│   ├── websocket.go         # WebSocket upgrade
│   ├── media.go             # Media streaming
│   ├── usage.go             # Usage tracking
│   ├── mode_control.go      # Mode switching
│   ├── blackout.go          # Blackout mode
│   └── extended_api.go      # Extended endpoints
├── Configuration
│   └── settings.go          # Settings & migration
└── Testing (15+ test files)
    ├── audit_test.go
    ├── reliability_test.go
    ├── deep_audit_test.go
    ├── blackout_dns_test.go
    ├── relay_live_test.go
    └── ... and 10 more
```

**Benefits:**
- ✅ Maintainable - Each file has single responsibility
- ✅ Testable - 500+ tests across 15+ test files
- ✅ Readable - Easy to understand and modify
- ✅ Scalable - Add features without breaking existing code

---

## 🧪 Testing & Quality

### Comprehensive Test Suite
**500+ test cases** across **15+ test files**:

- **Unit tests:** `proxy_test.go`, `mode_control_test.go`
- **Integration tests:** `audit_test.go`, `reliability_test.go`, `deep_audit_test.go`
- **Live tests (opt-in):** `relay_live_test.go`, `standalone_playback_live_test.go`
- **Blackout tests:** `blackout_dns_test.go`, `blackout_sim_live_test.go`
- **Verification:** `december_recheck_test.go`, `bugfix_audit_test.go`

### Audit Reports
Complete audit trail documenting all fixes:
- `BUGFIX_AUDIT_REPORT.md`
- `DECEMBER_RECHECK_REPORT.md`
- `BLACKOUT_NOVA_COMPARISON.md`

### Release Gate
Automated verification: `tools/verify-release.cjs`
```bash
node tools/verify-release.cjs            # Basic checks
node tools/verify-release.cjs --live     # + Relay/blackout checks
node tools/verify-release.cjs --playback # + YouTube playback test
```

---

## 📝 Server Component Updates

### Google Apps Script v4.2
**Updates:**
- WebSocket expiry fixes
- HTTP header filtering improvements
- Relay-key handling on redirects
- Batch retry logic enhancements

**How to update:** Redeploy `google-apps-script/code.gs` to your existing deployment

### Cloudflare Worker v4.3
**Updates:**
- `WS_SESSIONS` Durable Object binding
- WebSocket session management
- Session expiry handling
- Protocol fixes

**How to update:** Redeploy `cloudflare-worker/worker.js` to your existing Worker

### Test Suites
- **NEW:** `google-apps-script/relay-service.test.cjs`
- **NEW:** `cloudflare-worker/worker-runtime.test.cjs`

---

## ⚙️ Installation & Setup

### Quick Start

#### 1. Download
Download `medofront-bridge-v2.2.10-windows-amd64.exe` from this release.

#### 2. Run
```bash
# Windows
.\medofront-bridge-v2.2.10-windows-amd64.exe

# Control panel opens automatically at http://127.0.0.1:5560
```

#### 3. Configure
1. **Certificate:** Generate or import in Certificate tab
2. **Relay:** Enter Apps Script URL and AUTH_KEY in Relay tab
3. **Fronting:** Select profile in Fronting tab (Auto recommended)
4. **Start:** Press Start in Overview tab
5. **Browser:** Configure proxy to `127.0.0.1:5555`

### For Existing MedoVPN Bridge Users

**Automatic migration:**
1. Stop old MedoVPN Bridge
2. **Uninstall V2RayNG** (no longer needed!)
3. Run new MedoFront Bridge
4. Settings migrate automatically
5. Configure fronting profile (replaces V2RayNG)

Your Apps Script URL, AUTH_KEY, and saved profiles are preserved.

---

## 🔧 Build from Source

### Requirements
- Go 1.21 or later
- Windows, Linux, or macOS

### Build
```bash
git clone https://github.com/mehrdad1986/MedoVPN-Bridge.git
cd MedoVPN-Bridge/client
go build -o medofront-bridge .
```

### Alternative Build (Standalone)
```bash
go build -tags mainvpn -o medofront-mainvpn.exe mainvpn.go
```

---

## 📚 Documentation

### New Documentation Files
- **CREDENTIALS_GUIDE.md** - Secure credential management
- **MIGRATION_SUMMARY.md** - Detailed change list
- **VERSION_COMPARISON.md** - Old vs new comparison
- **PUSH_CHECKLIST.md** - Release checklist

### Updated
- **README.md** - MedoFront architecture and features
- **SETUP.md** - Deployment instructions

---

## 🎯 CLI Usage

### New Flags
```bash
./medofront-bridge [options]

Options:
  -listen string
        Browser proxy address (default "127.0.0.1:5555")
  -gui-listen string
        Control panel address (default "127.0.0.1:5560")
  -open-gui
        Open control panel in browser (default true)
  -settings-file string
        Path to settings file (default: auto)
  -ca-dir string
        CA certificate directory (default: auto)
  -ca-cert string
        Use this CA certificate
  -ca-key string
        CA private key
  -generate-cert
        Generate CA and exit
  -v    Log every fronted host (verbose)
  -version
        Print version and exit
  -check-route string         [NEW]
        Headless relay test of URL
  -single-ip                  [NEW]
        Force single-IP blackout mode
  -refresh-dns                [NEW]
        Refresh DNS database and exit
  -dns-output string          [NEW]
        DNS refresh output path
```

### Examples
```bash
# Basic usage
./medofront-bridge

# Single-IP blackout mode
./medofront-bridge -single-ip

# Headless relay test
./medofront-bridge -check-route "https://www.google.com"

# Just generate certificate
./medofront-bridge -generate-cert

# Verbose fronting logs
./medofront-bridge -v

# Custom ports
./medofront-bridge -listen "127.0.0.1:8888" -gui-listen "127.0.0.1:8080"
```

---

## 🔐 Security

### Credentials
- ✅ **NO** hardcoded credentials in source code
- ✅ **NO** API keys or secrets in repository
- ✅ Settings file properly gitignored
- ✅ Test files use only placeholders

### How Credentials Work
1. **Environment variables** (development):
   ```bash
   export GAS_SCRIPT_URL="https://script.google.com/macros/s/.../exec"
   export GAS_AUTH_KEY="your-password"
   ```

2. **Settings file** (runtime):
   - Auto-created: `medofront-settings.json`
   - Location: User config directory
   - Contains AUTH_KEY - keep private!

3. **GUI** (easiest):
   - Enter in Relay tab
   - Saved to settings file

### Certificate Security
- Local CA generated on your machine
- Never leaves your computer
- Only trusted by your browser
- Private key stored securely

---

## 🌍 Use Cases

### For Individuals
- Bypass censorship and access blocked sites
- Privacy from ISP surveillance
- Access during internet shutdowns
- Geographic restriction bypass

### For Organizations
- Journalist secure communication
- Activist privacy protection
- Research in restricted environments
- Emergency backup internet access

### For Developers
- Test censorship circumvention
- Research domain fronting
- Analyze network conditions
- Build anti-censorship tools

---

## 📊 Statistics

### Code Metrics
| Metric | Old | New |
|--------|-----|-----|
| Go files | 1 | 50+ |
| Lines of code | ~10,000 | ~12,000 |
| Test files | 1-2 | 15+ |
| Test cases | <50 | 500+ |
| External dependencies | V2RayNG | None |
| Go modules | 0 | 2 (uTLS, x/sys) |

### This Release
- **67 files changed**
- **37,679 insertions**
- **4,621 deletions**
- **60 new files**
- **6 files modified**
- **1 file deleted** (old medovpn-bridge.go)

---

## 🐛 Bug Fixes

All issues from previous audit reports have been fixed:
- ✅ WebSocket session expiry
- ✅ HTTP header filtering
- ✅ Relay key handling on redirects
- ✅ Batch retry logic
- ✅ DNS resolution failures
- ✅ Certificate trust issues
- ✅ Connection pool exhaustion
- ✅ Memory leaks in long-running sessions

See audit reports for detailed verification.

---

## ⚠️ Breaking Changes

### For Users
1. **V2RayNG removed** - Uninstall it; no longer needed
2. **Settings migration** - Automatic, but v2ray fields dropped
3. **GUI changes** - V2RayNG tab → Fronting tab
4. **New entry point** - `main.go` instead of `medovpn-bridge.go`

### For Developers
1. **Build command changed:**
   - Old: `go build medovpn-bridge.go`
   - New: `go build .` or `go build -o medofront-bridge .`
2. **Module name:** Now uses go.mod
3. **Dependencies:** Requires uTLS and x/sys
4. **API endpoints:** Some endpoints renamed/added

---

## 🔄 Migration Guide

### From MedoVPN Bridge → MedoFront Bridge

**Step 1: Backup**
```bash
# Export your settings (optional, but recommended)
1. Open old MedoVPN Bridge
2. Go to Relay tab
3. Click "Backup & restore" → Export
4. Save the JSON file
```

**Step 2: Uninstall V2RayNG**
V2RayNG is no longer needed. You can safely uninstall it.

**Step 3: Install MedoFront Bridge**
1. Download `medofront-bridge-v2.2.10-windows-amd64.exe`
2. Run it - control panel opens automatically
3. Settings migrate automatically from old location

**Step 4: Configure Fronting**
1. Go to Fronting tab
2. Select profile (Auto recommended)
3. Click "Test fronting"

**Step 5: Start**
Press Start in Overview tab. Your relay configuration is preserved!

---

## 📞 Support

- **Issues:** [GitHub Issues](https://github.com/mehrdad1986/MedoVPN-Bridge/issues)
- **Discussions:** [GitHub Discussions](https://github.com/mehrdad1986/MedoVPN-Bridge/discussions)
- **Documentation:** See README.md and SETUP.md

---

## 🙏 Acknowledgments

- **Domain fronting engine** ported from [Domain-Fronting-app-vpn](https://github.com/mehrdad1986/Domain-Fronting-app-vpn)
- **uTLS library** for Chrome TLS fingerprinting
- All contributors and testers

---

## 📜 License

MIT License - see [LICENSE](LICENSE) file

---

## ⚡ Quick Links

- 📖 [README.md](README.md) - Full documentation
- 🔧 [SETUP.md](SETUP.md) - Deployment guide
- 🔐 [CREDENTIALS_GUIDE.md](CREDENTIALS_GUIDE.md) - Credential security
- 📊 [VERSION_COMPARISON.md](VERSION_COMPARISON.md) - Old vs new
- 🔄 [MIGRATION_SUMMARY.md](MIGRATION_SUMMARY.md) - Change details

---

<div align="center">

**Made with ❤️ for internet freedom**

⭐ Star this repo if it helps you stay connected!

🇮🇷 Dedicated to those fighting for digital rights in censored regions

</div>
