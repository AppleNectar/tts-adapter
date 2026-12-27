// Cloudflare Workers + Durable Objects (WebSocket Hibernation) relay for tts-adapter.
// Zero runtime dependencies. Free Plan compatible via SQLite-backed Durable Objects.
//
// Security model:
// - E2EE v1 envelopes on POST /api/v1/speak pass through untouched (relay never decrypts).
// - Edge blocks unauthorized traffic before forwarding to home PC:
//   * Strict method + path allowlist
//   * 64 KiB streaming body size limit (413)
//   * Per-IP and global token-bucket rate limiting (429)
//   * Constant-time SHA-256 API key hash validation using hashes dynamically synced by tts-adapter (401)
// - Adapter connects outbound via WSS /_relay/connect with Bearer RELAY_TOKEN (fail-closed if unset).

export const PROTOCOL_VERSION = "1";
export const MAX_BODY_BYTES = 64 * 1024;
export const MAX_WS_MESSAGE_BYTES = 128 * 1024;
export const MAX_KEY_HASHES = 256;
export const MAX_INFLIGHT = 16;
export const REQUEST_TIMEOUT_MS = 15_000;
export const MIN_RELAY_TOKEN_LENGTH = 16;

const STORAGE_KEY_HASHES = "api_key_hashes";
const JOB_PATH_RE = /^\/api\/v1\/jobs\/([A-Za-z0-9._-]{1,64})$/;
const SHA256_HEX_RE = /^[0-9a-f]{64}$/;
const ALLOWED_REQ_HEADERS = ["authorization", "x-api-key", "content-type"];
const ALLOWED_RESP_HEADERS = ["content-type", "retry-after"];

const textEncoder = new TextEncoder();
const textDecoder = new TextDecoder("utf-8", { fatal: false });

export function jsonResponse(status, body, extraHeaders = {}) {
  return new Response(JSON.stringify(body), {
    status,
    headers: {
      "Content-Type": "application/json; charset=utf-8",
      "X-Content-Type-Options": "nosniff",
      "Cache-Control": "no-store",
      ...extraHeaders,
    },
  });
}

export async function sha256Bytes(input) {
  const buf = await crypto.subtle.digest("SHA-256", textEncoder.encode(input));
  return new Uint8Array(buf);
}

export async function sha256Hex(input) {
  const bytes = await sha256Bytes(input);
  let out = "";
  for (let i = 0; i < bytes.length; i++) {
    out += bytes[i].toString(16).padStart(2, "0");
  }
  return out;
}

export function constantTimeEqualBytes(a, b) {
  if (!(a instanceof Uint8Array) || !(b instanceof Uint8Array) || a.length !== b.length) {
    return false;
  }
  let diff = 0;
  for (let i = 0; i < a.length; i++) {
    diff |= a[i] ^ b[i];
  }
  return diff === 0;
}

export async function constantTimeEqualStrings(a, b) {
  const [da, db] = await Promise.all([sha256Bytes(String(a)), sha256Bytes(String(b))]);
  return constantTimeEqualBytes(da, db);
}

export function extractBearerToken(headerVal) {
  if (!headerVal) return "";
  const trimmed = headerVal.trim();
  if (trimmed.length <= 7) return "";
  if (trimmed.slice(0, 7).toLowerCase() !== "bearer ") return "";
  return trimmed.slice(7).trim();
}

export function extractAPIKey(headers) {
  const auth = extractBearerToken(headers.get("Authorization"));
  if (auth) return auth;
  const xk = headers.get("X-API-Key");
  if (xk && xk.trim()) return xk.trim();
  return "";
}

export function isAllowedPublicRoute(method, pathname) {
  if (method === "GET" && pathname === "/api/v1/health") return { ok: true, requiresAuth: true };
  if (method === "POST" && pathname === "/api/v1/speak") return { ok: true, requiresAuth: true };
  if (method === "GET" && JOB_PATH_RE.test(pathname)) return { ok: true, requiresAuth: true };
  return { ok: false, requiresAuth: false };
}

async function readBodyLimited(request, maxBytes) {
  const contentLength = request.headers.get("Content-Length");
  if (contentLength !== null) {
    const parsed = Number(contentLength);
    if (!Number.isFinite(parsed) || parsed < 0 || parsed > maxBytes) {
      return { tooLarge: true, body: "" };
    }
  }
  if (!request.body) {
    return { tooLarge: false, body: "" };
  }
  const reader = request.body.getReader();
  const chunks = [];
  let total = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      if (!value) continue;
      total += value.byteLength;
      if (total > maxBytes) {
        try {
          await reader.cancel();
        } catch {}
        return { tooLarge: true, body: "" };
      }
      chunks.push(value);
    }
  } finally {
    try {
      reader.releaseLock();
    } catch {}
  }
  const combined = new Uint8Array(total);
  let offset = 0;
  for (const chunk of chunks) {
    combined.set(chunk, offset);
    offset += chunk.byteLength;
  }
  return { tooLarge: false, body: textDecoder.decode(combined) };
}

class TokenBucket {
  constructor(ratePerSec, burst) {
    this.ratePerMs = ratePerSec / 1000;
    this.burst = burst;
    this.tokens = burst;
    this.lastRefill = Date.now();
  }

  allow(now = Date.now()) {
    const elapsed = Math.max(0, now - this.lastRefill);
    this.tokens = Math.min(this.burst, this.tokens + elapsed * this.ratePerMs);
    this.lastRefill = now;
    if (this.tokens < 1) {
      return false;
    }
    this.tokens -= 1;
    return true;
  }
}

export class RelayHub {
  constructor(ctx, env) {
    this.ctx = ctx;
    this.env = env;
    this.pending = new Map();
    this.cachedKeyHashes = null;
    this.globalLimiter = new TokenBucket(10, 40);
    this.ipLimiters = new Map();

    // Enable zero-duration Hibernation keepalive ("ping" -> "pong") when supported by runtime.
    if (
      typeof this.ctx.setWebSocketAutoResponse === "function" &&
      typeof globalThis.WebSocketRequestResponsePair === "function"
    ) {
      this.ctx.setWebSocketAutoResponse(
        new globalThis.WebSocketRequestResponsePair("ping", "pong")
      );
    }
  }

  async fetch(request) {
    const url = new URL(request.url);

    // 1. Outbound adapter WebSocket endpoint
    if (url.pathname === "/_relay/connect") {
      return this.handleAdapterConnect(request);
    }

    // 2. Public API endpoints (strict allowlist)
    const route = isAllowedPublicRoute(request.method, url.pathname);
    if (!route.ok) {
      return jsonResponse(404, { error: "not found" });
    }

    // 3. Edge rate limiting (global + per-IP)
    const clientIP = request.headers.get("CF-Connecting-IP") || "unknown";
    if (!this.allowRate(clientIP)) {
      return jsonResponse(429, { error: "rate limit exceeded" }, { "Retry-After": "1" });
    }

    // 4. Edge API key pre-validation using dynamically synced SHA-256 hashes (fail-closed)
    const rawKey = extractAPIKey(request.headers);
    if (!rawKey) {
      return jsonResponse(401, {
        error: "missing API key (use Authorization: Bearer <key> or X-API-Key header)",
      });
    }
    if (rawKey.length > 512) {
      return jsonResponse(401, { error: "invalid or revoked API key" });
    }
    const validKey = await this.validateAPIKeyHash(rawKey);
    if (!validKey) {
      return jsonResponse(401, { error: "invalid or revoked API key" });
    }

    // Authenticated liveness check (never reveals online/offline state to unauthenticated callers)
    if (url.pathname === "/api/v1/health") {
      const ws = this.getActiveAdapterSocket();
      if (!ws) {
        return jsonResponse(503, { status: "offline" });
      }
      return jsonResponse(200, { status: "ok" });
    }

    // 5. Ensure adapter is connected
    const adapterWS = this.getActiveAdapterSocket();
    if (!adapterWS) {
      return jsonResponse(503, { error: "tts-adapter is offline" });
    }

    // 6. Enforce concurrent in-flight limit
    if (this.pending.size >= MAX_INFLIGHT) {
      return jsonResponse(503, { error: "relay busy, try again shortly" }, { "Retry-After": "1" });
    }

    // 7. Read request body with strict streaming 64 KiB cap
    let bodyStr = "";
    if (request.method === "POST") {
      const readRes = await readBodyLimited(request, MAX_BODY_BYTES);
      if (readRes.tooLarge) {
        return jsonResponse(413, { error: "request body too large" });
      }
      bodyStr = readRes.body;
    }

    // 8. Forward request over WebSocket and await response
    const forwardHeaders = {};
    for (const h of ALLOWED_REQ_HEADERS) {
      const v = request.headers.get(h);
      if (v !== null && v !== "") {
        forwardHeaders[h] = v;
      }
    }

    const reqId = crypto.randomUUID();
    const frame = JSON.stringify({
      type: "http_request",
      id: reqId,
      method: request.method,
      path: url.pathname,
      headers: forwardHeaders,
      body: bodyStr,
    });

    if (textEncoder.encode(frame).byteLength > MAX_WS_MESSAGE_BYTES) {
      return jsonResponse(413, { error: "request body too large" });
    }

    return new Promise((resolve) => {
      const timer = setTimeout(() => {
        if (this.pending.delete(reqId)) {
          resolve(jsonResponse(504, { error: "tts-adapter response timed out" }));
        }
      }, REQUEST_TIMEOUT_MS);

      this.pending.set(reqId, { resolve, timer });

      try {
        adapterWS.send(frame);
      } catch {
        clearTimeout(timer);
        this.pending.delete(reqId);
        resolve(jsonResponse(503, { error: "tts-adapter connection lost" }));
      }
    });
  }

  async handleAdapterConnect(request) {
    if (request.method !== "GET") {
      return jsonResponse(405, { error: "method not allowed" });
    }
    const upgrade = request.headers.get("Upgrade");
    if (!upgrade || upgrade.toLowerCase() !== "websocket") {
      return jsonResponse(426, { error: "websocket upgrade required" });
    }

    const clientIP = request.headers.get("CF-Connecting-IP") || "unknown";
    if (!this.allowRate(clientIP)) {
      return jsonResponse(429, { error: "rate limit exceeded" }, { "Retry-After": "1" });
    }

    // Fail-closed if RELAY_TOKEN is missing or too short
    const expectedToken = typeof this.env?.RELAY_TOKEN === "string" ? this.env.RELAY_TOKEN.trim() : "";
    if (expectedToken.length < MIN_RELAY_TOKEN_LENGTH) {
      return jsonResponse(503, { error: "relay token is not configured" });
    }

    const proto = (request.headers.get("X-Relay-Protocol") || "").trim();
    if (proto !== PROTOCOL_VERSION) {
      return jsonResponse(400, { error: "unsupported relay protocol version" });
    }

    const providedToken = extractBearerToken(request.headers.get("Authorization"));
    if (!providedToken) {
      return jsonResponse(401, { error: "missing relay token" });
    }
    if (providedToken.length > 512) {
      return jsonResponse(401, { error: "invalid relay token" });
    }
    const tokenMatch = await constantTimeEqualStrings(providedToken, expectedToken);
    if (!tokenMatch) {
      return jsonResponse(401, { error: "invalid relay token" });
    }

    // Replace any existing adapter connection cleanly
    for (const existing of this.ctx.getWebSockets("adapter")) {
      try {
        existing.close(4000, "replaced by new connection");
      } catch {}
    }

    const pair = new globalThis.WebSocketPair();
    const client = pair[0];
    const server = pair[1];

    const connId = crypto.randomUUID();
    this.ctx.acceptWebSocket(server, ["adapter"]);
    if (typeof server.serializeAttachment === "function") {
      server.serializeAttachment({ connId, connectedAt: Date.now() });
    }

    return new Response(null, {
      status: 101,
      webSocket: client,
    });
  }

  async webSocketMessage(ws, message) {
    if (typeof message !== "string") {
      return;
    }
    if (message === "ping") {
      try {
        ws.send("pong");
      } catch {}
      return;
    }
    if (textEncoder.encode(message).byteLength > MAX_WS_MESSAGE_BYTES) {
      return;
    }

    let msg;
    try {
      msg = JSON.parse(message);
    } catch {
      return;
    }
    if (!msg || typeof msg !== "object") return;

    if (msg.type === "sync_key_hashes") {
      await this.handleSyncKeyHashes(ws, msg);
      return;
    }

    if (msg.type === "http_response") {
      this.handleHTTPResponse(msg);
      return;
    }
  }

  async webSocketClose(ws) {
    // Only fail pending requests if no active replacement adapter socket exists.
    const remaining = this.ctx.getWebSockets("adapter").filter((s) => s !== ws);
    if (remaining.length === 0) {
      this.failAllPending(503, "tts-adapter disconnected");
    }
  }

  async webSocketError(ws) {
    try {
      ws.close(1011, "websocket error");
    } catch {}
    const remaining = this.ctx.getWebSockets("adapter").filter((s) => s !== ws);
    if (remaining.length === 0) {
      this.failAllPending(503, "tts-adapter connection error");
    }
  }

  async handleSyncKeyHashes(ws, msg) {
    if (!Array.isArray(msg.hashes) || msg.hashes.length > MAX_KEY_HASHES) {
      try {
        ws.send(JSON.stringify({ type: "sync_error", error: "invalid hashes payload" }));
      } catch {}
      return;
    }

    const clean = [];
    const seen = new Set();
    for (const h of msg.hashes) {
      if (typeof h !== "string" || !SHA256_HEX_RE.test(h)) {
        try {
          ws.send(JSON.stringify({ type: "sync_error", error: "invalid hash format" }));
        } catch {}
        return;
      }
      if (!seen.has(h)) {
        seen.add(h);
        clean.push(h);
      }
    }

    this.cachedKeyHashes = clean;
    await this.ctx.storage.put(STORAGE_KEY_HASHES, clean);

    try {
      ws.send(JSON.stringify({ type: "sync_ack", count: clean.length }));
    } catch {}
  }

  handleHTTPResponse(msg) {
    if (typeof msg.id !== "string") return;
    const entry = this.pending.get(msg.id);
    if (!entry) return;

    this.pending.delete(msg.id);
    clearTimeout(entry.timer);

    const status = Number.isInteger(msg.status) && msg.status >= 100 && msg.status <= 599
      ? msg.status
      : 502;

    const bodyStr = typeof msg.body === "string" ? msg.body : "";
    if (textEncoder.encode(bodyStr).byteLength > MAX_BODY_BYTES) {
      entry.resolve(jsonResponse(502, { error: "upstream response too large" }));
      return;
    }

    const outHeaders = new Headers({
      "Content-Type": "application/json; charset=utf-8",
      "X-Content-Type-Options": "nosniff",
      "Cache-Control": "no-store",
    });
    if (msg.headers && typeof msg.headers === "object") {
      for (const [k, v] of Object.entries(msg.headers)) {
        const lower = String(k).toLowerCase();
        if (ALLOWED_RESP_HEADERS.includes(lower) && typeof v === "string" && v.length <= 256) {
          outHeaders.set(lower, v);
        }
      }
    }

    entry.resolve(new Response(bodyStr, { status, headers: outHeaders }));
  }

  failAllPending(status, errorMsg) {
    for (const [id, entry] of this.pending.entries()) {
      clearTimeout(entry.timer);
      entry.resolve(jsonResponse(status, { error: errorMsg }));
      this.pending.delete(id);
    }
  }

  getActiveAdapterSocket() {
    const sockets = this.ctx.getWebSockets("adapter");
    if (!sockets || sockets.length === 0) return null;
    // Prefer the most recently connected socket if multiple are briefly transitioning.
    let latest = sockets[0];
    let latestTime = 0;
    for (const s of sockets) {
      const att = typeof s.deserializeAttachment === "function" ? s.deserializeAttachment() : null;
      const t = att && typeof att.connectedAt === "number" ? att.connectedAt : 0;
      if (t >= latestTime) {
        latestTime = t;
        latest = s;
      }
    }
    return latest;
  }

  async getSyncedKeyHashes() {
    if (Array.isArray(this.cachedKeyHashes)) {
      return this.cachedKeyHashes;
    }
    const stored = await this.ctx.storage.get(STORAGE_KEY_HASHES);
    if (Array.isArray(stored)) {
      this.cachedKeyHashes = stored;
      return stored;
    }
    return [];
  }

  async validateAPIKeyHash(rawKey) {
    const hashes = await this.getSyncedKeyHashes();
    if (!hashes || hashes.length === 0) {
      return false;
    }
    const providedHex = await sha256Hex(rawKey);
    const providedBytes = textEncoder.encode(providedHex);

    // Scan all hashes without early return to avoid timing leak of position.
    let matched = 0;
    for (let i = 0; i < hashes.length; i++) {
      const candidateBytes = textEncoder.encode(hashes[i]);
      if (constantTimeEqualBytes(providedBytes, candidateBytes)) {
        matched |= 1;
      }
    }
    return matched === 1;
  }

  allowRate(clientIP) {
    const now = Date.now();
    if (!this.globalLimiter.allow(now)) {
      return false;
    }
    let bucket = this.ipLimiters.get(clientIP);
    if (!bucket) {
      // Bound map growth under distributed floods
      if (this.ipLimiters.size >= 2048) {
        const firstKey = this.ipLimiters.keys().next().value;
        if (firstKey !== undefined) {
          this.ipLimiters.delete(firstKey);
        }
      }
      bucket = new TokenBucket(3, 20);
      this.ipLimiters.set(clientIP, bucket);
    }
    return bucket.allow(now);
  }
}

export default {
  async fetch(request, env) {
    const url = new URL(request.url);

    // Reject disallowed paths at Worker entry before waking Durable Object
    if (url.pathname !== "/_relay/connect") {
      const route = isAllowedPublicRoute(request.method, url.pathname);
      if (!route.ok) {
        return jsonResponse(404, { error: "not found" });
      }
    }

    if (!env?.RELAY_HUB) {
      return jsonResponse(503, { error: "relay hub binding unavailable" });
    }

    const id = env.RELAY_HUB.idFromName("default");
    const stub = env.RELAY_HUB.get(id);
    return stub.fetch(request);
  },
};
