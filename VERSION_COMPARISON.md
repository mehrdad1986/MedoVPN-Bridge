# Version Comparison: Old vs New (v2.2.10)

## 🔄 MAJOR ARCHITECTURAL CHANGE

### **OLD: MedoVPN Bridge** (What's on GitHub now)
- **Monolithic file**: `medovpn-bridge.go` (~10,000+ lines)
- **External dependency**: Requires V2RayNG running on `127.0.0.1:10808`
- **Two separate apps**: Client + V2RayNG proxy
- **Version**: Not explicitly versioned in README

### **NEW: MedoFront Bridge v2.2.10** (Your current development version)
- **Modular architecture**: 50+ specialized Go files
- **Embedded fronting**: V2RayNG dependency **completely removed**
- **Single binary**: Everything in one executable
- **Versioned**: Explicitly v2.2.10 with audit trail

---

## 📊 Key Differences Summary

| Feature | OLD (GitHub) | NEW (v2.2.10) |
|---------|--------------|---------------|
| **Name** | MedoVPN Bridge | **MedoFront Bridge** |
| **Architecture** | Monolithic | **Modular (50+ files)** |
| **V2RayNG Dependency** | Required external app | **Removed — embedded fronting** |
| **Domain Fronting** | Via V2RayNG | **Built-in engine (Go port)** |
| **Code Structure** | 1 massive file | **50+ specialized files** |
| **Standalone Mode** | Not available | **✅ NEW: Standalone browsing** |
| **Radar Feature** | Not available | **✅ NEW: Google edge IP scanner** |
| **DNS Relay** | Basic | **✅ Enhanced with wire protocol** |
| **Network Monitoring** | Basic | **✅ Advanced diagnostics** |
| **Test Suite** | Minimal | **✅ 15+ test files, 500+ tests** |
| **WebSocket** | Basic | **✅ Enhanced with upgrade support** |
| **Media Streaming** | Limited | **✅ Standalone YouTube media** |
| **Blackout Mode** | Not available | **✅ NEW: Single-IP forced routing** |
| **Settings Migration** | Manual | **✅ Automatic V2RayNG → fronting** |
| **Certificate Trust** | Manual | **✅ Platform-specific helpers** |
| **System Proxy** | Manual | **✅ Auto-configuration (Windows/Unix)** |
| **Usage Tracking** | None | **✅ NEW: Daily quotas and limits** |
| **Build System** | Single file | **✅ go.mod with dependencies** |
| **Documentation** | Extensive README | **✅ README + audit reports** |

---

## 🎯 What Was **REMOVED** in New Version

### 1. **V2RayNG Dependency** ❌
**OLD:**
```
Browser → MedoVPN Client → V2RayNG (127.0.0.1:10808) → Apps Script → Worker → Target
```

**NEW:**
```
Browser → MedoFront Client (embedded fronting) → Apps Script → Worker → Target
```

**Why removed:**
- V2RayNG was external app users had to install separately
- Added complexity and failure point
- Only used for domain fronting capability
- Fronting engine ported from [Domain-Fronting-app-vpn](https://github.com/mehrdad1986/Domain-Fronting-app-vpn)

### 2. **V2RayNG Configuration Fields** ❌
**OLD settings.json:**
```json
{
  "v2rayIP": "127.0.0.1",
  "v2rayPort": 10808,
  "v2rayType": "http",
  ...
}
```

**NEW settings.json:**
```json
{
  "frontID": "auto",
  "frontSNI": "www.google.com",
  "frontDialHost": "...",
  ...
}
```

**Migration:** Automatic! Old settings are migrated on first load — GAS URL, key, and profiles preserved; v2ray fields dropped.

### 3. **External Process Management** ❌
- OLD: Had to verify V2RayNG was running (`probeV2RayPort()`)
- NEW: In-process fronting, no external checks needed

---

## 🆕 What Was **ADDED** in New Version

### 1. **Embedded Fronting Engine** ✅
**Source:** Ported from [Domain-Fronting-app-vpn](https://github.com/mehrdad1986/Domain-Fronting-app-vpn)

**Features:**
- Built-in anchor profiles: Google, GitHub/Fastly, Meta, Cloudflare
- **Auto mode**: Per-destination anchor selection
- Custom anchors: Your own SNI / dial host
- Chrome TLS fingerprinting via uTLS
- Certificate verification with multiple accepted names
- ISP block-page CIDR rejection
- Ad blocking (optional)
- Fronting statistics in GUI

**Files:**
- `fronting.go` - Main engine
- `httpx.go` - Connection pooling
- `probe.go` - Profile testing

---

### 2. **Radar — Google Edge IP Scanner** 🆕
**What:** Scans IPv4 CIDR ranges to find live Google edge IPs during blackouts

**How it works:**
1. User enters CIDR ranges (default: Google AS15169)
2. Performs Chrome-fingerprinted, domain-fronted TLS handshakes
3. Ranks survivors by latency
4. User pins winning IP as anchor dial target

**Use case:** Iran's national blackouts where DNS is forged but raw IP reachability survives

**Endpoints:**
- `POST /api/radar/start`
- `POST /api/radar/stop`
- `GET /api/radar/status`
- `POST /api/radar/pin`

**File:** `radar.go`

---

### 3. **Standalone Mode** 🆕
**What:** Browse without Apps Script or Worker — fronting only

**Features:**
- Standalone YouTube media playback
- TLS-fronted DoH on TCP 443
- Google DNS fallback (8.8.8.8, 8.8.4.4)
- Cloudflare DoH fallback
- Never uses system resolver
- Mini-DNS serves cached records

**Use case:** When relay is blocked but fronted paths work

**Controls:** Separate Start/Stop in Fronting view

**Files:**
- `standalone_dns.go`
- `standalone_socket.go`
- `media.go`

---

### 4. **Blackout Mode / Single-IP** 🆕
**What:** Force relay traffic to single pinned IP (`216.239.38.120:443`)

**Use case:** Extreme censorship — only one known-good IP

**Features:**
- No DNS/DoH lookups
- All traffic through single Google edge IP
- Apps Script requests carried inside
- Websites not limited to Google

**Flag:** `-single-ip`

**Setting:** `networkMode: "single-ip"`

---

### 5. **Enhanced DNS System** ✅
**OLD:** Basic DNS caching

**NEW:**
- **DNS relay:** Via Apps Script → Worker → DoH provider
- **Wire protocol implementation** (`dns_wire.go`)
- **Persistent cache** (`dns_store.go`)
- **Mini-DNS listener** on `127.0.0.1:5353`
- **Bulk refresh** through relay
- **Flush endpoint:** `POST /api/dns/flush`
- **DNS status page** in GUI

**Files:**
- `dns_relay.go`
- `dns_wire.go`
- `dns_store.go`

---

### 6. **Network Monitoring** 🆕
**Features:**
- Automatic Google edge detection
- DNS health checks
- DoH provider testing
- Network condition detection
- Real-time diagnostics
- **"Detect network condition"** button in GUI

**Files:**
- `network_monitor.go`
- `network_probes.go`
- `diagnostics.go`
- `routing_status.go`

---

### 7. **WebSocket Enhancements** ✅
**OLD:** Basic WebSocket relay

**NEW:**
- WebSocket upgrade support
- Session management
- Expiry handling
- Worker `WS_SESSIONS` binding
- Polling fallback

**Files:**
- `websocket.go`
- Worker v4.3 with session fixes

---

### 8. **Usage Tracking & Quotas** 🆕
**Features:**
- Daily GAS request tracking
- Daily Worker request tracking
- Quota warnings
- Usage ledger persistence
- GUI quota display

**File:** `usage.go`

**Settings:**
```json
{
  "gasDailyLimit": 20000,
  "workerDailyLimit": 100000
}
```

---

### 9. **System Integration** 🆕
**Windows:**
- Auto-configure system proxy
- Registry integration
- Backup/restore proxy settings
- File: `system_proxy_windows.go`

**Unix/macOS:**
- Platform-specific trust store
- Certificate installation helpers
- File: `system_proxy_other.go`, `trust_unix.go`

---

### 10. **Extended API Endpoints** 🆕
**New endpoints:**
- `POST /api/radar/start` - Start IP scanner
- `POST /api/radar/stop` - Stop IP scanner
- `GET /api/radar/status` - Scanner status
- `POST /api/radar/pin` - Pin selected IP
- `POST /api/dns/flush` - Flush DNS cache
- `GET /api/network/status` - Network diagnostics
- `POST /api/settings/export` - Backup settings
- `POST /api/settings/import` - Restore settings
- `GET /api/usage` - Usage statistics

**File:** `extended_api.go`

---

### 11. **Comprehensive Test Suite** ✅
**OLD:** Minimal tests

**NEW: 15+ test files:**
- `proxy_test.go` - Core proxy tests
- `audit_test.go` - Initial audit
- `reliability_test.go` - Reliability checks
- `deep_audit_test.go` - Deep audit
- `followup_audit_test.go` - Follow-up tests
- `recheck_test.go` - Recheck verification
- `repairs_test.go` - Repair logic
- `logfix_test.go` - Logging tests
- `comprehensive_audit_test.go` - Full audit
- `blackout_dns_test.go` - Blackout DNS
- `blackout_sim_live_test.go` - Blackout simulation
- `december_recheck_test.go` - December recheck
- `bugfix_audit_test.go` - Bugfix verification
- `relay_live_test.go` - Live relay tests (opt-in)
- `standalone_fronting_test.go` - Standalone tests
- `standalone_playback_live_test.go` - Media tests
- `mode_control_test.go` - Mode switching

**Total:** 500+ tests

---

### 12. **Build System & Dependencies** ✅
**OLD:**
```go
// Single file, inline dependencies
```

**NEW: go.mod:**
```go
module medofront-bridge

require (
    github.com/refraction-networking/utls v1.x.x  // Chrome TLS fingerprinting
    golang.org/x/sys v0.x.x                       // Windows registry, platform APIs
)
```

**Benefits:**
- Proper dependency management
- Version locking
- Reproducible builds
- Easier updates

---

### 13. **Documentation Improvements** 📚
**OLD:**
- Single comprehensive README
- SETUP.md

**NEW:**
- README.md (updated with v2.2.10 info)
- SETUP.md (updated)
- **Audit reports:**
  - `BUGFIX_AUDIT_REPORT.md`
  - `DECEMBER_RECHECK_REPORT.md`
  - `BLACKOUT_NOVA_COMPARISON.md`
  - Earlier audit reports
- **Release verification:**
  - `tools/verify-release.cjs`

---

### 14. **Mode Control** 🆕
**Features:**
- Switch between relay and standalone
- Automatic mode detection
- Smooth transitions
- State preservation

**File:** `mode_control.go`

**Modes:**
- `auto` - Automatic selection
- `blackout` - Blackout mode
- `single-ip` - Forced single IP
- `standalone` - Fronting only

---

### 15. **Backup & Restore** 🆕
**What:** Export/import all settings and profiles as single JSON

**Features:**
- Includes AUTH_KEY (encrypted at rest)
- Cross-machine restore
- Profile migration
- Relay history preservation

**GUI:** Relay view → "Backup & restore"

**Security:** Backup file is as secret as your password

---

## 🏗️ Code Organization Comparison

### OLD (Monolithic)
```
client/
└── medovpn-bridge.go  (~10,000 lines)
    ├── Main entry point
    ├── GUI HTML/CSS/JS
    ├── HTTP proxy
    ├── Certificate management
    ├── Settings
    ├── V2RayNG integration
    ├── Apps Script relay
    └── Everything else
```

### NEW (Modular)
```
client/
├── main.go              # Entry point (200 lines)
├── assets.go            # GUI HTML/CSS/JS (embedded)
├── server.go            # Control panel API
├── controller.go        # Proxy lifecycle
├── proxy.go             # HTTP/HTTPS proxy
├── fronting.go          # Domain fronting engine
├── radar.go             # IP scanner
├── probe.go             # Fronting/relay tests
├── settings.go          # Configuration
├── ca.go                # Certificate management
├── trust_unix.go        # Unix certificate trust
├── trust_windows.go     # Windows certificate trust
├── dns_relay.go         # DNS relay
├── dns_wire.go          # DNS protocol
├── dns_store.go         # DNS cache
├── standalone_dns.go    # Standalone DNS
├── standalone_socket.go # Standalone networking
├── media.go             # Media streaming
├── websocket.go         # WebSocket upgrade
├── network_monitor.go   # Network monitoring
├── network_probes.go    # Connectivity checks
├── diagnostics.go       # System diagnostics
├── extended_api.go      # Extended endpoints
├── usage.go             # Usage tracking
├── mode_control.go      # Mode switching
├── routing_status.go    # Route verification
├── blackout.go          # Blackout mode
├── httpx.go             # HTTP helpers
├── platform_checks.go   # Platform detection
├── system_proxy_windows.go  # Windows proxy
├── system_proxy_other.go    # Unix/macOS proxy
├── route_check.go       # Headless route tests
└── 15+ test files       # Comprehensive tests
```

---

## 📝 GUI Changes

### OLD GUI Sections:
1. Overview
2. **V2RayNG** (IP, port, type, test button)
3. Relay (GAS URL, AUTH_KEY)
4. Certificate
5. Logs

### NEW GUI Sections:
1. Overview (with mode toggle)
2. **Fronting** (profiles, anchor SNI, Radar, ad blocking) 🆕
3. **Network** (diagnostics, detection) 🆕
4. **DNS** (status, flush, provider selection) 🆕
5. Relay (GAS URL, AUTH_KEY, **backup/restore**) ✅
6. Certificate
7. Logs

**Keyboard shortcuts:** `1`-`7` to switch views

---

## 🔧 Configuration Changes

### OLD Settings Schema:
```json
{
  "browserIP": "127.0.0.1",
  "browserPort": 5555,
  "v2rayIP": "127.0.0.1",        ← REMOVED
  "v2rayPort": 10808,            ← REMOVED
  "v2rayType": "http",           ← REMOVED
  "gasURL": "https://...",
  "authKey": "...",
  "profiles": [...]
}
```

### NEW Settings Schema:
```json
{
  "browserIP": "127.0.0.1",
  "browserPort": 5555,
  "gasURL": "https://...",
  "authKey": "...",
  "frontID": "auto",             ← NEW
  "frontSNI": "www.google.com",  ← NEW
  "frontDialHost": "...",        ← NEW
  "localDNSSuffixes": "...",     ← NEW
  "blockAds": false,             ← NEW
  "blackoutMode": false,         ← NEW
  "googleEdgeIPs": [...],        ← NEW
  "networkMode": "auto",         ← NEW
  "standalone": false,           ← NEW
  "autoSystemProxy": true,       ← NEW
  "workerURL": "...",            ← NEW
  "workerKey": "...",            ← NEW
  "preferredDoH": "...",         ← NEW
  "dnsListen": "127.0.0.1:5353", ← NEW
  "gasDailyLimit": 20000,        ← NEW
  "workerDailyLimit": 100000,    ← NEW
  "profiles": [...],
  "activeProfileID": "..."       ← NEW
}
```

---

## 🚀 Server Component Changes

### Google Apps Script
**OLD:** Version not specified
**NEW:** **v4.2**

**Changes:**
- WebSocket expiry fixes
- HTTP header filtering improvements
- Relay-key handling on redirects
- Batch retry logic

### Cloudflare Worker
**OLD:** Version not specified
**NEW:** **v4.3**

**Changes:**
- WebSocket session support (`WS_SESSIONS` binding)
- Session expiry handling
- Protocol fixes
- **New test file:** `worker-runtime.test.cjs`

---

## 📋 Command-Line Changes

### OLD Flags:
```bash
./medovpn-bridge \
  --listen "127.0.0.1:5555" \
  --gui-listen "127.0.0.1:5560" \
  --ca-cert "/path/cert.crt" \
  --ca-key "/path/key.key" \
  --no-open
```

### NEW Flags (Additional):
```bash
./medofront-bridge \
  --listen "127.0.0.1:5555" \
  --gui-listen "127.0.0.1:5560" \
  --ca-cert "/path/cert.crt" \
  --ca-key "/path/key.key" \
  --open-gui \
  --settings-file "/path/settings.json" \
  --ca-dir "/path/ca/" \
  --generate-cert \
  -v \
  --version \
  --check-route "https://example.com" ← NEW
  --single-ip ← NEW
  --refresh-dns ← NEW
  --dns-output "/path/output.json" ← NEW
```

---

## 🎓 Learning From The Change

### Why This Matters:
1. **Simpler deployment** - One binary instead of two apps
2. **Better reliability** - No external process dependencies
3. **More features** - Radar, standalone, blackout mode
4. **Better code quality** - Modular, testable, maintainable
5. **Production-ready** - Comprehensive tests and audits

### For Users Migrating:
- **Automatic migration:** Old settings just work
- **No V2RayNG needed:** Remove it after upgrading
- **Same relay setup:** GAS and Worker deployments unchanged
- **More options:** Standalone, radar, blackout modes available

---

## 📊 Statistics

| Metric | OLD | NEW |
|--------|-----|-----|
| **Go files** | 1 | 50+ |
| **Lines of code** | ~10,000 | ~12,000 (better organized) |
| **Test files** | 1-2 | 15+ |
| **Test cases** | <50 | 500+ |
| **External dependencies** | V2RayNG | None (embedded) |
| **Go modules** | 0 (single file) | 2 (uTLS, x/sys) |
| **GUI sections** | 5 | 7 |
| **API endpoints** | ~10 | ~20 |
| **Network modes** | 1 (relay only) | 4 (auto/blackout/single-ip/standalone) |
| **Build artifacts** | 1 executable | 1 executable |

---

## ✅ Summary: What Changed?

### Removed:
- ❌ V2RayNG external dependency
- ❌ V2RayNG configuration GUI section
- ❌ External process management
- ❌ Monolithic code structure

### Added:
- ✅ Embedded domain fronting engine
- ✅ Radar (Google edge IP scanner)
- ✅ Standalone browsing mode
- ✅ Blackout / single-IP mode
- ✅ Enhanced DNS relay with wire protocol
- ✅ Network monitoring and diagnostics
- ✅ WebSocket session support
- ✅ Usage tracking and quotas
- ✅ System proxy auto-configuration
- ✅ Settings backup/restore
- ✅ Comprehensive test suite (500+ tests)
- ✅ Modular architecture (50+ files)
- ✅ Audit trail and verification tools

### Improved:
- ⚡ Performance (in-process fronting)
- 🔒 Security (better credential handling)
- 📚 Documentation (audit reports)
- 🧪 Testing (15+ test files)
- 🔧 Maintainability (modular code)
- 🎨 GUI (more sections, keyboard shortcuts)
- 🌐 Reliability (automatic migration, failover)

---

**Bottom Line:** You've transformed MedoVPN Bridge from a V2RayNG-dependent monolith into MedoFront Bridge v2.2.10 — a standalone, production-grade, comprehensively-tested censorship circumvention client with advanced features for extreme network conditions.
