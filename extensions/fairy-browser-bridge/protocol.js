// Pairing code codec, challenge-response signing, and browser brand detection.

const PAIRING_PREFIX = "FRY1-";
const PAIRING_PAYLOAD_BYTES = 34; // 2-byte big-endian port + 32-byte 256-bit secret
const MIN_LOCAL_PORT = 1024;
const MAX_LOCAL_PORT = 65535;

export function decodeBase64Url(input) {
  if (typeof input !== "string" || !/^[A-Za-z0-9_-]+$/.test(input)) {
    throw new Error("invalid_pairing_code");
  }
  const padded = input.replace(/-/g, "+").replace(/_/g, "/") + "=".repeat((4 - (input.length % 4)) % 4);
  const bin = atob(padded);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i += 1) {
    out[i] = bin.charCodeAt(i);
  }
  return out;
}

export function encodeBase64Url(bytes) {
  let bin = "";
  for (let i = 0; i < bytes.length; i += 1) {
    bin += String.fromCharCode(bytes[i]);
  }
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
}

export function parsePairingCode(raw) {
  if (typeof raw !== "string") {
    throw new Error("invalid_pairing_code");
  }
  const trimmed = raw.trim();
  if (!trimmed.startsWith(PAIRING_PREFIX)) {
    throw new Error("invalid_pairing_code");
  }
  const encoded = trimmed.slice(PAIRING_PREFIX.length);
  if (encoded.length < 40 || encoded.length > 64) {
    throw new Error("invalid_pairing_code");
  }
  const bytes = decodeBase64Url(encoded);
  if (bytes.length !== PAIRING_PAYLOAD_BYTES) {
    throw new Error("invalid_pairing_code");
  }
  const port = (bytes[0] << 8) | bytes[1];
  if (port < MIN_LOCAL_PORT || port > MAX_LOCAL_PORT) {
    throw new Error("invalid_pairing_port");
  }
  const secretBytes = bytes.slice(2);
  let nonZero = 0;
  for (let i = 0; i < secretBytes.length; i += 1) {
    nonZero |= secretBytes[i];
  }
  if (nonZero === 0) {
    throw new Error("invalid_pairing_secret");
  }
  return {
    version: 1,
    port,
    secretBytes,
    wsUrl: `ws://127.0.0.1:${port}/relay`,
  };
}

export async function computeAuthResponse(secretBytes, nonce, extensionId) {
  if (!(secretBytes instanceof Uint8Array) || secretBytes.length !== 32) {
    throw new Error("invalid_secret");
  }
  if (typeof nonce !== "string" || nonce.length < 16 || nonce.length > 256) {
    throw new Error("invalid_nonce");
  }
  if (typeof extensionId !== "string" || !/^[a-p]{32}$/.test(extensionId)) {
    throw new Error("invalid_extension_id");
  }
  const key = await globalThis.crypto.subtle.importKey(
    "raw",
    secretBytes,
    { name: "HMAC", hash: "SHA-256" },
    false,
    ["sign"],
  );
  const message = new TextEncoder().encode(`${nonce}|${extensionId}`);
  const sig = new Uint8Array(await globalThis.crypto.subtle.sign("HMAC", key, message));
  let hex = "";
  for (let i = 0; i < sig.length; i += 1) {
    hex += sig[i].toString(16).padStart(2, "0");
  }
  return hex;
}

export function detectBrowserName(userAgent = "", brands = []) {
  const brandNames = Array.isArray(brands) ? brands.map((b) => String(b?.brand || "")) : [];
  const joined = `${brandNames.join(" ")} ${userAgent}`.toLowerCase();
  if (joined.includes("arc")) return "Arc";
  if (joined.includes("brave")) return "Brave";
  if (joined.includes("edg/") || joined.includes("microsoft edge")) return "Microsoft Edge";
  if (joined.includes("vivaldi")) return "Vivaldi";
  if (joined.includes("google chrome")) return "Google Chrome";
  if (joined.includes("chrome")) return "Google Chrome";
  return "Chromium";
}
