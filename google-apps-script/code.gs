// Google Apps Script service (v4.2)
//
// HOW TO USE
//  1. Open the project's EXISTING Code.gs, select everything, and paste this file over it.
//     Do NOT add it as a second file: two files that both declare AUTH_KEY / WORKER_URL stop the script from
//     loading, and Google then answers every request with its own error page instead of running doPost.
//  2. Edit the three settings below.
//  3. Run selfTest() once from the editor. It asks for the permissions this script needs and tells you whether
//     the Worker leg works.
//  4. Deploy > Manage deployments > pencil > Version: "New version" > Deploy.
//     Execute as = Me, Who has access = Anyone. Use the /exec URL.
 
// Must equal the key the local client sends (field "k"). Use a long random string and put the same value
// in the client.
const AUTH_KEY = "";
 
// Full URL of your Cloudflare Worker, including https://  e.g. "https://my-app.my-name.workers.dev"
const WORKER_URL = "";
 
// Optional: must equal ACCESS_KEY on the Worker. Leave "" if the Worker does not use ACCESS_KEY.
const WORKER_KEY = "";
 
const VERSION = "4.2";
 
const SKIP_HEADERS = {
  host: 1, connection: 1, "content-length": 1, "accept-encoding": 1,
  "transfer-encoding": 1,
};
 
// Methods that may be sent twice without side effects.
const REPEATABLE_METHODS = { GET: 1, HEAD: 1, OPTIONS: 1 };
 
function doPost(e) {
  try {
    if (!e || !e.postData || !e.postData.contents) return _json({ e: "empty request" });
 
    var req = JSON.parse(e.postData.contents);
    if (!AUTH_KEY || !req || req.k !== AUTH_KEY) return _json({ e: "unauthorized; configure a non-empty AUTH_KEY" });
 
    var cfgError = _checkConfig();
    if (cfgError) return _json({ e: cfgError });

    if (req.a === "worker-health") return _workerHealth(req);
 
    if (Array.isArray(req.q)) return _doBatch(req.q);
    return _doSingle(req);
 
  } catch (err) {
    return _json({ e: String(err) });
  }
}

// Test the Worker independently instead of asking it to fetch itself. The
// client still contacts only Apps Script; this fetch runs on Google's server.
function _workerHealth(req) {
  var endpoint = String(req.workerURL || WORKER_URL).trim();
  if (!_isHTTPSWorkerURL(endpoint)) return _json({ e: "Worker health URL must use HTTPS without credentials" });
  var options = _fetchOptions({ u: "https://medofront.internal/health", m: "GET", h: {}, r: false });
  var key = Object.prototype.hasOwnProperty.call(req, "workerKey") ? String(req.workerKey || "") : WORKER_KEY;
  options.headers = key ? { "x-access-key": key } : {};
  options.followRedirects = false;
  return _json(_parseWorkerResponse(UrlFetchApp.fetch(endpoint, options)));
}
 
function _isHTTPSWorkerURL(value) {
  return typeof value === "string" && /^https:\/\/[^\s\/?#@\\]+(?:[\/?#][^\s\\]*)?$/i.test(value);
}

function _checkConfig() {
  if (!_isHTTPSWorkerURL(WORKER_URL) ||
      WORKER_URL.indexOf("your.workers.dev") !== -1) {
    return "WORKER_URL is not configured in Code.gs (use the full HTTPS address of your worker without credentials)";
  }
  return null;
}
 
function _isValidItem(item) {
  return !!item && typeof item === "object" && typeof item.u === "string" && /^https?:\/\//i.test(item.u);
}
 
function _doSingle(req) {
  if (!_isValidItem(req)) return _json({ e: "bad url" });
 
  try {
    var resp = UrlFetchApp.fetch(WORKER_URL, _fetchOptions(_buildWorkerPayload(req)));
    return _json(_parseWorkerResponse(resp));
  } catch (err) {
    return _json({ e: String(err) });
  }
}
 
function _doBatch(items) {
  var results = new Array(items.length);
  var jobs = [];   // { index: position in items, payload: object for the worker }
 
  for (var i = 0; i < items.length; i++) {
    if (!_isValidItem(items[i])) {
      results[i] = { e: "bad url" };
      continue;
    }
    jobs.push({ index: i, payload: _buildWorkerPayload(items[i]) });
  }
 
  if (jobs.length > 0) {
    var responses = null;
    var batchError = "";
 
    // fetchAll() throws for the WHOLE batch if any single request fails at network level.
    // Try the parallel path first; if it throws, repeat only requests that are safe to send twice.
    try {
      var requests = jobs.map(function (job) {
        var o = _fetchOptions(job.payload);
        o.url = WORKER_URL;
        return o;
      });
      responses = UrlFetchApp.fetchAll(requests);
    } catch (batchErr) {
      responses = null;
      batchError = String(batchErr);
    }
 
    for (var j = 0; j < jobs.length; j++) {
      var method = jobs[j].payload.m;
      var out;
      try {
        if (responses) {
          out = _parseWorkerResponse(responses[j]);
        } else if (!jobs[j].payload.a && REPEATABLE_METHODS[method] === 1) {
          out = _parseWorkerResponse(UrlFetchApp.fetch(WORKER_URL, _fetchOptions(jobs[j].payload)));
        } else {
          // It may already have reached the site: resending could submit a form or order twice.
          out = { e: "batch fetch failed, " + (jobs[j].payload.a || method) + " not resent (it may already have been delivered): " + batchError };
        }
      } catch (itemErr) {
        out = { e: String(itemErr) };
      }
      results[jobs[j].index] = out;
    }
  }
 
  return _json({ q: results });
}
 
function _fetchOptions(payload) {
  var opts = {
    method: "post",
    contentType: "application/json",
    payload: JSON.stringify(payload),
    muteHttpExceptions: true,
    // A redirect from the relay endpoint must not forward its shared key to
    // another hostname. Destination redirects are handled inside envelopes.
    followRedirects: false
  };
  if (WORKER_KEY) opts.headers = { "x-access-key": WORKER_KEY };
  return opts;
}
 
// Title of an HTML page, or its text with tags removed, cut to 300 characters.
function _snippet(text) {
  var title = String(text).match(/<title[^>]*>([^<]*)<\/title>/i);
  var s = title ? title[1] : String(text).replace(/<[^>]*>/g, " ").replace(/\s+/g, " ");
  return s.substring(0, 300).trim();
}
 
// Turns the worker's HTTP response into an object. If the worker (or Cloudflare itself, e.g.
// "Error 1101 Worker threw exception") returned something other than the app's own JSON,
// the client gets the HTTP status and the page title instead of a confusing parse error.
function _parseWorkerResponse(resp) {
  var status = resp.getResponseCode();
  var text = resp.getContentText();
  try {
    var obj = JSON.parse(text);
    // Accept only the response envelope: {s, h, b} on success, {e} on failure.
    if (obj && (typeof obj.s === "number" || typeof obj.e === "string")) return obj;
  } catch (err) { /* fall through */ }
 
  return { e: "invalid reply from worker (HTTP " + status + "): " + _snippet(text) };
}
 
function _buildWorkerPayload(req) {
  var headers = {};
 
  // Lower-case every header name so differently-cased duplicates can never both survive.
  if (req.h && typeof req.h === "object") {
    for (var k in req.h) {
      if (Object.prototype.hasOwnProperty.call(req.h, k)) {
        var lowerKey = k.toLowerCase();
        if (!SKIP_HEADERS[lowerKey] && lowerKey.indexOf("prox") !== 0) headers[lowerKey] = req.h[k];
      }
    }
  }
 
  // The local client rebuilds response bodies from bytes; ask for identity encoding.
  headers["accept-encoding"] = "identity";
 
  return {
    u: req.u,
    m: String(req.m || "GET").toUpperCase(),
    h: headers,
    b: req.b || null,
    ct: req.ct || null,
    r: req.r !== false,
    a: req.a || null,
    sid: req.sid || null,
    ack: req.ack || 0,
    seq: req.seq || 0,
    data: req.data || null,
    type: req.type || null
  };
}
 
function doGet(e) {
  var html = [
    '<!DOCTYPE html><html lang="en"><head><meta charset="UTF-8">',
    '<style>',
    ':root{--bg:#f5f7fb;--card:#fff;--text:#1e293b;--muted:#64748b;--line:#e2e8f0;--ok:#16a34a;--okbg:#dcfce7;--accent:#2563eb}',
    '@media (prefers-color-scheme:dark){:root{--bg:#0b1120;--card:#111a2e;--text:#e2e8f0;--muted:#94a3b8;--line:#1e293b;--ok:#4ade80;--okbg:rgba(74,222,128,.12);--accent:#60a5fa}}',
    '*{margin:0;padding:0;box-sizing:border-box}',
    'body{font-family:Arial,Helvetica,sans-serif;background:var(--bg);color:var(--text);line-height:1.6}',
    '.wrap{max-width:760px;margin:0 auto;padding:0 20px}',
    'header{background:var(--card);border-bottom:1px solid var(--line)}',
    'header .wrap{display:flex;align-items:center;justify-content:space-between;height:56px}',
    '.brand{display:flex;align-items:center;gap:10px;font-weight:700}',
    '.logo{width:24px;height:24px;border-radius:7px;background:linear-gradient(135deg,#2563eb,#22c55e)}',
    'nav a{margin-left:16px;font-size:14px;color:var(--muted);text-decoration:none}',
    '.hero{text-align:center;padding:48px 0 28px}',
    '.pill{display:inline-block;padding:6px 14px;border-radius:999px;background:var(--okbg);color:var(--ok);font-size:13px;font-weight:700}',
    'h1{font-size:30px;margin:16px 0 8px}',
    '.sub{color:var(--muted);font-size:15px}',
    'h2{font-size:17px;margin:28px 0 12px}',
    '.card{background:var(--card);border:1px solid var(--line);border-radius:12px}',
    '.row{display:flex;justify-content:space-between;align-items:center;padding:13px 18px;border-bottom:1px solid var(--line);font-size:15px}',
    '.row:last-child{border-bottom:0}',
    '.ok{color:var(--ok);font-weight:700;font-size:14px}',
    '.grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(150px,1fr));gap:12px}',
    '.tile{padding:16px}.k{font-size:11px;text-transform:uppercase;letter-spacing:.6px;color:var(--muted)}.v{font-size:16px;font-weight:700;margin-top:4px}',
    'details{padding:13px 18px;border-bottom:1px solid var(--line)}details:last-child{border-bottom:0}',
    'summary{cursor:pointer;font-weight:700;font-size:15px}details p{margin-top:8px;font-size:14px;color:var(--muted)}',
    'footer{margin-top:40px;padding:22px 0;border-top:1px solid var(--line);text-align:center;color:var(--muted);font-size:13px}',
    '</style></head><body>',
    '<header><div class="wrap"><div class="brand"><span class="logo"></span>Status</div>',
    '<nav><a href="#c">Components</a><a href="#f">FAQ</a></nav></div></header>',
    '<main class="wrap">',
    '<div class="hero"><span class="pill">All systems operational</span><h1>Service Status</h1>',
    '<p class="sub">This service is running normally. Last checked: <span id="t">just now</span></p></div>',
    '<h2 id="c">Components</h2><div class="card">',
    '<div class="row"><span>API</span><span class="ok">Operational</span></div>',
    '<div class="row"><span>Storage</span><span class="ok">Operational</span></div>',
    '<div class="row"><span>Scheduler</span><span class="ok">Operational</span></div>',
    '<div class="row"><span>Notifications</span><span class="ok">Operational</span></div></div>',
    '<h2>Details</h2><div class="grid">',
    '<div class="card tile"><div class="k">Status</div><div class="v">Online</div></div>',
    '<div class="card tile"><div class="k">Protocol</div><div class="v">HTTPS</div></div>',
    '<div class="card tile"><div class="k">Format</div><div class="v">JSON</div></div>',
    '<div class="card tile"><div class="k">Version</div><div class="v">' + VERSION + '</div></div></div>',
    '<h2 id="f">FAQ</h2><div class="card">',
    '<details><summary>What is this page?</summary><p>It reports whether the service is reachable and responding normally.</p></details>',
    '<details><summary>How do I check availability?</summary><p>Reload this page. A normal load means the service is up.</p></details>',
    '<details><summary>Who do I contact about problems?</summary><p>Please contact the administrator of this deployment.</p></details></div>',
    '</main><footer>&copy; 2026 &middot; Service status page</footer>',
    '<script>try{document.getElementById("t").textContent=new Date().toLocaleString();}catch(e){}</script>',
    '</body></html>'
  ].join("");
  return HtmlService.createHtmlOutput(html)
    .setTitle("Service Status")
    .addMetaTag("viewport", "width=device-width, initial-scale=1");
}
 
function _json(obj) {
  return ContentService
    .createTextOutput(JSON.stringify(obj))
    .setMimeType(ContentService.MimeType.JSON);
}
 
// Run this once from the editor (select selfTest, press Run). The first run shows the permission prompt;
// accept it. Then open View > Logs (or Execution log) to read the result.
function selfTest() {
  var cfgError = _checkConfig();
  if (cfgError) {
    Logger.log("CONFIG PROBLEM: " + cfgError);
    return "CONFIG PROBLEM: " + cfgError;
  }
  var lines = [];
  try {
    var page = UrlFetchApp.fetch(WORKER_URL, { muteHttpExceptions: true, followRedirects: true });
    var html = page.getContentText();
    var ver = html.match(/svc v([0-9.]+)/);
    lines.push("Worker page: HTTP " + page.getResponseCode() +
      (ver ? ", svc v" + ver[1] : ", NOT the expected page: " + _snippet(html)));
  } catch (err) {
    lines.push("Worker page failed: " + err);
  }
  try {
    var r = UrlFetchApp.fetch(WORKER_URL, _fetchOptions(
      _buildWorkerPayload({ u: "https://www.gstatic.com/generate_204", m: "GET" })));
    var out = _parseWorkerResponse(r);
    lines.push("Worker fetch test: " + (typeof out.s === "number"
      ? "OK, target answered HTTP " + out.s
      : "FAILED: " + out.e));
  } catch (err) {
    lines.push("Worker fetch test failed: " + err);
  }
  var report = lines.join("\n");
  Logger.log(report);
  return report;
}
