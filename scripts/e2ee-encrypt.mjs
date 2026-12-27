#!/usr/bin/env node
/**
 * Zero-dependency E2EE encryptor for tts-adapter (Node.js 20+ / v24 tested).
 *
 * Protocol: v1 (X25519 + HKDF-SHA256 + AES-256-GCM)
 * Input:    Plaintext JSON object ({"text":"...", ...}) or raw UTF-8 text via stdin
 * Output:   Encrypted v1 envelope JSON via stdout
 *
 * Security note:
 *   Do NOT pass API keys to this script or embed API keys in prompts/scripts.
 *   Attach X-API-Key via Muse Custom Connector secret storage (or your HTTP sender).
 *
 * Usage:
 *   echo '{"text":"こんにちは"}' | node scripts/e2ee-encrypt.mjs --kid <kid> --pub <public_key>
 *   echo 'こんにちは' | node scripts/e2ee-encrypt.mjs --config ./e2ee-public.json
 *
 * Note:
 *   Environment-variable overrides are intentionally omitted so recipient keys cannot be
 *   silently substituted via ambient env vars. Pass explicit flags or pin constants directly.
 */

import crypto from "node:crypto";
import fs from "node:fs";

const ALG = "X25519-HKDF-SHA256-AES-256-GCM";
const PROTOCOL_VERSION = 1;

function parseArgs(argv) {
  let kid = "";
  let pub = "";
  let configPath = "";

  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--kid" && i + 1 < argv.length) {
      kid = argv[++i];
    } else if (arg === "--pub" && i + 1 < argv.length) {
      pub = argv[++i];
    } else if (arg === "--config" && i + 1 < argv.length) {
      configPath = argv[++i];
    } else if (arg === "-h" || arg === "--help") {
      console.error(
        "Usage: node scripts/e2ee-encrypt.mjs [--kid <kid> --pub <public_key> | --config <path.json>]"
      );
      process.exit(0);
    } else {
      console.error(`Unknown argument: ${arg}`);
      process.exit(2);
    }
  }

  if (configPath) {
    const cfg = JSON.parse(fs.readFileSync(configPath, "utf8"));
    if (!kid && typeof cfg.kid === "string") kid = cfg.kid;
    if (!pub && typeof cfg.public_key === "string") pub = cfg.public_key;
  }

  if (!kid || !pub) {
    console.error("Missing --kid / --pub (or --config <path.json>)");
    process.exit(2);
  }
  return { kid: kid.trim(), pub: pub.trim() };
}

async function readStdin() {
  const chunks = [];
  for await (const chunk of process.stdin) {
    chunks.push(chunk);
  }
  return Buffer.concat(chunks).toString("utf8");
}

function buildPayload(rawInput) {
  const trimmed = rawInput.trim();
  if (!trimmed) {
    console.error("stdin is empty");
    process.exit(1);
  }

  let body;
  try {
    const parsed = JSON.parse(trimmed);
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
      body = { ...parsed };
    } else {
      body = { text: trimmed };
    }
  } catch {
    body = { text: trimmed };
  }

  if (typeof body.text !== "string" || body.text.trim() === "") {
    console.error("payload 'text' must be a non-empty string");
    process.exit(1);
  }
  if (!body.msg_id) {
    body.msg_id = crypto.randomUUID();
  }
  if (!body.ts) {
    body.ts = Math.floor(Date.now() / 1000);
  }
  return body;
}

function encryptEnvelope(kid, pubB64Url, payload) {
  const serverPub = crypto.createPublicKey({
    key: { kty: "OKP", crv: "X25519", x: pubB64Url },
    format: "jwk",
  });

  const { publicKey: ephemPub, privateKey: ephemPriv } = crypto.generateKeyPairSync("x25519");
  const epk = ephemPub.export({ format: "jwk" }).x;

  const shared = crypto.diffieHellman({
    privateKey: ephemPriv,
    publicKey: serverPub,
  });

  const salt = crypto.randomBytes(32);
  const nonce = crypto.randomBytes(12);
  const aesKey = Buffer.from(
    crypto.hkdfSync("sha256", shared, salt, Buffer.from(`tts-adapter:e2ee:v1:${kid}`, "utf8"), 32)
  );

  const saltB64 = salt.toString("base64url");
  const nonceB64 = nonce.toString("base64url");
  const aad = Buffer.from(
    ["tts-adapter:speak:v1", String(PROTOCOL_VERSION), ALG, kid, epk, saltB64, nonceB64].join("\n"),
    "utf8"
  );

  const cipher = crypto.createCipheriv("aes-256-gcm", aesKey, nonce);
  cipher.setAAD(aad);
  const encrypted = Buffer.concat([
    cipher.update(JSON.stringify(payload), "utf8"),
    cipher.final(),
    cipher.getAuthTag(),
  ]);

  return {
    v: PROTOCOL_VERSION,
    alg: ALG,
    kid,
    epk,
    salt: saltB64,
    nonce: nonceB64,
    ciphertext: encrypted.toString("base64url"),
  };
}

const { kid, pub } = parseArgs(process.argv.slice(2));
const rawIn = await readStdin();
const payload = buildPayload(rawIn);
const envelope = encryptEnvelope(kid, pub, payload);
process.stdout.write(JSON.stringify(envelope) + "\n");
