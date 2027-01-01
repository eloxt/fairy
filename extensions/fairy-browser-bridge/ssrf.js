// Strict fail-closed URL & private-network SSRF guard for MV3 Fetch interception.
const BLOCKED_HOSTS = new Set([
  "localhost", "ip6-localhost", "ip6-loopback", "metadata.google.internal", "metadata.goog", "instance-data", "metadata",
]);
const BLOCKED_SUFFIXES = [".localhost", ".local", ".internal", ".localdomain"];

function normalizeHost(raw) {
  let host = String(raw || "").trim().toLowerCase();
  if (host.startsWith("[") && host.endsWith("]") && host.length >= 2) host = host.slice(1, -1);
  const pct = host.indexOf("%");
  if (pct !== -1) host = host.slice(0, pct);
  while (host.endsWith(".")) host = host.slice(0, -1);
  return host;
}

function parseIPv4Int(host) {
  if (!/^[0-9a-fx.]+$/i.test(host)) return null;
  const parts = host.split(".");
  if (parts.length < 1 || parts.length > 4) return null;
  const nums = [];
  for (const p of parts) {
    if (!p) return null;
    let v;
    if (/^0x[0-9a-f]+$/i.test(p)) v = Number.parseInt(p.slice(2), 16);
    else if (/^0[0-7]+$/.test(p)) v = Number.parseInt(p, 8);
    else if (/^\d+$/.test(p)) v = Number.parseInt(p, 10);
    else return null;
    if (!Number.isFinite(v) || v < 0) return null;
    nums.push(v);
  }
  if (nums.length === 1) return nums[0] > 0xffffffff ? null : nums[0] >>> 0;
  if (nums.length === 2) return (nums[0] > 0xff || nums[1] > 0xffffff) ? null : ((nums[0] << 24) | nums[1]) >>> 0;
  if (nums.length === 3) return (nums[0] > 0xff || nums[1] > 0xff || nums[2] > 0xffff) ? null : ((nums[0] << 24) | (nums[1] << 16) | nums[2]) >>> 0;
  if (nums.some((n) => n > 0xff)) return null;
  return ((nums[0] << 24) | (nums[1] << 16) | (nums[2] << 8) | nums[3]) >>> 0;
}

export function isBlockedIPv4Int(addr) {
  const b0 = (addr >>> 24) & 0xff, b1 = (addr >>> 16) & 0xff, b2 = (addr >>> 8) & 0xff;
  return b0 === 0 || b0 === 10 || b0 === 127 || b0 >= 224
    || (b0 === 100 && b1 >= 64 && b1 <= 127)
    || (b0 === 169 && b1 === 254)
    || (b0 === 172 && b1 >= 16 && b1 <= 31)
    || (b0 === 192 && b1 === 0 && b2 === 0)
    || (b0 === 192 && b1 === 168)
    || (b0 === 198 && (b1 === 18 || b1 === 19));
}

function parseIPv6Bytes(raw) {
  if (!raw.includes(":")) return null;
  let w = raw;
  const lc = w.lastIndexOf(":");
  const tail = w.slice(lc + 1);
  if (tail.includes(".")) {
    const v4 = parseIPv4Int(tail);
    if (v4 === null) return null;
    w = `${w.slice(0, lc + 1)}${((v4 >>> 16) & 0xffff).toString(16)}:${(v4 & 0xffff).toString(16)}`;
  }
  const halves = w.split("::");
  if (halves.length > 2) return null;
  const left = halves[0] ? halves[0].split(":") : [];
  const right = halves.length === 2 && halves[1] ? halves[1].split(":") : [];
  const tot = left.length + right.length;
  if ((halves.length === 1 && tot !== 8) || (halves.length === 2 && tot > 8)) return null;
  const groups = [...left, ...new Array(8 - tot).fill("0"), ...right];
  if (groups.length !== 8) return null;
  const bytes = new Uint8Array(16);
  for (let i = 0; i < 8; i += 1) {
    if (!/^[0-9a-f]{1,4}$/i.test(groups[i])) return null;
    const val = Number.parseInt(groups[i], 16);
    bytes[i * 2] = (val >>> 8) & 0xff;
    bytes[i * 2 + 1] = val & 0xff;
  }
  return bytes;
}

const isZeroRange = (b, start, end) => { for (let i = start; i < end; i += 1) if (b[i] !== 0) return false; return true; };

export function isBlockedIPv6Bytes(b) {
  if (!(b instanceof Uint8Array) || b.length !== 16) return true;
  if (isZeroRange(b, 0, 12)) return true; // ::/96
  if ((b[0] & 0xfe) === 0xfc) return true; // fc00::/7 ULA
  if (b[0] === 0xfe && ((b[1] & 0xc0) === 0x80 || (b[1] & 0xc0) === 0xc0)) return true; // fe80::/10, fec0::/10
  if (b[0] === 0xff) return true; // ff00::/8 multicast
  // ::ffff:0:0/96 (IPv4-mapped) & ::ffff:0:0:0/96 (RFC 2765 IPv4-translated)
  if (isZeroRange(b, 0, 8)) {
    if (b[8] === 0 && b[9] === 0 && b[10] === 0xff && b[11] === 0xff) return true;
    if (b[8] === 0xff && b[9] === 0xff && b[10] === 0 && b[11] === 0) return true;
  }
  // 64:ff9b::/96 & 64:ff9b:1::/48 (NAT64)
  if (b[0] === 0x00 && b[1] === 0x64 && b[2] === 0xff && b[3] === 0x9b) {
    if (isZeroRange(b, 4, 12) || (b[4] === 0x00 && b[5] === 0x01)) return true;
  }
  if (b[0] === 0x01 && b[1] === 0x00 && isZeroRange(b, 2, 8)) return true; // 100::/64 discard
  if (b[0] === 0x20 && b[1] === 0x02) return true; // 2002::/16 6to4
  if (b[0] === 0x20 && b[1] === 0x01 && b[2] === 0x00 && b[3] === 0x00) return true; // 2001::/32 Teredo
  return false;
}

export function isAllowedNavigationURL(rawUrl, options = {}) {
  const { allowBlank = false, isSubresource = false } = options;
  if (typeof rawUrl !== "string") return false;
  const trimmed = rawUrl.trim();
  if (!trimmed) return false;
  if (trimmed === "about:blank") return allowBlank === true;
  const lower = trimmed.toLowerCase();
  if (lower.startsWith("data:") && isSubresource === true) return true;
  if (lower.startsWith("blob:")) {
    if (isSubresource !== true) return false;
    const inner = trimmed.slice(5).trim();
    if (!inner || inner.toLowerCase().startsWith("blob:") || inner.toLowerCase().startsWith("data:")) return false;
    return isAllowedNavigationURL(inner, { allowBlank: false, isSubresource: false });
  }
  let parsed;
  try { parsed = new URL(trimmed); } catch { return false; }
  if ((parsed.protocol !== "http:" && parsed.protocol !== "https:") || parsed.username || parsed.password) return false;
  const host = normalizeHost(parsed.hostname);
  if (!host || BLOCKED_HOSTS.has(host) || BLOCKED_SUFFIXES.some((s) => host.endsWith(s))) return false;
  const v4 = parseIPv4Int(host);
  if (v4 !== null) return !isBlockedIPv4Int(v4);
  const v6 = parseIPv6Bytes(host);
  if (v6 !== null) return !isBlockedIPv6Bytes(v6);
  return !host.includes(":");
}
