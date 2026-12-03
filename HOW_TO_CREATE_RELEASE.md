# How to Create GitHub Release v2.2.10

## Step-by-Step Guide

### 1. Go to Releases Page
1. Visit: https://github.com/mehrdad1986/MedoVPN-Bridge/releases
2. Click **"Draft a new release"** button (top right)

---

### 2. Create Release Tag
In the **"Choose a tag"** field:
- Enter: `v2.2.10`
- Click **"Create new tag: v2.2.10 on publish"**

---

### 3. Set Release Title
```
v2.2.10 - MedoFront Bridge: Embedded Fronting & Major Refactoring
```

---

### 4. Add Release Description

Copy the entire content from `RELEASE_NOTES_v2.2.10.md` and paste it into the description box.

**OR use this shorter version:**

```markdown
# 🛡️ MedoFront Bridge v2.2.10

> **Major Release:** Complete architectural refactoring with V2RayNG dependency removed

## 🎉 What's New

### ⚠️ BREAKING CHANGES
- **V2RayNG is no longer required!** Domain fronting now built directly into client
- Renamed from MedoVPN Bridge → MedoFront Bridge
- Settings auto-migrate from old installations

## 🌟 New Features

### 🚀 Embedded Domain Fronting
No external dependencies! Single executable with built-in fronting engine.
- Google, GitHub/Fastly, Meta, Cloudflare profiles
- Auto mode + custom anchors
- Chrome TLS fingerprinting via uTLS

### 🔍 Radar - Google Edge IP Scanner
Find live Google IPs during blackouts when DNS is blocked.
- Scans IPv4 CIDR ranges (Google AS15169)
- Chrome-fingerprinted TLS handshakes
- Ranks by latency, pin best IP

### 🌐 Standalone Mode
Browse without Apps Script/Worker relay - direct fronted browsing.
- Standalone YouTube playback
- TLS-fronted DoH (Google + Cloudflare)
- Mini-DNS on 127.0.0.1:5353

### 🌑 Blackout Mode
Force all traffic through single pinned IP (216.239.38.120:443).
- Perfect for extreme censorship
- No DNS lookups
- Target websites not limited to Google

### 🔧 Enhanced DNS System
- DNS relay via Apps Script → Worker → DoH
- Wire protocol (RFC 1035)
- Persistent cache with disk storage
- Bulk refresh + manual flush

### 📡 Network Monitoring
- Auto-detect Google edge IPs
- DNS health checks
- DoH provider testing
- Real-time diagnostics

### 📊 Usage Tracking
- Monitor GAS/Worker daily quotas
- Real-time usage display
- Quota warnings

### 💾 Backup & Restore
Export/import all settings as single JSON file.

### 🖥️ System Integration
- Windows: Auto-configure system proxy
- Unix/macOS: Certificate trust helpers

### 🔌 WebSocket Sessions
Enhanced with Cloudflare Worker `WS_SESSIONS` binding.

## 🏗️ Architecture

**Before:** Monolithic 10,000-line file + V2RayNG dependency

**After:** 50+ modular files, no external dependencies
- Core: main.go, controller.go, proxy.go, server.go
- Fronting: fronting.go, radar.go, probe.go
- DNS: dns_relay.go, dns_wire.go, dns_store.go
- Network: network_monitor.go, diagnostics.go
- 15+ test files with 500+ tests

## 🧪 Quality

- ✅ 500+ test cases
- ✅ Comprehensive audit reports
- ✅ Automated release verification
- ✅ Production-grade reliability

## 📝 Server Updates

- **Apps Script v4.2:** WebSocket fixes, header filtering, relay-key handling
- **Cloudflare Worker v4.3:** WS_SESSIONS support, session management

## ⚙️ Installation

### Quick Start
1. Download `medofront-bridge-v2.2.10-windows-amd64.exe`
2. Run it - control panel opens at http://127.0.0.1:5560
3. Configure certificate, relay, fronting
4. Start proxy
5. Configure browser: 127.0.0.1:5555

### Migration from MedoVPN Bridge
1. Backup settings (optional)
2. **Uninstall V2RayNG** (no longer needed!)
3. Run MedoFront Bridge
4. Settings migrate automatically
5. Configure fronting profile

## 🔧 Build from Source

```bash
git clone https://github.com/mehrdad1986/MedoVPN-Bridge.git
cd MedoVPN-Bridge/client
go build -o medofront-bridge .
```

## 📚 Documentation

- [README.md](README.md) - Full documentation
- [SETUP.md](SETUP.md) - Deployment guide
- [CREDENTIALS_GUIDE.md](CREDENTIALS_GUIDE.md) - Security best practices
- [VERSION_COMPARISON.md](VERSION_COMPARISON.md) - Old vs new
- [MIGRATION_SUMMARY.md](MIGRATION_SUMMARY.md) - Detailed changes

## 🔐 Security

- ✅ No hardcoded credentials
- ✅ Settings file gitignored
- ✅ Test files use placeholders only
- ✅ Local CA never leaves your machine

## 🐛 Bug Fixes

All issues from previous audits fixed:
- WebSocket session expiry
- HTTP header filtering
- Relay key handling
- Batch retry logic
- DNS resolution failures
- Certificate trust issues
- Connection pool exhaustion

## 📊 Statistics

- **67 files changed**
- **37,679 insertions**
- **4,621 deletions**
- **60 new files**
- **15+ test files**
- **500+ test cases**

## 📞 Support

- [Issues](https://github.com/mehrdad1986/MedoVPN-Bridge/issues)
- [Discussions](https://github.com/mehrdad1986/MedoVPN-Bridge/discussions)
- [Documentation](README.md)

## 📜 License

MIT License

---

**Made with ❤️ for internet freedom**

🇮🇷 Dedicated to those fighting for digital rights in censored regions

⭐ Star this repo if it helps you stay connected!
```

---

### 5. Upload Release Binary

1. Find the file at:
   ```
   D:\my appppppppppppsssssss\medo front vpn - gas cloudflare\V2-MEDOFRONT\MedoVPN-Bridge-github\releases\medofront-bridge-v2.2.10-windows-amd64.exe
   ```

2. Drag and drop it into the **"Attach binaries"** section at the bottom

3. The file will upload (15.33 MB)

---

### 6. Mark as Latest Release

- ✅ Check **"Set as the latest release"**
- ✅ Check **"Create a discussion for this release"** (optional but recommended)

---

### 7. Pre-release (Optional)

If you want to mark it as pre-release:
- ✅ Check **"This is a pre-release"**

But since this is v2.2.10 with comprehensive testing, it's ready for production, so **DON'T check this**.

---

### 8. Publish

Click **"Publish release"** button

---

## ✅ After Publishing

Your release will appear at:
```
https://github.com/mehrdad1986/MedoVPN-Bridge/releases/tag/v2.2.10
```

Users can download:
- `medofront-bridge-v2.2.10-windows-amd64.exe` (15.33 MB)
- Source code (zip)
- Source code (tar.gz)

---

## 🎯 Release Badges

After creating the release, your README badges will work:
- Release badge: Shows "v2.2.10"
- Downloads badge: Tracks download count

---

## 📢 Announce the Release

### 1. Update README Badge
If not already there, add to top of README.md:
```markdown
[![Release](https://img.shields.io/github/v/release/mehrdad1986/MedoVPN-Bridge)](https://github.com/mehrdad1986/MedoVPN-Bridge/releases)
```

### 2. Create Discussion (if enabled)
GitHub can auto-create a discussion thread for the release.

### 3. Social Media (Optional)
Share on:
- Twitter/X
- Reddit (r/privacy, r/vpn, r/iran)
- Hacker News
- Developer forums

**Example announcement:**
```
🛡️ MedoFront Bridge v2.2.10 released!

Major update:
✅ V2RayNG removed - embedded fronting
🆕 Radar - Find live Google IPs during blackouts
🆕 Standalone mode - Browse without relay
🆕 Blackout mode - Single-IP routing
🧪 500+ tests - Production quality

Perfect for Iran's national blackouts 🇮🇷

https://github.com/mehrdad1986/MedoVPN-Bridge/releases/tag/v2.2.10

#censorship #privacy #iran #internetfreedom
```

---

## 🔄 Future Releases

For future releases:
1. Update version in `main.go` (line: `const appVersion = "2.2.11"`)
2. Build new executable
3. Copy to `releases/` folder with version name
4. Create release notes
5. Follow this guide again with new version number

---

## 📋 Checklist

Before publishing, verify:
- ✅ Tag version matches executable version (v2.2.10)
- ✅ Release notes are complete
- ✅ Binary is uploaded (15.33 MB)
- ✅ Binary filename includes version and platform
- ✅ "Set as latest release" is checked
- ✅ Description includes installation instructions
- ✅ Links to documentation work
- ✅ Security notes are clear (no credentials)

---

**You're ready to publish! 🚀**
