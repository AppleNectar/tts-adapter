import test from "node:test";
import assert from "node:assert/strict";
import worker, { RelayHub, sha256Hex, MAX_BODY_BYTES } from "../src/index.js";

class MockWebSocket {
  constructor() {
    this.sent = [];
    this.closed = false;
    this.closeCode = null;
    this.closeReason = null;
    this.attachment = null;
  }
  send(data) {
    if (this.closed) throw new Error("socket closed");
    this.sent.push(data);
  }
  close(code = 1000, reason = "") {
    this.closed = true;
    this.closeCode = code;
    this.closeReason = reason;
  }
  serializeAttachment(obj) {
    this.attachment = structuredClone(obj);
  }
  deserializeAttachment() {
    return this.attachment;
  }
}

class MockWebSocketPair {
  constructor() {
    const client = new MockWebSocket();
    const server = new MockWebSocket();
    this[0] = client;
    this[1] = server;
  }
}

class MockAutoResponsePair {
  constructor(req, resp) {
    this.request = req;
    this.response = resp;
  }
}

function createMockCtx(initialStorage = {}) {
  const store = new Map(Object.entries(initialStorage));
  const sockets = [];
  let autoResp = null;
  return {
    storage: {
      async get(k) {
        return store.get(k);
      },
      async put(k, v) {
        store.set(k, structuredClone(v));
      },
    },
    acceptWebSocket(ws, tags = []) {
      sockets.push({ ws, tags });
    },
    getWebSockets(tag) {
      return sockets
        .filter((s) => !s.ws.closed && (!tag || s.tags.includes(tag)))
        .map((s) => s.ws);
    },
    setWebSocketAutoResponse(pair) {
      autoResp = pair;
    },
    _autoResp: () => autoResp,
    _store: store,
  };
}

// Patch Cloudflare Workers globals for Node.js test execution
globalThis.WebSocketPair = MockWebSocketPair;
globalThis.WebSocketRequestResponsePair = MockAutoResponsePair;
const NativeResponse = globalThis.Response;
globalThis.Response = class WorkersTestResponse extends NativeResponse {
  constructor(body, init = {}) {
    if (init && init.status === 101) {
      super(null, { status: 200 });
      this._status = 101;
      this.webSocket = init.webSocket;
      return;
    }
    super(body, init);
    this._status = null;
  }
  get status() {
    return this._status !== null ? this._status : super.status;
  }
};

const VALID_TOKEN = "test-relay-token-0123456789abcdef";

test("worker rejects disallowed paths before waking DO", async () => {
  let called = false;
  const env = {
    RELAY_HUB: {
      idFromName() {
        called = true;
        return "id";
      },
      get() {
        return { fetch: async () => new Response("ok") };
      },
    },
  };
  const res = await worker.fetch(new Request("https://relay.example.workers.dev/admin/api/keys"), env);
  assert.equal(res.status, 404);
  assert.equal(called, false);
});

test("adapter connect fails closed when RELAY_TOKEN is missing or too short", async () => {
  const ctx = createMockCtx();
  const hub = new RelayHub(ctx, { RELAY_TOKEN: "short" });
  const res = await hub.fetch(
    new Request("https://relay.example.workers.dev/_relay/connect", {
      headers: {
        Upgrade: "websocket",
        Authorization: "Bearer short",
        "X-Relay-Protocol": "1",
      },
    })
  );
  assert.equal(res.status, 503);
});

test("adapter connect rejects wrong token and accepts valid token", async () => {
  const ctx = createMockCtx();
  const hub = new RelayHub(ctx, { RELAY_TOKEN: VALID_TOKEN });

  const badRes = await hub.fetch(
    new Request("https://relay.example.workers.dev/_relay/connect", {
      headers: {
        Upgrade: "websocket",
        Authorization: "Bearer wrong-token-0123456789abcdef",
        "X-Relay-Protocol": "1",
      },
    })
  );
  assert.equal(badRes.status, 401);

  const okRes = await hub.fetch(
    new Request("https://relay.example.workers.dev/_relay/connect", {
      headers: {
        Upgrade: "websocket",
        Authorization: `Bearer ${VALID_TOKEN}`,
        "X-Relay-Protocol": "1",
      },
    })
  );
  assert.equal(okRes.status, 101);
  assert.equal(ctx.getWebSockets("adapter").length, 1);
});

test("health requires API key and returns 503 offline when disconnected and 200 ok when connected", async () => {
  const validKey = "ttsa_health_key_123";
  const validHash = await sha256Hex(validKey);
  const ctx = createMockCtx({ api_key_hashes: [validHash] });
  const hub = new RelayHub(ctx, { RELAY_TOKEN: VALID_TOKEN });

  // Unauthenticated health must return 401 without disclosing online/offline state
  const unauthRes = await hub.fetch(new Request("https://relay.example.workers.dev/api/v1/health"));
  assert.equal(unauthRes.status, 401);

  const offRes = await hub.fetch(
    new Request("https://relay.example.workers.dev/api/v1/health", {
      headers: { "X-API-Key": validKey },
    })
  );
  assert.equal(offRes.status, 503);

  await hub.fetch(
    new Request("https://relay.example.workers.dev/_relay/connect", {
      headers: {
        Upgrade: "websocket",
        Authorization: `Bearer ${VALID_TOKEN}`,
        "X-Relay-Protocol": "1",
      },
    })
  );

  const onRes = await hub.fetch(
    new Request("https://relay.example.workers.dev/api/v1/health", {
      headers: { "X-API-Key": validKey },
    })
  );
  assert.equal(onRes.status, 200);
  assert.deepEqual(await onRes.json(), { status: "ok" });
});

test("dynamic key hash sync blocks unauthorized keys and forwards authorized speak request", async () => {
  const ctx = createMockCtx();
  const hub = new RelayHub(ctx, { RELAY_TOKEN: VALID_TOKEN });

  await hub.fetch(
    new Request("https://relay.example.workers.dev/_relay/connect", {
      headers: {
        Upgrade: "websocket",
        Authorization: `Bearer ${VALID_TOKEN}`,
        "X-Relay-Protocol": "1",
      },
    })
  );
  const serverWS = ctx.getWebSockets("adapter")[0];

  // Before syncing hashes -> fail-closed 401
  const preSync = await hub.fetch(
    new Request("https://relay.example.workers.dev/api/v1/speak", {
      method: "POST",
      headers: { "X-API-Key": "ttsa_secret_key", "Content-Type": "application/json" },
      body: JSON.stringify({ v: 1 }),
    })
  );
  assert.equal(preSync.status, 401);
  assert.equal(serverWS.sent.length, 0);

  // Sync valid key hash
  const validKey = "ttsa_secret_key_123";
  const validHash = await sha256Hex(validKey);
  await hub.webSocketMessage(
    serverWS,
    JSON.stringify({ type: "sync_key_hashes", hashes: [validHash] })
  );
  assert.equal(serverWS.sent.length, 1);
  assert.deepEqual(JSON.parse(serverWS.sent[0]), { type: "sync_ack", count: 1 });

  // Wrong API key is blocked at edge without touching WebSocket
  const wrongKeyRes = await hub.fetch(
    new Request("https://relay.example.workers.dev/api/v1/speak", {
      method: "POST",
      headers: { "X-API-Key": "ttsa_wrong_key", "Content-Type": "application/json" },
      body: JSON.stringify({ v: 1 }),
    })
  );
  assert.equal(wrongKeyRes.status, 401);
  assert.equal(serverWS.sent.length, 1);

  // Oversized body (> 64 KiB) is rejected with 413 at edge
  const bigBody = "a".repeat(MAX_BODY_BYTES + 1);
  const bigRes = await hub.fetch(
    new Request("https://relay.example.workers.dev/api/v1/speak", {
      method: "POST",
      headers: { "X-API-Key": validKey, "Content-Type": "application/json" },
      body: bigBody,
    })
  );
  assert.equal(bigRes.status, 413);
  assert.equal(serverWS.sent.length, 1);

  // Authorized request is forwarded over WebSocket and response is returned
  const reqPromise = hub.fetch(
    new Request("https://relay.example.workers.dev/api/v1/speak", {
      method: "POST",
      headers: {
        "X-API-Key": validKey,
        "Content-Type": "application/json",
        Cookie: "secret=should-be-stripped",
      },
      body: JSON.stringify({ v: 1, ciphertext: "abc" }),
    })
  );

  // Wait a microtask for async hash validation + body read
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(serverWS.sent.length, 2);

  const forwarded = JSON.parse(serverWS.sent[1]);
  assert.equal(forwarded.type, "http_request");
  assert.equal(forwarded.method, "POST");
  assert.equal(forwarded.path, "/api/v1/speak");
  assert.equal(forwarded.headers["x-api-key"], validKey);
  assert.equal(forwarded.headers.cookie, undefined);

  await hub.webSocketMessage(
    serverWS,
    JSON.stringify({
      type: "http_response",
      id: forwarded.id,
      status: 202,
      headers: {
        "content-type": "application/json; charset=utf-8",
        "x-internal-secret": "should-not-pass",
      },
      body: JSON.stringify({ job_id: "job-1", status: "queued" }),
    })
  );

  const finalRes = await reqPromise;
  assert.equal(finalRes.status, 202);
  assert.equal(finalRes.headers.get("x-internal-secret"), null);
  assert.equal(finalRes.headers.get("x-content-type-options"), "nosniff");
  assert.deepEqual(await finalRes.json(), { job_id: "job-1", status: "queued" });
});

test("adapter disconnect fails pending requests immediately with 503", async () => {
  const validKey = "ttsa_disconnect_test";
  const validHash = await sha256Hex(validKey);
  const ctx = createMockCtx({ api_key_hashes: [validHash] });
  const hub = new RelayHub(ctx, { RELAY_TOKEN: VALID_TOKEN });

  await hub.fetch(
    new Request("https://relay.example.workers.dev/_relay/connect", {
      headers: {
        Upgrade: "websocket",
        Authorization: `Bearer ${VALID_TOKEN}`,
        "X-Relay-Protocol": "1",
      },
    })
  );
  const serverWS = ctx.getWebSockets("adapter")[0];

  const pendingPromise = hub.fetch(
    new Request("https://relay.example.workers.dev/api/v1/jobs/job_123", {
      headers: { Authorization: `Bearer ${validKey}` },
    })
  );

  await new Promise((r) => setTimeout(r, 10));
  serverWS.close(1006, "abnormal");
  await hub.webSocketClose(serverWS);

  const res = await pendingPromise;
  assert.equal(res.status, 503);
});
