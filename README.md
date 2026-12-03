# 🛡️ MedoFront Bridge

Current local client: **2.2.10**. See [the bug-fix audit](../BUGFIX_AUDIT_REPORT.md) for the latest reproduced defects, fixes, and verification. The [December 3 recheck](../DECEMBER_RECHECK_REPORT.md), [blackout simulation and Nova comparison](../BLACKOUT_NOVA_COMPARISON.md), and earlier audit reports record preceding baselines.

**Domain fronting** is directly below Overview and has separate Start/Stop controls. Starting it stops the relay VPN and uses only compatible fronting destinations, without Apps Script or the Worker. Starting the relay VPN switches back. **Detect the network condition** performs automatic Google edge, DNS and DoH checks while retaining the active browsing mode.

On Windows, run the current source from `client` with `go run .`, or launch the rebuilt `client/medofront-bridge.exe`. `go run main.go` omits the other source files. Add `-single-ip` to pin the relay entry to `216.239.38.120:443`; websites themselves are carried inside Apps Script requests and are not limited to Google.

The local Worker is **4.3** and Apps Script is **4.2**. These versions repair WebSocket expiry, HTTP header filtering, relay-key handling on redirects, and batch retries. Apply both server sources to the existing deployments to activate those fixes. Building the client does not deploy them. The Worker configuration's name is a placeholder and must identify the intended existing Worker before deployment. Keep existing deployed keys and URLs.

> A resilient, two-tier censorship-circumvention client for high-censorship environments — with **domain fronting built directly into the client**. No external proxy software required.

MedoFront Bridge is the successor to the MedoVPN Bridge client. It keeps the same two-relay architecture and the same repository layout, but the **V2RayNG dependency is gone — in both the GUI and the backend**. The job V2RayNG used to do as an external local proxy is now done in-process by an embedded domain-fronting engine ported from [Domain-Fronting-app-vpn](https://github.com/mehrdad1986/Domain-Fronting-app-vpn).

```
Browser → MedoFront Bridge (TLS MITM, local CA) → Google Apps Script → Cloudflare Worker → Target
                              │
                              └─ every hop to the relay is domain-fronted
                                 (e.g. TLS SNI www.google.com → Host script.google.com)
```

## Why the change?

V2RayNG was an **external** application the user had to install, run, and keep configured at `127.0.0.1:10808` before MedoVPN Bridge could reach the relay. But the only thing the client actually needed it for was its fronting capability — exactly what [Domain-Fronting-app-vpn](https://github.com/mehrdad1986/Domain-Fronting-app-vpn) already implements in Go. So MedoFront Bridge embeds that engine:

| | MedoVPN Bridge (before) | MedoFront Bridge (now) |
|---|---|---|
| Upstream to the relay | external V2RayNG on `127.0.0.1:10808` (HTTP/SOCKS5) | embedded fronting engine, no extra process |
| GUI | "V2RayNG local proxy" section (IP / port / type) | "Fronting" view (profile, anchor SNI, local-DNS bypass, ad blocking) |
| Backend | `probeV2RayPort()`, `validateV2Ray()`, `V2Ray*` settings, `recordV2Ray()`, fronted route via external proxy | `frontEngine` (Go port of Domain-Fronting-app-vpn) + `frontTransport` + `validateFronting()` |
| Settings file | `v2rayIP` / `v2rayPort` / `v2rayType` | dropped automatically on load; Apps Script URL, key and profiles are migrated |
| Failure mode | "V2RayNG is not reachable" when the external app was down | impossible — fronting is in-process |

## What carried over from Domain-Fronting-app-vpn

- **Built-in anchor profiles**: Google (`www.google.com`), GitHub/Fastly (`github.githubassets.com`), Meta (`www.microsoft.com`), Cloudflare (`cloudflare.com`), plus **Auto** (per-destination rules) and custom anchors (your own SNI / dial host).
- **DNS and persistent cache**: relay websites are resolved remotely; mini-DNS misses and bulk refresh use Apps Script → Worker → the selected DoH provider. Standalone browsing resolves new names through TLS-fronted DoH on TCP 443, with Google DNS at `8.8.8.8` / `8.8.4.4` and a Cloudflare fallback. It never starts Apps Script or uses the system resolver. Its mini-DNS listener serves saved records while bulk relay refresh is stopped. The DNS page reports both routes. Forced blackout and single-IP relay modes keep their original IP restrictions and never use the standalone DNS providers. `POST /api/dns/flush` clears temporary anchor entries and retains saved records.
- **Standalone YouTube media**: video requests use the real `*.googlevideo.com` CDN while retaining the Google anchor SNI. A pinned Google Search IP remains the route for compatible page requests; it is not used as a universal video server. Signed media URLs, CORS headers, browser ranges, and streaming bodies are preserved. Standalone playback requires the CDN and fronted DNS paths to be reachable; use the relay when the network permits only the pinned Search entry.
- **Chrome TLS fingerprinting** via uTLS (`utls.HelloChrome_Auto`), TLS 1.3, HTTP/2 + HTTP/1.1.
- **Certificate verification** with multiple accepted names per anchor.
- **ISP block-page CIDR rejection**. Legacy local-suffix preferences are retained for file compatibility; they do not create direct bypass routes. Relay browsing always goes through Apps Script.
- **Ad blocking** (optional) and **fronting statistics** (handshakes, DoH queries/failures, fronted vs direct vs blocked requests) in the GUI.

## Radar — finding live Google edge IPs during a blackout

Built for Iran's recurring national blackouts: DNS answers get forged, names resolve to block pages, and whole ranges can go silent while raw IP reachability to the CDN survives. The **Radar** (in the Fronting view) scans IPv4 CIDR ranges — the built-in list covers Google edge ranges (AS15169) — with the same Chrome-fingerprinted, domain-fronted TLS handshake a real browser session makes (SNI `www.google.com` by default), then ranks survivors by latency. Press **Use this IP** to pin a winner as the anchor's dial target; the fronting path then dials that address directly and spends no DNS queries on the anchor at all.

- A reachability test is a real fronted handshake, not a bare TCP ping — an address appears in the results only if the full TLS path works and the certificate covers the SNI.
- Probing is spread evenly across the ranges you give it (up to ~4,000 probes); scanning is cancellable and concurrent scans are refused. Results are kept sorted by ascending latency.
- It is honest about its limits: it cannot defeat SNI/DPI filtering that resets the handshake itself, and it cannot make every range answer — the blacklist moves. Narrow `Ranges to scan` to what makes sense for your network, or rotate anchor SNI if IP filtering alone is not in play.
- Pinning persists the custom Google anchor and immediately updates an active relay's next connections. It also cancels scans that could overwrite that selection. An active standalone fronting mode keeps its own anchor; the pin is used when starting the relay.
- Endpoints: `POST /api/radar/start` · `POST /api/radar/stop` · `GET /api/radar/status` · `POST /api/radar/pin`

## Repository layout (same as MedoVPN-Bridge)

```
MedoFront-Bridge/
├── client/                  # Go client source and local Windows executables
│   ├── main.go              # entry point, flags, control-panel startup
│   ├── assets.go            # embedded control-panel page (HTML/CSS/JS)
│   ├── server.go            # control-panel HTTP API + GUI handlers
│   ├── controller.go        # proxy lifecycle (start/stop), status snapshot
│   ├── proxy.go             # browser-facing MITM proxy + Apps Script relay
│   ├── fronting.go          # Domain-Fronting-app-vpn engine: fronts, DoH, uTLS, dialer
│   ├── radar.go             # edge-IP radar: CIDR expansion, fronted handshake probes, ranked results
│   ├── probe.go             # "Test fronting" / "Test relay" / public-IP checks
│   ├── settings.go          # persisted settings, profiles, V2RayNG migration
│   ├── ca.go                # local inspection-CA manager (generate/import/install)
│   ├── trust_unix.go        # system trust-store helper (Linux/macOS)
│   ├── trust_windows.go     # system trust-store helper (Windows)
│   ├── httpx.go             # shared helpers (logs, byte budget, pipe, …)
│   ├── proxy_test.go        # unit tests (migration, GUI cleanliness, fronting, radar)
│   ├── go.mod / go.sum      # module "medofront-bridge" (uTLS and Windows API helpers)
│   └── …
├── cloudflare-worker/
│   └── worker.js            # endpoint relay with WebSocket sessions
├── google-apps-script/
│   └── code.gs              # Apps Script bridge relay
├── releases/                # release and build instructions
├── LICENSE                  # MIT
├── README.md
└── SETUP.md
```

## Build

Requires Go 1.26+. Local Windows executables are in `client` and `client/release`; to build from source:

```bash
cd client
go build -o medofront-bridge .
```

Run it:

```bash
./medofront-bridge                # opens the control panel at http://127.0.0.1:5560
./medofront-bridge -generate-cert # just create the local CA, then exit
./medofront-bridge -v             # log every fronted host (debugging)
```

Flags: `-listen` (browser proxy, loopback only, default `127.0.0.1:5555`), `-gui-listen` (control panel, loopback only, default `127.0.0.1:5560`), `-open-gui` (default true), `-settings-file`, `-ca-dir`, `-ca-cert` / `-ca-key`, `-generate-cert`, `-v`, `-version`.

Environment: `GAS_SCRIPT_URL` and `GAS_AUTH_KEY` pre-fill the relay settings (they can also be entered in the GUI).

State is stored in `medofront-bridge/` inside the per-user config directory (e.g. `~/.config/medofront-bridge/` on Linux, `%APPDATA%\medofront-bridge` on Windows): `medofront-settings.json` (contains your key — keep it private) and `ca/` (the local inspection CA).

Control-panel keyboard shortcuts: `1` Overview · `2` Fronting · `3` Network · `4` DNS · `5` Relay · `6` Certificate · `7` Logs.

## How to use

1. Deploy `google-apps-script/code.gs` and `cloudflare-worker/worker.js` (see [SETUP.md](SETUP.md)).
2. Build and run the client; the control panel opens automatically.
3. In the **Relay** view, paste your Apps Script URL and `AUTH_KEY` (or use a saved profile), press **Test relay**.
4. In the **Fronting** view, keep **Auto** or pin a profile; press **Test fronting** to verify the anchor.
5. **Certificate** view → generate/import/install the local CA.
   - *If the blackout is active and the anchor does not answer:* open **Fronting → Radar**, press **Start scan**, and pin a Google edge IP that survives; then press **Start** on the Overview.
6. Point your browser at `127.0.0.1:5555` ("Also use this proxy for HTTPS").

## Notes

- **Everything from Domain-Fronting-app-vpn that the relay hop needs is here; nothing from V2RayNG remains.** The GUI contains no V2RayNG fields and the backend contains no V2RayNG code paths (a legacy MedoVPN `*-settings.json` is migrated on first load: GAS URL, key and profiles are kept, `v2ray*` fields are dropped).
- The current relay protocols include HTTP, chunked media retrieval and WebSocket polling. See SETUP.md for the required Worker binding.
- The client terminates browser TLS locally with its own CA; that CA never leaves the machine. Keep `ca/medofront-ca.key` private.
- The control panel and the browser proxy bind to loopback only.
- The relay carries ordinary browsing, APIs, bounded media chunks and WebSocket polling when the updated Worker has its `WS_SESSIONS` binding. WebRTC/UDP is not carried. Page retrieval does not establish video playback, login compatibility or support for every site.

Run `node tools/verify-release.cjs` from `client` for the repeatable local release gate. Add `--live` for saved-credential relay and blackout-route checks, `--playback` for a real standalone YouTube test requiring 20 seconds and decoded frames, and `--package` to replace the two local executable copies after the checks pass. Requires Go 1.26+, Node.js, the existing local Miniflare/Wrangler runtime, and Chromium.
- Settings and saved profiles (including the AUTH_KEY) can be exported as a single JSON backup and restored on the same or another machine — Relay view → **Backup & restore**. The file is as secret as a password; never share it.

## License

MIT (see [LICENSE](LICENSE)).
