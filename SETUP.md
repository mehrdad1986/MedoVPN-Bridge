# 🚀 Quick Setup Guide

## Current local build: 2.2.10

From the `client` directory, run `go run .` or `./medofront-bridge.exe` on Windows. To test the single Google entry IP, use `go run . -single-ip`. Keep the terminal open while running from source. The GUI address is `http://127.0.0.1:5560`.

Version 2.2.10 fixes standalone YouTube video routing and uncached DNS, streamed downloads and event delivery, certificate removal after restart, and settings recovery backups. It also updates vulnerable TLS/compression dependencies. Source builds require Go 1.26+. See [the bug-fix audit](../BUGFIX_AUDIT_REPORT.md) for verification and the [December 3 recheck](../DECEMBER_RECHECK_REPORT.md) for the preceding build. Restart an already running app to use the rebuilt executable. Running `go run main.go` alone does not compile the package.

Update the existing Apps Script deployment with `google-apps-script/code.gs` (4.2) and the existing Worker with `cloudflare-worker/worker.js` (4.3) to activate the server fixes. Apps Script now requires an HTTPS Worker URL without credentials and refuses to follow relay-endpoint redirects. Worker 4.3 repairs expired WebSocket sessions and connection-specific HTTP header filtering. The Worker uses the `WS_SESSIONS` binding to `RelaySocket` and the SQLite migration in `cloudflare-worker/wrangler.jsonc`. Set that configuration's Worker name to the correct existing deployment; do not assume its placeholder names the current live service. Keep your existing deployed keys and URLs when applying the source updates. No remote deployment was performed during this audit.

The [2.2.7 log repair report](../LOG_FIX_REPORT.md) records the preceding fixes: relay DNS/provider visibility, fallback when Windows blocks the mini-DNS port, and distinguishing destination HTTP refusals from a failed relay. The live Claude test still returns a Cloudflare HTTP 403 challenge; this is not fixed by changing local DNS. The [2.2.6 comprehensive audit](../COMPREHENSIVE_AUDIT_REPORT.md), [2.2.5 network audit](../NETWORK_RELIABILITY_REPORT.md), [2.2.4 audit](../DEEP_AUDIT_REPORT.md) and [2.2.3 review](../RELIABILITY_REPORT.md) are preceding baselines. The original setup walkthrough below predates the new relay socket binding; copying JavaScript alone does not configure that binding.

## Prerequisites

- Windows 10/11 or Linux (macOS works too)
- Administrator/root access (only for installing the local CA into the system trust store)
- Go 1.26+ to build the client from source; local Windows executables are also provided
- Google Account (for Apps Script)
- Cloudflare Account (free tier)

## 5-Minute Setup

### 1️⃣ Deploy Google Apps Script (2 minutes)

1. Visit https://script.google.com/
2. Click **"New Project"**
3. Copy everything from `google-apps-script/code.gs`
4. Paste into the editor
5. **Line 3**: Change `AUTH_KEY = "PUT_YOUR_PASSWORD_HERE"` to your own strong password
6. **Line 4**: You'll update `WORKER_URL` after Step 2
7. Click **Deploy** → **New Deployment** → **Web app**
8. **Execute as**: Me
9. **Who has access**: Anyone
10. Click **Deploy** and copy the URL

### 2️⃣ Deploy Cloudflare Worker (2 minutes)

1. Visit https://dash.cloudflare.com/
2. Go to **Workers & Pages** → **Create Application** → **Create Worker**
3. Name it (example: `medo-endpoint`)
4. Click **Quick Edit**
5. Copy everything from `cloudflare-worker/worker.js`
6. Paste into the editor (replace all existing code)
7. **Line 3**: Change `WORKER_URL` to your worker URL (example: `https://medo-endpoint.yourname.workers.dev`)
8. Click **Save and Deploy**
9. **Copy your worker URL**

### 3️⃣ Update Google Apps Script

1. Go back to your Google Apps Script project
2. **Line 4**: Update `WORKER_URL` with the Cloudflare worker URL you just copied
3. Click **Deploy** → **Manage Deployments** → **Edit** (pencil icon)
4. **Version**: New version
5. Click **Deploy**

### 4️⃣ Build and Run the Client (1 minute)

```bash
cd client
go build -o medofront-bridge .

# Linux / macOS
./medofront-bridge

# Windows (PowerShell)
.\medofront-bridge.exe   # this .exe is produced by YOUR build, it is not shipped
```

The control panel opens automatically at http://127.0.0.1:5560 (use `-open-gui=false` to suppress).

### 5️⃣ Configure the Client

In the web GUI that opened:

1. **Relay** view — **Google Apps Script URL**: paste your GAS URL from Step 1
2. **Auth Key**: enter the password you set in Step 1 (or use **Test relay** to verify)
3. **Fronting** view — keep **Auto** or pick an anchor profile; **Test fronting** should report the target reached through the anchor
4. **Certificate** view — click **Generate** (or import your own), then **Install certificate**
5. Press **Start**

> Migrating from MedoVPN-Bridge? Your old `*-settings.json` is understood: the Apps Script URL, key and saved profiles are kept; the obsolete `v2rayIP` / `v2rayPort` / `v2rayType` fields are dropped automatically. There is no V2RayNG to install or keep running anymore.

### 6️⃣ Configure Your Browser

**Firefox:**
1. Settings → Network Settings → Manual proxy
2. HTTP Proxy: `127.0.0.1` Port: `5555`
3. ✅ Check "Also use this proxy for HTTPS"

**Chrome:**
1. Install [Proxy SwitchyOmega](https://chrome.google.com/webstore/detail/proxy-switchyomega/)
2. New profile → HTTP proxy `127.0.0.1:5555`

## ✅ Test It

Visit https://www.google.com — if it loads, you're connected.

## 🔧 Troubleshooting

**"Certificate not trusted"**
- Re-run "Install certificate" from the GUI, or import `ca/medofront-ca.crt` manually as a trusted CA
- Restart your browser

**"Connection timeout"**
- Verify both GAS and Worker are deployed, and that the GAS deployment access is **Anyone**
- Test the worker health endpoint: `https://your-worker.workers.dev/`
- In the GUI, **Test fronting** and **Test relay** isolate which layer fails

**"Fronting works but the relay fails"**
- Almost always the Apps Script deployment (wrong URL, access not "Anyone", or a stale deployment version after editing the script)

**Settings file looks broken?**
- The client moves a corrupt file aside (`*.corrupt-<timestamp>`) and starts from defaults instead of crashing; check the logs view for details.

**Still having issues?**
- See the [full README](README.md)

## 🎉 You're Done!

You now have a two-tier, domain-fronted, censorship-resistant proxy with no external proxy software to maintain. Stay safe!
