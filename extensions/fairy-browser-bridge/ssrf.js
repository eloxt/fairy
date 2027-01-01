// Strict fail-closed URL & private-network SSRF guard for MV3 Fetch interception.

const BLOCKED_EXACT_HOSTS = new Set([
  "localhost",
  "ip6-localhost",
  "ip6-loopback",
  "metadata.google.internal",
  "metadata.goog",
  "instance-data",
  "metadata",
]);

const BLOCKED_HOST_SUFFIXES = [
  ".localhost",
  ".local",
  ".internal",
  ".localdomain",
];

function normalizeHost(raw) {
  let host = String(raw || "").trim().toLowerCase();
  if (host.startsWith("[") && host.endsWith("]") && host.length >= 2) {
    host = host.slice(1, -1);
  }
  const pctIdx = host.indexOf("%");
  if (pctIdx !== -1) {
    host = host.slice(0, pctIdx);
  }
  while (host.endsWith(".")) {
    host = host.slice(0, -1);
  }
  return host;
}

function parseIPv4Int(host) {
  // Handle standard dotted, hex, octal, or single-integer IPv4 forms.
  if (!/^[0-9a-fx.]+$/i.test(host)) return null;
  const parts = host.split(".");
  if (parts.length < 1 || parts.length > 4) return null;
  const nums = [];
  for (const part of parts) {
    if (!part) return null;
    let val;
    if (/^0x[0-9a-f]+$/i.test(part)) {
      val = Number.parseInt(part.slice(2), 16);
    } else if (/^0[0-7]+$/.test(part)) {
      val = Number.parseInt(part, 8);
    } else if (/^\d+$/.test(part)) {
      val = Number.parseInt(part, 10);
    } else {
      return null;
    }
    if (!Number.isFinite(val) || val < 0) return null;
    nums.push(val);
  }
  let addr = 0;
  if (nums.length === 1) {
    if (nums[0] > 0xffffffff) return null;
    addr = nums[0] >>> 0;
  } else if (nums.length === 2) {
    if (nums[0] > 0xff || nums[1] > 0xffffff) return null;
    addr = ((nums[0] << 24) | nums[1]) >>> 0;
  } else if (nums.length === 3) {
    if (nums[0] > 0xff || nums[1] > 0xff || nums[2] > 0xffff) return null;
    addr = ((nums[0] << 24) | (nums[1] << 16) | nums[2]) >>> 0;
  } else {
    if (nums.some((n) => n > 0xff)) return null;
    addr = ((nums[0] << 24) | (nums[1] << 16) | (nums[2] << 8) | nums[3]) >>> 0;
  }
  return addr;
}

export function isBlockedIPv4Int(addr) {
  const b0 = (addr >>> 24) & 0xff;
  const b1 = (addr >>> 16) & 0xff;
  const b2 = (addr >>> 8) & 0xff;
  if (b0 === 0) return true; // 0.0.0.0/8
  if (b0 === 10) return true; // 10.0.0.0/8
  if (b0 === 100 && b1 >= 64 && b1 <= 127) return true; // 100.64.0.0/10 CGNAT
  if (b0 === 127) return true; // 127.0.0.0/8 loopback
  if (b0 === 169 && b1 === 254) return true; // 169.254.0.0/16 link-local & cloud metadata
  if (b0 === 172 && b1 >= 16 && b1 <= 31) return true; // 172.16.0.0/12
  if (b0 === 192 && b1 === 0 && b2 === 0) return true; // 192.0.0.0/24 IETF protocol assignments
  if (b0 === 192 && b1 === 168) return true; // 192.168.0.0/16
  if (b0 === 198 && (b1 === 18 || b1 === 19)) return true; // 198.18.0.0/15 benchmarking
  if (b0 >= 224) return true; // multicast & reserved
  return false;
}

function parseIPv6Bytes(raw) {
  if (!raw.includes(":")) return null;
  let working = raw;
  // Handle embedded dotted IPv4 tail (e.g. ::ffff:127.0.0.1)
  const lastColon = working.lastIndexOf(":");
  const tail = working.slice(lastColon + 1);
  if (tail.includes(".")) {
    const v4 = parseIPv4Int(tail);
    if (v4 === null) return null;
    const hi = ((v4 >>> 16) & 0xffff).toString(16);
    const lo = (v4 & 0xffff).toString(16);
    working = `${working.slice(0, lastColon + 1)}${hi}:${lo}`;
  }
  const halves = working.split("::");
  if (halves.length > 2) return null;
  const left = halves[0] ? halves[0].split(":") : [];
  const right = halves.length === 2 && halves[1] ? halves[1].split(":") : [];
  const totalGroups = left.length + right.length;
  if (halves.length === 1 && totalGroups !== 8) return null;
  if (halves.length === 2 && totalGroups > 8) return null;

  const groups = [
    ...left,
    ...new Array(8 - totalGroups).fill("0"),
    ...right,
  ];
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

export function isBlockedIPv6Bytes(bytes) {
  if (!(bytes instanceof Uint8Array) || bytes.length !== 16) return true;
  // ::/96 (unspecified ::, loopback ::1, IPv4-compatible)
  let prefixZero = true;
  for (let i = 0; i < 12; i += 1) {
    if (bytes[i] !== 0) {
      prefixZero = false;
      break;
    }
  }
  if (prefixZero) return true;
  // fc00::/7 (ULA)
  if ((bytes[0] & 0xfe) === 0xfc) return true;
  // fe80::/10 (link-local)
  if (bytes[0] === 0xfe && (bytes[1] & 0xc0) === 0x80) return true;
  // fec0::/10 (site-local)
  if (bytes[0] === 0xfe && (bytes[1] & 0xc0) === 0xc0) return true;
  // ff00::/8 (multicast)
  if (bytes[0] === 0xff) return true;
  // ::ffff:0:0/96 (IPv4-mapped IPv6 — unconditionally blocked)
  let first10Zero = true;
  for (let i = 0; i < 10; i += 1) {
    if (bytes[i] !== 0) {
      first10Zero = false;
      break;
    }
  }
  if (first10Zero && bytes[10] === 0xff && bytes[11] === 0xff) return true;
  // 64:ff9b::/96 (NAT64 well-known)
  if (bytes[0] === 0x00 && bytes[1] === 0x64 && bytes[2] === 0xff && bytes[3] === 0x9b) {
    let restZero = true;
    for (let i = 4; i < 12; i += 1) {
      if (bytes[i] !== 0) {
        restZero = false;
        break;
      }
    }
    if (restZero) return true;
    // 64:ff9b:1::/48 (NAT64 local-use)
    if (bytes[4] === 0x00 && bytes[5] === 0x01) return true;
  }
  // 100::/64 (RFC 6666 discard-only)
  if (bytes[0] === 0x01 && bytes[1] === 0x00) {
    let discardZero = true;
    for (let i = 2; i < 8; i += 1) {
      if (bytes[i] !== 0) {
        discardZero = false;
        break;
      }
    }
    if (discardZero) return true;
  }
  // 2002::/16 (6to4)
  if (bytes[0] === 0x20 && bytes[1] === 0x02) return true;
  // 2001:0::/32 (Teredo)
  if (bytes[0] === 0x20 && bytes[1] === 0x01 && bytes[2] === 0x00 && bytes[3] === 0x00) return true;
  return false;
}

export function isAllowedNavigationURL(rawUrl, options = {}) {
  const { allowBlank = false, isSubresource = false } = options;
  if (typeof rawUrl !== "string") return false;
  const trimmed = rawUrl.trim();
  if (!trimmed) return false;

  if (trimmed === "about:blank") {
    return allowBlank === true;
  }
  const lower = trimmed.toLowerCase();
  if (lower.startsWith("data:") && isSubresource === true) {
    return true;
  }
  if (lower.startsWith("blob:")) {
    if (isSubresource !== true) return false;
    const inner = trimmed.slice(5).trim();
    if (!inner || inner.toLowerCase().startsWith("blob:") || inner.toLowerCase().startsWith("data:")) {
      return false;
    }
    return isAllowedNavigationURL(inner, { allowBlank: false, isSubresource: false });
  }

  let parsed;
  try {
    parsed = new URL(trimmed);
  } catch {
    return false;
  }

  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
    return false;
  }
  if (parsed.username || parsed.password) {
    return false;
  }

  const host = normalizeHost(parsed.hostname);
  if (!host) return false;
  if (BLOCKED_EXACT_HOSTS.has(host)) return false;
  for (const suffix of BLOCKED_HOST_SUFFIXES) {
    if (host.endsWith(suffix)) return false;
  }

  const v4 = parseIPv4Int(host);
  if (v4 !== null) {
    return !isBlockedIPv4Int(v4);
  }
  const v6 = parseIPv6Bytes(host);
  if (v6 !== null) {
    return !isBlockedIPv6Bytes(v6);
  }
  if (host.includes(":")) {
    // Malformed IPv6 literal -> fail closed
    return false;
  }
  return true;
}
