// @ts-nocheck
import { DurableObject } from "cloudflare:workers";
// ^ This file is plain JavaScript. The line above only stops the dashboard editor's TypeScript checker from
//   underlining newer runtime APIs it may not know about; it has no effect when the Worker runs.
// Cloudflare Worker Endpoint (v4.3)
//
// Request  (POST, JSON): { u: url, m: method, h: {headers}, b: base64Body|null, ct: contentType|null, r: followRedirects }
// Response (JSON)      : { s: status, h: {headers}, b: base64Body }   or   { e: "error text" }
//
// Everything below the CONFIG block is code; you normally only edit the CONFIG block.
// Each setting can also be given as a Worker variable with the same name
// (Dashboard -> Worker -> Settings -> Variables and Secrets); the variable wins over the value here.

// ============================== CONFIG ==============================

// Optional. Your worker address ("my-app.me.workers.dev" or the full https:// URL).
// The worker always blocks fetching its own hostname, with or without this.
const WORKER_URL = "";

// Optional shared secret. When set, every POST must carry the header "x-access-key" with this value
// (put the same value in WORKER_KEY inside code.gs). Leave "" to disable.
const ACCESS_KEY = "";

// Largest upstream response body that will be returned (measured AFTER decompression).
// 16 MiB lets big web assets through (YouTube's player script exceeded the old 4 MiB limit) while staying inside the Worker's
// 128 MB memory (body + base64 text + JSON copy) and Apps Script's ~50 MB fetch limit.
// If Cloudflare reports "Exceeded CPU limit" (error 1102) on the free plan, lower it or use a paid plan.
// As a Worker variable write plain digits: 16777216. Bigger files must be fetched in Range chunks.
const MAX_RESPONSE_BYTES = 16 * 1024 * 1024;

// Timeout for the fetch to the target site (including reading its body).
const FETCH_TIMEOUT_MS = 30000;

// Several Set-Cookie headers cannot share one JSON key as separate values. By default they are
// joined with ", " (the standard way to combine headers) so every value in "h" stays a string.
// Set to true ONLY if your Go client accepts an array for "set-cookie".
const SET_COOKIE_AS_ARRAY = true;

// Keep false for a browser client: 3xx replies go back to the browser, which then keeps their cookies
// and knows the new URL. When true, requests with "r" not false are followed inside the Worker, except
// those carrying Cookie or Authorization.
const FOLLOW_REDIRECTS = false;

// Optional second hop (see callUpstream). Variables only:
//   UPSTREAM_URL (https only), UPSTREAM_AUTH_KEY (required with it),
//   UPSTREAM_FAIL_MODE = "closed" (default) | "open" (fall back to a direct fetch),
//   UPSTREAM_TIMEOUT_MS (default 25000)
const DEFAULT_UPSTREAM_TIMEOUT_MS = 25000;

const APP_VERSION = "4.3";
const MAX_QUEUED_SOCKET_MESSAGES = 1024;

// ============================== CODE ==============================

// Request headers that are never sent to the target site.
const REQUEST_DROP_HEADERS = new Set([
    // hop-by-hop, or set by the runtime itself
    "host", "connection", "keep-alive", "content-length", "transfer-encoding", "te", "trailer",
    "upgrade", "expect",
    // this app's own markers
    "x-hop-a", "x-hop-b", "x-access-key",
    // never reveal the client's address to the target site
    "x-real-ip", "via", "true-client-ip", "cf-connecting-ip"
]);

// Header families dropped by prefix (hop-by-hop and client-address headers).
function isDroppedRequestHeader(lower) {
    return REQUEST_DROP_HEADERS.has(lower) || /^(prox|forw|x-forw)/.test(lower);
}

// Response headers that are never passed back.
// content-length / content-encoding: the body is re-encoded inside the JSON envelope.
// alt-svc: would tell the browser to skip the local client and try HTTP/3 directly.
const RESPONSE_DROP_HEADERS = new Set([
    "connection", "keep-alive",
    "te", "trailer", "transfer-encoding", "upgrade",
    "content-length", "content-encoding", "alt-svc"
]);

const FORBIDDEN_METHODS = new Set(["CONNECT", "TRACE", "TRACK"]);
const IDEMPOTENT_METHODS = new Set(["GET", "HEAD", "OPTIONS"]);

const TEXT_ENCODER = new TextEncoder();
const B64_ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
const B64_TABLE = new Uint8Array(64);
for (let i = 0; i < 64; i++) B64_TABLE[i] = B64_ALPHABET.charCodeAt(i);

class AppError extends Error {
    constructor(message, status) {
        super(message);
        this.name = "AppError";
        this.status = status || 500;
    }
}

export default {
    async fetch(request, env) {
        try {
            return await handleRequest(request, env || {});
        } catch (caught) {
            const err = /** @type {any} */ (caught);
            // Nothing may escape this handler: an uncaught exception is what Cloudflare shows as error 1101.
            try {
                if (!(err instanceof AppError)) console.error("request failure:", (err && err.stack) || String(err));
            } catch (_) { }
            if (err && err.name === "AbortError") {
                return json({ e: "upstream timeout" }, 504);
            }
            // An AppError already carries a clean message; String(err) would prefix it with "AppError: ".
            const message = err instanceof AppError ? err.message : String(err);
            return json({ e: message }, (err && err.status) || 500);
        }
    }
};

async function handleRequest(request, env) {
    if (request.headers.get("x-hop-a") === "1" || request.headers.get("x-hop-b") === "1") {
        return json({ e: "loop detected" }, 508);
    }

    const actualHost = new URL(request.url).hostname;
    const workerUrl = env.WORKER_URL || WORKER_URL;

    if (request.method === "GET" || request.method === "HEAD") {
        return new Response(request.method === "HEAD" ? null : getHTML(actualHost, workerUrl), {
            status: 200,
            headers: { "content-type": "text/html; charset=utf-8" }
        });
    }

    if (request.method !== "POST") {
        return json({ e: "Method not allowed." }, 405);
    }

    const accessKey = env.ACCESS_KEY || ACCESS_KEY;
    if (accessKey && !safeEqual(request.headers.get("x-access-key") || "", accessKey)) {
        return json({ e: "unauthorized" }, 401);
    }

    let req;
    try {
        const bytes = request.body ? await readCapped(request.body, 48 * 1024 * 1024) : new Uint8Array();
        req = JSON.parse(new TextDecoder().decode(bytes));
    } catch (_) {
        return json({ e: "invalid json" }, 400);
    }
    if (!req || typeof req !== "object" || !req.u) {
        return json({ e: "missing url" }, 400);
    }

    let targetUrl;
    try {
        targetUrl = new URL(String(req.u));
    } catch (_) {
        return json({ e: "bad url" }, 400);
    }
    if (targetUrl.protocol !== "http:" && targetUrl.protocol !== "https:") {
        return json({ e: "bad url" }, 400);
    }

    // Never fetch ourselves (real hostname of this request, plus WORKER_URL when it is configured).
    const selfHosts = getSelfHosts(actualHost, workerUrl);
    if (isSelfHost(targetUrl.hostname, selfHosts)) {
        return json({ e: "self-fetch blocked" }, 400);
    }

    if (targetUrl.hostname === "medofront.internal" && targetUrl.pathname === "/health") {
        return envelopeResponse(200, { "content-type": "application/json" }, TEXT_ENCODER.encode(JSON.stringify({
            service: "medofront-worker", version: APP_VERSION, host: actualHost,
            websocket: !!env.WS_SESSIONS, rangeRequests: true, cookieArrays: true,
            message: env.WS_SESSIONS ? "HTTP and WebSocket polling available" : "Bind WS_SESSIONS to RelaySocket for WebSockets"
        })));
    }
    if (req.a && String(req.a).startsWith("ws-")) {
        if (!env.WS_SESSIONS) return json({ e: "WebSocket tunnel requires the updated Worker and WS_SESSIONS Durable Object binding. See SETUP.md." }, 501);
        const action = String(req.a);
        if (!["ws-open", "ws-send", "ws-poll", "ws-close"].includes(action)) return json({ e: "bad WebSocket action" }, 400);
        const session = action === "ws-open" ? crypto.randomUUID() : String(req.sid || "");
        if (!/^[a-f0-9-]{36}$/.test(session)) return json({ e: "invalid WebSocket session" }, 400);
        const stub = env.WS_SESSIONS.getByName(session);
        const result = await stub.command({ ...req, sid: session });
        return envelopeResponse(200, { "content-type": "application/json" }, TEXT_ENCODER.encode(JSON.stringify({ ...result, sid: session })));
    }

    const method = String(req.m || "GET").toUpperCase();
    if (!/^[A-Z][A-Z0-9-]{0,19}$/.test(method) || FORBIDDEN_METHODS.has(method)) {
        return json({ e: "bad method" }, 400);
    }

    const maxBytes = parsePositiveInt(env.MAX_RESPONSE_BYTES, MAX_RESPONSE_BYTES, "MAX_RESPONSE_BYTES");

    const headers = buildRequestHeaders(req.h);
    // Never follow with credentials: fetch() would re-send them to whatever site the redirect names.
    const follow = req.r !== false &&
        isEnabled(env.FOLLOW_REDIRECTS, FOLLOW_REDIRECTS) &&
        !headers.has("cookie") && !headers.has("authorization");
    // Keep byte ranges uncompressed where possible.
    headers.set("accept-encoding", "identity");
    // "ct" is sent by code.gs; apply it when the request carries no content-type header.
    if (req.ct && !headers.has("content-type")) {
        headers.set("content-type", String(req.ct));
    }

    let bodyBytes = null;
    if (req.b && method !== "GET" && method !== "HEAD") {
        try {
            bodyBytes = base64ToBytes(String(req.b));
        } catch (_) {
            return json({ e: "bad base64 body" }, 400);
        }
    }

    const upstreamUrl = env.UPSTREAM_URL || "";
    if (upstreamUrl) {
        const upstreamResp = await callUpstream({
            u: targetUrl.toString(),
            m: method,
            h: headersToObject(headers),
            b: bodyBytes ? String(req.b) : null,
            ct: req.ct || null,
            r: follow
        }, env, upstreamUrl, selfHosts, maxBytes);
        if (upstreamResp) return upstreamResp;
        // fall through to the direct fetch only when fail-mode is "open"
    }

    return directFetch(targetUrl, method, headers, bodyBytes, follow, env, maxBytes);
}

async function directFetch(targetUrl, method, headers, bodyBytes, follow, env, maxBytes) {
    // Loop marker: if the target redirects back to this worker, the request arrives with this
    // header and is rejected by the check at the top of handleRequest().
    headers.set("x-hop-a", "1");

    const timeoutMs = parsePositiveInt(env.FETCH_TIMEOUT_MS, FETCH_TIMEOUT_MS, "FETCH_TIMEOUT_MS");
    // A GET/HEAD/OPTIONS that dies with a network error is retried once; anything else never is.
    const attempts = IDEMPOTENT_METHODS.has(method) ? 2 : 1;

    for (let attempt = 1; ; attempt++) {
        const controller = new AbortController();
        const timer = setTimeout(() => controller.abort(), timeoutMs);

        try {
            /** @type {any} */
            const fetchOptions = {
                method,
                headers,
                redirect: follow ? "follow" : "manual",
                signal: controller.signal
            };
            if (bodyBytes) fetchOptions.body = bodyBytes;

            const resp = await fetch(targetUrl.toString(), fetchOptions);
            const { bytes, encoding } = await readResponseBody(resp, maxBytes);
            const replyHeaders = buildResponseHeaders(resp, method === "HEAD", env);
            if (encoding) replyHeaders["content-encoding"] = encoding;
            return envelopeResponse(resp.status, replyHeaders, bytes);
        } catch (err) {
            if (controller.signal.aborted) throw new AppError("upstream timeout", 504);
            if (attempt >= attempts || err instanceof AppError) throw err;
            console.warn("network error, retrying once:", String((err && err.message) || err));
        } finally {
            clearTimeout(timer);
        }
    }
}

function buildRequestHeaders(input) {
    const headers = new Headers();
    if (input && typeof input === "object") {
        const nominated = new Set();
        for (const [key, value] of Object.entries(input)) {
            if (key.toLowerCase() === "connection") {
                for (const name of connectionHeaderNames(value)) nominated.add(name);
            }
        }
        for (const [key, value] of Object.entries(input)) {
            const lower = key.toLowerCase();
            if (isDroppedRequestHeader(lower) || nominated.has(lower)) continue;
            if (value === null || value === undefined) continue;
            try {
                headers.set(key, Array.isArray(value) ? value.join(lower === "cookie" ? "; " : ", ") : String(value));
            } catch (_) {
                // skip a header with an invalid name/value instead of failing the whole request
            }
        }
    }
    return headers;
}

function connectionHeaderNames(value) {
    const text = Array.isArray(value) ? value.join(",") : String(value || "");
    return text.split(",").map(name => name.trim().toLowerCase()).filter(Boolean);
}

// Plain {name: value} copy of a Headers object (forEach exists in every runtime/type library).
function headersToObject(headers) {
    const out = {};
    headers.forEach((value, key) => { out[key] = value; });
    return out;
}

function buildResponseHeaders(resp, keepContentLength, env) {
    const out = {};
    const cookiesFromEach = [];
    const nominated = new Set(connectionHeaderNames(resp.headers.get("connection")));

    resp.headers.forEach((v, k) => {
        const lower = k.toLowerCase();
        if (nominated.has(lower)) return;
        if (lower === "set-cookie") {
            cookiesFromEach.push(v);
            return;
        }
        // For HEAD there is no body to re-measure, so the real size is worth keeping.
        if (lower === "content-length" && keepContentLength) {
            out[lower] = v;
            return;
        }
        if (RESPONSE_DROP_HEADERS.has(lower) || lower.indexOf("prox") === 0) return;
        out[lower] = v;
    });

    // Assigning "out[lower] = v" for each Set-Cookie would keep only the LAST cookie. Keep all.
    const headerApi = /** @type {any} */ (resp.headers);
    const cookies = typeof headerApi.getSetCookie === "function"
        ? headerApi.getSetCookie()
        : cookiesFromEach;
    if (cookies.length && !nominated.has("set-cookie")) {
        const asArray = isEnabled(env.SET_COOKIE_AS_ARRAY, SET_COOKIE_AS_ARRAY);
        out["set-cookie"] = asArray ? cookies : cookies.join(", ");
    }

    return out;
}

function tooLargeError(maxBytes) {
    return new AppError(
        "response too large (limit " + maxBytes + " bytes). Request it in smaller Range chunks, " +
        "or raise MAX_RESPONSE_BYTES if you are on a paid Workers plan",
        502
    );
}

// Reads at most maxBytes from a stream. Throws (and cancels the stream) when the limit is exceeded,
// so one huge download can no longer exhaust the Worker's memory or CPU.
async function readCapped(stream, maxBytes) {
    const reader = stream.getReader();
    const chunks = [];
    let total = 0;

    try {
        for (; ;) {
            const { done, value } = await reader.read();
            if (done) break;
            total += value.byteLength;
            if (total > maxBytes) {
                try { await reader.cancel(); } catch (_) { }
                throw tooLargeError(maxBytes);
            }
            chunks.push(value);
        }
    } finally {
        try { reader.releaseLock(); } catch (_) { }
    }

    if (chunks.length === 1) return chunks[0];

    const out = new Uint8Array(total);
    let offset = 0;
    for (const chunk of chunks) {
        out.set(chunk, offset);
        offset += chunk.byteLength;
    }
    return out;
}

// Reads the body and decodes what is still compressed. Returns { bytes, encoding }, where "encoding" is
// the Content-Encoding that still applies to the bytes ("" = plain).
async function readResponseBody(resp, maxBytes) {
    if (!resp.body) return { bytes: new Uint8Array(0), encoding: "" };

    const label = (resp.headers.get("content-encoding") || "").trim();
    const layers = label.toLowerCase()
        .split(",")
        .map(value => value.trim())
        .filter(value => value && value !== "identity");

    // Cheap early reject when the size is known up front and the body is not compressed.
    if (!layers.length) {
        const declared = Number(resp.headers.get("content-length"));
        if (declared > maxBytes) {
            try { await resp.body.cancel(); } catch (_) { }
            throw tooLargeError(maxBytes);
        }
    }

    let bytes = await readCapped(resp.body, maxBytes);

    // The Workers runtime decodes exactly these labels itself (single value, case-sensitive) and leaves
    // the header in place. Decoding again would corrupt e.g. a real .gz download.
    if (label === "gzip" || (label === "br" && runtimeDecodesBrotli())) {
        return { bytes, encoding: "" };
    }

    // Anything else is still encoded: remove the layers we can, last applied first.
    while (layers.length) {
        const decoded = await decodeLayer(bytes, layers[layers.length - 1], maxBytes);
        if (decoded === null) break; // pass it on untouched, with the header, for the browser to decode
        bytes = decoded;
        layers.pop();
    }

    return { bytes, encoding: layers.join(", ") };
}

// Removes one encoding layer. Returns null if that is not possible here (unknown encoding or bad data).
async function decodeLayer(bytes, encoding, maxBytes) {
    if (!bytes.length) return bytes;

    /** @type {any} */
    let format;
    if (encoding === "gzip" || encoding === "x-gzip") {
        if (bytes[0] !== 0x1f || bytes[1] !== 0x8b) return bytes; // mislabelled: already plain
        format = "gzip";
    } else if (encoding === "deflate") {
        // "deflate" is sent both with and without the zlib wrapper.
        format = hasZlibHeader(bytes) ? "deflate" : "deflate-raw";
    } else {
        return null;
    }

    try {
        const stream = new Response(bytes).body.pipeThrough(new DecompressionStream(format));
        return await readCapped(stream, maxBytes);
    } catch (err) {
        if (err instanceof AppError) throw err; // over the size limit
        return null;
    }
}

// zlib wrapper: CMF low nibble is 8 and (CMF*256 + FLG) % 31 === 0
function hasZlibHeader(bytes) {
    return bytes.length >= 2 && (bytes[0] & 0x0f) === 8 && ((bytes[0] << 8) | bytes[1]) % 31 === 0;
}

// The runtime decodes br only with the brotli_content_encoding flag (default from compatibility date 2024-04-29).
function runtimeDecodesBrotli() {
    const cf = /** @type {any} */ (globalThis).Cloudflare;
    const flags = cf && cf.compatibilityFlags;
    return !flags || flags.brotli_content_encoding !== false;
}

// Builds the {"s":..,"h":{..},"b":".."} reply without JSON.stringify-ing the big base64 string
// (stringify scans every character for escapes, roughly 5 ms per MB). base64 never needs escaping.
function envelopeResponse(status, headers, bytes) {
    const prefix = '{"s":' + status + ',"h":' + JSON.stringify(headers) + ',"b":"';
    const init = { status: 200, headers: { "content-type": "application/json" } };

    const native = nativeBase64(bytes);
    if (native !== null) {
        return new Response(prefix + native + '"}', init);
    }

    // No native encoder in this runtime: write the base64 characters straight into the final bytes.
    const head = TEXT_ENCODER.encode(prefix);
    const out = new Uint8Array(head.length + Math.ceil(bytes.length / 3) * 4 + 2);
    out.set(head, 0);
    let pos = base64Into(bytes, out, head.length);
    out[pos++] = 0x22; // "
    out[pos] = 0x7d;   // }
    return new Response(out, init);
}

// Native base64: Uint8Array.prototype.toBase64 (new V8), or Buffer when the nodejs_compat flag is on.
// Returns null when neither exists.
function nativeBase64(bytes) {
    if (typeof bytes.toBase64 === "function") {
        return bytes.toBase64();
    }
    const NodeBuffer = /** @type {any} */ (globalThis).Buffer;
    if (typeof NodeBuffer !== "undefined" && typeof NodeBuffer.from === "function") {
        return NodeBuffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength).toString("base64");
    }
    return null;
}

// Writes the base64 text of `bytes` as ASCII into `out` starting at `pos`; returns the new position.
function base64Into(bytes, out, pos) {
    const n = bytes.length;
    const full = n - (n % 3);
    let i = 0;

    for (; i < full; i += 3) {
        const v = (bytes[i] << 16) | (bytes[i + 1] << 8) | bytes[i + 2];
        out[pos++] = B64_TABLE[v >> 18];
        out[pos++] = B64_TABLE[(v >> 12) & 63];
        out[pos++] = B64_TABLE[(v >> 6) & 63];
        out[pos++] = B64_TABLE[v & 63];
    }

    const rest = n - i;
    if (rest === 1) {
        const v = bytes[i] << 16;
        out[pos++] = B64_TABLE[v >> 18];
        out[pos++] = B64_TABLE[(v >> 12) & 63];
        out[pos++] = 0x3d;
        out[pos++] = 0x3d;
    } else if (rest === 2) {
        const v = (bytes[i] << 16) | (bytes[i + 1] << 8);
        out[pos++] = B64_TABLE[v >> 18];
        out[pos++] = B64_TABLE[(v >> 12) & 63];
        out[pos++] = B64_TABLE[(v >> 6) & 63];
        out[pos++] = 0x3d;
    }

    return pos;
}

function base64ToBytes(b64) {
    const U8 = /** @type {any} */ (Uint8Array);
    if (typeof U8.fromBase64 === "function") {
        return U8.fromBase64(b64);
    }
    const binary = atob(b64);
    const out = new Uint8Array(binary.length);
    for (let i = 0; i < binary.length; i++) out[i] = binary.charCodeAt(i);
    return out;
}

// "https://a.b.workers.dev/path", "a.b.workers.dev:443", "A.B.workers.dev" -> "a.b.workers.dev"
function normalizeHost(value) {
    let h = String(value || "").trim().toLowerCase();
    if (!h) return "";
    h = h.replace(/^[a-z][a-z0-9+.-]*:\/\//, ""); // scheme
    h = h.split(/[\/?#]/)[0];                      // path / query / hash
    h = h.replace(/^.*@/, "");                     // user:pass@
    h = h.replace(/:\d+$/, "");                    // port
    return h.replace(/\.$/, "");
}

// The placeholder "Your-Cloudflare-worker-address" has no dot, so it counts as "not configured".
function isConfiguredHost(h) {
    return !!h && h.indexOf(".") > 0;
}

function getSelfHosts(actualHost, workerUrl) {
    const hosts = [];
    const actual = normalizeHost(actualHost);
    if (actual) hosts.push(actual);
    const configured = normalizeHost(workerUrl);
    if (isConfiguredHost(configured) && hosts.indexOf(configured) === -1) hosts.push(configured);
    return hosts;
}

function isSelfHost(hostname, selfHosts) {
    const host = normalizeHost(hostname);
    if (!host) return false;
    return selfHosts.some(h => host === h || host.endsWith("." + h));
}

// Variables arrive as text. Only plain digits are accepted: parseInt() reads "16 * 1024 * 1024" as 16
// and "30s" as 30.
function parsePositiveInt(value, fallback, name) {
    if (value === undefined || value === null || value === "") return fallback;
    const text = String(value).trim();
    const n = /^\d+$/.test(text) ? Number(text) : 0;
    if (n > 0) return n;
    console.warn("ignoring invalid number in variable " + name + ": " + text);
    return fallback;
}

function isEnabled(value, fallback) {
    if (value === undefined || value === null || value === "") return fallback;
    return value === true || /^(1|true|yes|on)$/i.test(String(value).trim());
}

// Compares two strings without stopping at the first difference.
function safeEqual(a, b) {
    a = String(a);
    b = String(b);
    let diff = a.length ^ b.length;
    const n = Math.max(a.length, b.length);
    for (let i = 0; i < n; i++) {
        diff |= (a.charCodeAt(i) || 0) ^ (b.charCodeAt(i) || 0);
    }
    return diff === 0;
}

async function callUpstream(payload, env, upstreamUrl, selfHosts, maxBytes) {
    const failMode = String(env.UPSTREAM_FAIL_MODE || "closed").toLowerCase();
    const timeoutMs = parsePositiveInt(env.UPSTREAM_TIMEOUT_MS, DEFAULT_UPSTREAM_TIMEOUT_MS, "UPSTREAM_TIMEOUT_MS");
    const authKey = env.UPSTREAM_AUTH_KEY || "";

    let parsed;
    try {
        parsed = new URL(upstreamUrl);
    } catch (_) {
        return upstreamFailure("invalid UPSTREAM_URL", failMode);
    }
    if (parsed.protocol !== "https:") {
        return upstreamFailure("UPSTREAM_URL must be https://", failMode);
    }
    if (isSelfHost(parsed.hostname, selfHosts)) {
        return upstreamFailure("self-call blocked", failMode);
    }
    if (!authKey) {
        return upstreamFailure("UPSTREAM_AUTH_KEY missing", failMode);
    }

    // Once sent, the upstream may already have executed the request: only repeatable methods
    // may then fall back to a direct fetch.
    const modeAfterSend = IDEMPOTENT_METHODS.has(payload.m) ? failMode : "closed";

    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), timeoutMs);

    try {
        const resp = await fetch(upstreamUrl, {
            method: "POST",
            headers: {
                "content-type": "application/json",
                "x-upstream-auth": authKey,
                // A real HTTP header, so the loop check at the top of handleRequest() can see it.
                "x-hop-b": "1"
            },
            body: JSON.stringify(payload),
            redirect: "manual", // a redirect must not carry x-upstream-auth to another address
            signal: controller.signal
        });

        if (!resp.ok) {
            try { if (resp.body) await resp.body.cancel(); } catch (_) { }
            return upstreamFailure("upstream status " + resp.status, modeAfterSend);
        }

        // Pass the JSON through without parsing - saves CPU and memory.
        const bytes = resp.body
            ? await readCapped(resp.body, Math.ceil(maxBytes * 1.4) + 65536)
            : new Uint8Array(0);
        return new Response(bytes, {
            status: 200,
            headers: { "content-type": "application/json" }
        });
    } catch (err) {
        return upstreamFailure(String((err && err.message) || err), modeAfterSend);
    } finally {
        clearTimeout(timer);
    }
}

function upstreamFailure(reason, failMode) {
    if (failMode === "open") {
        console.warn("upstream call failed (falling back to direct):", reason);
        return null; // signals the caller to fall through to the direct fetch
    }
    return json({ e: "upstream call failed: " + reason }, 502);
}

function json(obj, status = 200) {
    return new Response(JSON.stringify(obj), {
        status,
        headers: {
            "content-type": "application/json"
        }
    });
}

function escapeHtml(value) {
    return String(value)
        .replace(/&/g, "&amp;")
        .replace(/</g, "&lt;")
        .replace(/>/g, "&gt;")
        .replace(/"/g, "&quot;")
        .replace(/'/g, "&#39;");
}

function getHTML(actualHost, workerUrl) {
    // Compare hostnames only (WORKER_URL may be a full URL); show the warning only
    // when WORKER_URL has really been configured.
    const expectedHost = normalizeHost(workerUrl);
    const actual = normalizeHost(actualHost);
    const hostMismatch = isConfiguredHost(expectedHost) && !!actual && actual !== expectedHost;
    return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>Service Status</title>
<!-- svc v${APP_VERSION} -->
<style>
  :root {
    --bg: #f5f7fb; --card: #ffffff; --text: #1e293b; --muted: #64748b; --line: #e2e8f0;
    --ok: #16a34a; --ok-bg: #dcfce7; --accent: #2563eb; --warn-bg: #fef2f2; --warn-line: #fecaca; --warn: #b91c1c;
  }
  @media (prefers-color-scheme: dark) {
    :root {
      --bg: #0b1120; --card: #111a2e; --text: #e2e8f0; --muted: #94a3b8; --line: #1e293b;
      --ok: #4ade80; --ok-bg: rgba(74, 222, 128, 0.12); --accent: #60a5fa; --warn-bg: rgba(239, 68, 68, 0.1);
      --warn-line: rgba(239, 68, 68, 0.35); --warn: #fca5a5;
    }
  }
  * { margin: 0; padding: 0; box-sizing: border-box; }
  html { scroll-behavior: smooth; }
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
         background: var(--bg); color: var(--text); line-height: 1.6; }
  a { color: var(--accent); text-decoration: none; }
  .wrap { max-width: 880px; margin: 0 auto; padding: 0 20px; }
  header { border-bottom: 1px solid var(--line); background: var(--card); }
  header .wrap { display: flex; align-items: center; justify-content: space-between; height: 60px; }
  .brand { display: flex; align-items: center; gap: 10px; font-weight: 700; }
  .logo { width: 26px; height: 26px; border-radius: 7px; background: linear-gradient(135deg, #2563eb, #22c55e); }
  nav a { margin-left: 18px; font-size: 14px; color: var(--muted); }
  nav a:hover { color: var(--accent); }
  .hero { text-align: center; padding: 56px 0 36px; }
  .pill { display: inline-flex; align-items: center; gap: 8px; padding: 6px 14px; border-radius: 999px;
          background: var(--ok-bg); color: var(--ok); font-size: 13px; font-weight: 600; }
  .dot { width: 8px; height: 8px; border-radius: 50%; background: var(--ok); animation: blink 2s ease-in-out infinite; }
  @keyframes blink { 0%, 100% { opacity: 1; } 50% { opacity: .35; } }
  h1 { font-size: 34px; margin: 18px 0 8px; letter-spacing: -0.5px; }
  .sub { color: var(--muted); font-size: 15px; }
  section { margin: 34px 0; }
  h2 { font-size: 18px; margin-bottom: 14px; }
  .card { background: var(--card); border: 1px solid var(--line); border-radius: 12px; }
  .row { display: flex; align-items: center; justify-content: space-between; padding: 14px 18px; border-bottom: 1px solid var(--line); }
  .row:last-child { border-bottom: 0; }
  .row small { display: block; color: var(--muted); font-size: 12px; }
  .ok { color: var(--ok); font-weight: 600; font-size: 14px; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 14px; }
  .tile { padding: 18px; }
  .tile .k { font-size: 11px; text-transform: uppercase; letter-spacing: .6px; color: var(--muted); }
  .tile .v { font-size: 17px; font-weight: 700; margin-top: 4px; }
  .feature h3 { font-size: 15px; margin-bottom: 6px; }
  .feature p { font-size: 14px; color: var(--muted); }
  details { padding: 14px 18px; border-bottom: 1px solid var(--line); }
  details:last-child { border-bottom: 0; }
  summary { cursor: pointer; font-weight: 600; font-size: 15px; }
  details p { margin-top: 8px; font-size: 14px; color: var(--muted); }
  .alert { background: var(--warn-bg); border: 1px solid var(--warn-line); border-radius: 12px; padding: 14px 18px; margin-top: 8px; color: var(--warn); font-size: 13px; word-break: break-all; }
  .alert strong { display: block; margin-bottom: 4px; }
  footer { border-top: 1px solid var(--line); margin-top: 48px; padding: 24px 0; text-align: center; color: var(--muted); font-size: 13px; }
</style>
</head>
<body>
  <header>
    <div class="wrap">
      <div class="brand"><span class="logo"></span>Status</div>
      <nav><a href="#components">Components</a><a href="#about">About</a><a href="#faq">FAQ</a></nav>
    </div>
  </header>

  <main class="wrap">
    <div class="hero">
      <span class="pill"><span class="dot"></span>All systems operational</span>
      <h1>Service Status</h1>
      <p class="sub">This service is running normally. Last checked: <span id="checked">just now</span></p>
    </div>
    ${hostMismatch ? `
    <div class="alert">
      <strong>Configuration warning</strong>
      Hostname mismatch detected.<br>
      Current: ${escapeHtml(actual)}<br>
      Expected: ${escapeHtml(expectedHost)}
    </div>` : ''}

    <section id="components">
      <h2>Components</h2>
      <div class="card">
        <div class="row"><div>API<small>Request handling</small></div><span class="ok">Operational</span></div>
        <div class="row"><div>Storage<small>Data access</small></div><span class="ok">Operational</span></div>
        <div class="row"><div>Scheduler<small>Background jobs</small></div><span class="ok">Operational</span></div>
        <div class="row"><div>Notifications<small>Delivery queue</small></div><span class="ok">Operational</span></div>
      </div>
    </section>

    <section>
      <div class="grid">
        <div class="card tile"><div class="k">Status</div><div class="v">Online</div></div>
        <div class="card tile"><div class="k">Protocol</div><div class="v">HTTPS</div></div>
        <div class="card tile"><div class="k">Format</div><div class="v">JSON</div></div>
        <div class="card tile"><div class="k">Version</div><div class="v">${APP_VERSION}</div></div>
      </div>
    </section>

    <section id="about">
      <h2>About this service</h2>
      <div class="grid">
        <div class="card tile feature"><h3>Fast responses</h3><p>Requests are handled at the edge, close to where they are made.</p></div>
        <div class="card tile feature"><h3>Reliable delivery</h3><p>Failed calls are retried where it is safe to do so.</p></div>
        <div class="card tile feature"><h3>Simple integration</h3><p>A single JSON endpoint with a small, predictable response format.</p></div>
      </div>
    </section>

    <section id="faq">
      <h2>FAQ</h2>
      <div class="card">
        <details><summary>What is this page?</summary><p>It reports whether the service is reachable and responding normally.</p></details>
        <details><summary>How do I check availability?</summary><p>Reload this page. A normal load means the service is up.</p></details>
        <details><summary>Who do I contact about problems?</summary><p>Please contact the administrator of this deployment.</p></details>
      </div>
    </section>
  </main>

  <footer>&copy; 2026 &middot; Service status page</footer>
  <script>
    try { document.getElementById("checked").textContent = new Date().toLocaleString(); } catch (e) {}
  </script>
</body>
</html>`;
}

// One Durable Object per browser WebSocket. Incoming frames and acknowledgments
// are persisted in SQLite; no cross-request Worker global holds socket state.
// Apps Script carries bounded HTTP polling messages, never a WebSocket itself.
export class RelaySocket extends DurableObject {
    constructor(ctx, env) {
        super(ctx, env);
        this.socket = null;
        this.expired = false;
        this.waiters = new Set();
        this.ctx.storage.sql.exec("CREATE TABLE IF NOT EXISTS frames (seq INTEGER PRIMARY KEY AUTOINCREMENT, kind TEXT NOT NULL, data BLOB NOT NULL)");
        this.ctx.storage.sql.exec("CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT)");
    }
    getMeta(key, fallback = "") {
        const rows = this.ctx.storage.sql.exec("SELECT value FROM meta WHERE key=?", key).toArray();
        return rows.length ? rows[0].value : fallback;
    }
    setMeta(key, value) {
        this.ctx.storage.sql.exec("INSERT OR REPLACE INTO meta(key,value) VALUES (?,?)", key, String(value));
    }
    wake() { for (const resolve of this.waiters) resolve(); this.waiters.clear(); }
    markClosed(code = 1011) {
        // An upstream close/error event may arrive after alarm() erased SQL.
        if (this.expired) return;
        this.setMeta("closed", code);
        this.wake();
    }
    async command(input) {
        if (this.expired) return { events: [], closed: true, code: 1000 };
        await this.ctx.storage.setAlarm(Date.now() + 120000);
        if (this.expired) return { events: [], closed: true, code: 1000 };
        switch (input.a) {
            case "ws-open": return this.open(input);
            case "ws-send": return this.send(input);
            case "ws-poll": return this.poll(input);
            case "ws-close":
                if (this.socket && this.socket.readyState === 1) this.socket.close(1000, "Client disconnected");
                this.markClosed(1000);
                this.ctx.storage.sql.exec("DELETE FROM frames");
                return { closed: true, code: 1000 };
            default: return { error: "unknown socket action" };
        }
    }
    async open(input) {
        if (this.getMeta("opened")) return { error: "session already opened" };
        const target = new URL(String(input.u));
        if (!["https:", "http:"].includes(target.protocol) || target.username || target.password) return { error: "invalid WebSocket destination" };
        const headers = buildRequestHeaders(input.h);
        headers.set("Upgrade", "websocket");
        headers.delete("sec-websocket-extensions");
        const controller = new AbortController();
        const timer = setTimeout(() => controller.abort(), 15000);
        let response;
        try { response = await fetch(target.toString(), { headers, redirect: "manual", signal: controller.signal }); }
        catch (error) { return { error: "upstream WebSocket handshake failed: " + error.message }; }
        finally { clearTimeout(timer); }
        if (response.status !== 101 || !response.webSocket) {
            if (response.body) await response.body.cancel();
            return { error: "upstream WebSocket refused the handshake (HTTP " + response.status + ")" };
        }
        const ws = response.webSocket;
        this.socket = ws;
        this.setMeta("opened", "1");
        this.setMeta("closed", "");
        ws.accept();
        ws.addEventListener("message", event => {
            try {
                if (this.expired) return;
                if (this.getMeta("closed")) return;
                const text = typeof event.data === "string";
                const bytes = text ? TEXT_ENCODER.encode(event.data) : new Uint8Array(event.data);
                // Bytes alone do not bound the queue: empty/small messages
                // still consume SQLite rows, CPU and Apps Script poll calls.
                const rows = this.ctx.storage.sql.exec("SELECT COUNT(*) AS count, COALESCE(SUM(length(data)),0) AS bytes FROM frames").toArray();
                if (Number(rows[0].count) >= MAX_QUEUED_SOCKET_MESSAGES || bytes.length > 1048576 || Number(rows[0].bytes) + bytes.length > 8388608) {
                    ws.close(1009, "Relay queue limit"); this.markClosed(1009); return;
                }
                this.ctx.storage.sql.exec("INSERT INTO frames(kind,data) VALUES (?,?)", text ? "text" : "binary", bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength));
                this.wake();
            } catch (_) { this.markClosed(1011); try { ws.close(1011, "Relay storage error"); } catch (_) {} }
        });
        ws.addEventListener("close", event => this.markClosed(event.code || 1000));
        ws.addEventListener("error", () => this.markClosed(1011));
        return { protocol: response.headers.get("sec-websocket-protocol") || "", events: [], closed: false };
    }
    send(input) {
        if (!this.socket || this.socket.readyState !== 1) return { error: "WebSocket session is closed; reconnect the browser socket", closed: true, code: 1012 };
        const sequence = Number(input.seq);
        const previous = Number(this.getMeta("sent", "0"));
        if (!Number.isSafeInteger(sequence) || sequence <= 0) return { error: "invalid message sequence" };
        if (sequence <= previous) return { sent: previous };
        if (sequence !== previous + 1) return { error: "out-of-order message sequence" };
        if (String(input.data || "").length > 1400000) return { error: "WebSocket message exceeds 1 MiB" };
        const bytes = base64ToBytes(String(input.data || ""));
        if (bytes.length > 1048576) return { error: "WebSocket message exceeds 1 MiB" };
        this.socket.send(input.type === "text" ? new TextDecoder("utf-8", { fatal: true }).decode(bytes) : bytes);
        this.setMeta("sent", sequence);
        return { sent: sequence };
    }
    readEvents(ack) {
        const rows = this.ctx.storage.sql.exec("SELECT seq,kind,data FROM frames WHERE seq>? ORDER BY seq LIMIT 32", ack).toArray();
        const events = []; let size = 0;
        for (const row of rows) {
            const bytes = new Uint8Array(row.data);
            if (events.length && size + bytes.length > 1048576) break;
            const out = new Uint8Array(Math.ceil(bytes.length / 3) * 4);
            base64Into(bytes, out, 0);
            events.push({ seq: row.seq, type: row.kind, data: new TextDecoder().decode(out) }); size += bytes.length;
        }
        return events;
    }
    async poll(input) {
        const ack = Number(input.ack || 0);
        if (!Number.isSafeInteger(ack) || ack < 0) return { error: "invalid acknowledgment" };
        this.ctx.storage.sql.exec("DELETE FROM frames WHERE seq<=?", ack);
        let events = this.readEvents(ack);
        if (!events.length && this.socket && this.socket.readyState === 1 && !this.getMeta("closed")) {
            let wake;
            const wait = new Promise(resolve => { wake = resolve; this.waiters.add(resolve); });
            const timer = setTimeout(() => wake(), 15000);
            await wait; clearTimeout(timer); this.waiters.delete(wake);
            if (this.expired) return { events: [], closed: true, code: 1000 };
            events = this.readEvents(ack);
        }
        const closed = this.getMeta("closed") || (!this.socket ? "1012" : "");
        // A single poll is bounded by both message count and bytes. Closing
        // now would make the client discard any later pages of queued frames.
        const lastDelivered = events.length ? events[events.length - 1].seq : ack;
        const remaining = this.ctx.storage.sql.exec("SELECT 1 FROM frames WHERE seq>? LIMIT 1", lastDelivered).toArray().length;
        return { events, closed: !!closed && !remaining, code: Number(closed || 1000) };
    }
    async alarm() {
        // deleteAll() also removes the SQLite tables. This instance and its
        // pending polls/socket callbacks may still run after that deletion.
        this.expired = true;
        if (this.socket && this.socket.readyState === 1) this.socket.close(1000, "Relay session expired");
        this.socket = null;
        this.wake();
        await this.ctx.storage.deleteAll();
    }
}
