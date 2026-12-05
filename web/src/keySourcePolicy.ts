export type KeySourcePolicy = {
  id: string;
  source: "yaml" | "console";
  allowed_source_cidrs: string[];
  version: number;
  enabled: boolean;
};

// Literal parsing only; URL's bracketed IPv6 parser performs no network I/O.
export function normalizeSourceCIDR(value: string): string | null {
  if (value.length > 64 || value.trim() !== value || value.includes("%"))
    return null;
  const parts = value.split("/");
  if (parts.length !== 2 || !/^[0-9]{1,3}$/.test(parts[1])) return null;
  const bits = Number(parts[1]),
    ip = parts[0];
  let address = 0n,
    width = 32;
  if (ip.includes(":")) {
    if (!/^[a-fA-F0-9:.]+$/.test(ip)) return null;
    width = 128;
    if (bits > 128) return null;
    let host: string;
    try {
      host = new URL(`http://[${ip}]/`).hostname.slice(1, -1);
    } catch {
      return null;
    }
    if (!/^[a-f0-9:]+$/.test(host)) return null;
    const halves = host.split("::");
    if (halves.length > 2) return null;
    const left = halves[0] ? halves[0].split(":") : [],
      right = halves[1] ? halves[1].split(":") : [];
    const groups =
      halves.length === 1
        ? left
        : [
            ...left,
            ...Array(8 - left.length - right.length).fill("0"),
            ...right,
          ];
    if (groups.length !== 8 || groups.some((g) => !/^[a-f0-9]{1,4}$/.test(g)))
      return null;
    for (const group of groups)
      address = (address << 16n) | BigInt(parseInt(group, 16));
    if (address >> 32n === 65535n) return null;
  } else {
    if (bits > 32) return null;
    const octets = ip.split(".");
    if (
      octets.length !== 4 ||
      octets.some((n) => !/^(0|[1-9][0-9]{0,2})$/.test(n) || Number(n) > 255)
    )
      return null;
    for (const octet of octets)
      address = (address << 8n) | BigInt(Number(octet));
  }
  address = (address >> BigInt(width - bits)) << BigInt(width - bits);
  if (width === 32)
    return (
      [24n, 16n, 8n, 0n]
        .map((shift) => String((address >> shift) & 255n))
        .join(".") + `/${bits}`
    );
  const groups = Array.from({ length: 8 }, (_, i) =>
    Number((address >> BigInt((7 - i) * 16)) & 65535n).toString(16),
  );
  let best = -1,
    length = 1;
  for (let i = 0; i < 8; ) {
    if (groups[i] !== "0") {
      i++;
      continue;
    }
    let j = i;
    while (j < 8 && groups[j] === "0") j++;
    if (j - i > length) {
      best = i;
      length = j - i;
    }
    i = j;
  }
  const text =
    best < 0
      ? groups.join(":")
      : groups.slice(0, best).join(":") +
        "::" +
        groups.slice(best + length).join(":");
  return text + `/${bits}`;
}
export function parseSourceCIDRDraft(text: string): string[] | null {
  if (text.length > 8192) return null;
  const values = text
    .split(/\r?\n/)
    .map((v) => v.trim())
    .filter(Boolean);
  if (values.length > 64) return null;
  const normalized = values.map(normalizeSourceCIDR);
  if (
    normalized.some((v) => v === null) ||
    new Set(normalized).size !== values.length
  )
    return null;
  return normalized as string[];
}
export function readKeySourcePolicy(raw: unknown): KeySourcePolicy | null {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const v = raw as Record<string, unknown>,
    fields = ["id", "source", "allowed_source_cidrs", "version", "enabled"];
  if (
    Object.keys(v).length !== fields.length ||
    !fields.every((k) => Object.hasOwn(v, k)) ||
    typeof v.id !== "string" ||
    (v.source === "yaml"
      ? v.id.length === 0
      : !/^[a-z][a-z0-9_-]{1,63}$/.test(v.id)) ||
    !["yaml", "console"].includes(v.source as string) ||
    typeof v.enabled !== "boolean" ||
    !Number.isSafeInteger(v.version) ||
    (v.version as number) < 0 ||
    (v.source === "yaml" && v.version !== 0) ||
    !Array.isArray(v.allowed_source_cidrs) ||
    v.allowed_source_cidrs.length > 64 ||
    v.allowed_source_cidrs.some(
      (c) => typeof c !== "string" || normalizeSourceCIDR(c) !== c,
    ) ||
    new Set(v.allowed_source_cidrs).size !== v.allowed_source_cidrs.length
  )
    return null;
  return {
    ...v,
    allowed_source_cidrs: [...v.allowed_source_cidrs],
  } as KeySourcePolicy;
}
