import type { ProviderNetwork } from "./api";
import {
  matchingParameterCatalog,
  type ProviderNetworkDefinition,
} from "./parameterCatalog.ts";
import { normalizeSourceCIDR } from "./keySourcePolicy.ts";
const record = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
export const networkSlots = [
  "ca_file_env",
  "client_cert_file_env",
  "client_key_file_env",
  "proxy_url_env",
] as const;
export type NetworkReferences = Record<(typeof networkSlots)[number], string[]>;
export type NetworkFacts = {
  configured: boolean;
  source: "global" | "yaml" | "console";
  inherits_global: boolean;
  ca_configured: boolean;
  mtls_configured: boolean;
  proxy_configured: boolean;
  no_proxy_rules: number;
  operational_enabled: boolean;
};
export function providerNetworkDefinition(
  v: unknown,
): ProviderNetworkDefinition | null {
  if (
    !record(v) ||
    (v.version !== 21 &&
      v.version !== 22 &&
      v.version !== 23 &&
      v.version !== 24 &&
      v.version !== 25 &&
      v.version !== 26 &&
      v.version !== 27) ||
    !matchingParameterCatalog(v) ||
    !Array.isArray(v.parameters)
  )
    return null;
  const d = v.parameters.find(
    (v) => record(v) && v.kind === "provider_network",
  );
  return d ? (structuredClone(d) as ProviderNetworkDefinition) : null;
}
export function readNetworkReferences(
  v: unknown,
  d: ProviderNetworkDefinition,
  max: number,
): NetworkReferences | null {
  if (
    !record(v) ||
    Object.keys(v).length !== networkSlots.length ||
    !networkSlots.every((k) => Object.hasOwn(v, k))
  )
    return null;
  const out = {} as NetworkReferences;
  for (const k of networkSlots) {
    const a = v[k];
    if (
      !Array.isArray(a) ||
      a.length > max ||
      new Set(a).size !== a.length ||
      a.some(
        (s) =>
          typeof s !== "string" ||
          !s ||
          new TextEncoder().encode(s).length > d.reference_max_bytes ||
          new RegExp(d.reference_pattern).exec(s)?.[0] !== s,
      )
    )
      return null;
    out[k] = [...a];
  }
  return out;
}
/** Boot-admitted proxy pool IDs a profile may require. */
export function readProxyPools(v: unknown): string[] | null {
  if (v === undefined) return [];
  if (
    !Array.isArray(v) ||
    v.length > 32 ||
    new Set(v).size !== v.length ||
    v.some((s) => typeof s !== "string" || !/^[a-z][a-z0-9_-]{1,63}$/.test(s))
  )
    return null;
  return [...v];
}
export function readNetworkAccess(
  v: unknown,
  d: ProviderNetworkDefinition | null,
): {
  write: boolean;
  references: NetworkReferences | null;
  pools: string[];
} {
  const denied = { write: false, references: null, pools: [] };
  if (!d || !record(v)) return denied;
  if (v.write === false && Object.keys(v).length === 1) return denied;
  const keys = Object.hasOwn(v, "proxy_pools") ? 3 : 2;
  if (
    v.write !== true ||
    Object.keys(v).length !== keys ||
    !Object.hasOwn(v, "global_references")
  )
    return denied;
  const references = readNetworkReferences(v.global_references, d, 1);
  const pools = readProxyPools(v.proxy_pools);
  return references && pools ? { write: true, references, pools } : denied;
}
function literalIP(v: string): string | null {
  if (v.includes(":")) {
    if (!/^[a-fA-F0-9:.]+$/.test(v)) return null;
    let ip: string;
    try {
      ip = new URL(`http://[${v}]/`).hostname.slice(1, -1);
    } catch {
      return null;
    }
    if (ip.startsWith("::ffff:")) {
      const a = ip.slice(7).split(":");
      if (a.length !== 2) return null;
      const n = parseInt(a[0], 16) * 65536 + parseInt(a[1], 16);
      return [24, 16, 8, 0]
        .map((s) => String(Math.floor(n / 2 ** s) % 256))
        .join(".");
    }
    return normalizeSourceCIDR(ip + "/128")?.split("/")[0] ?? null;
  }
  return normalizeSourceCIDR(v + "/32")?.split("/")[0] ?? null;
}
export function normalizeNoProxy(v: string, maxBytes = 256): string | null {
  if (
    !v ||
    new TextEncoder().encode(v).length > maxBytes ||
    v.trim() !== v ||
    /[@?#*\\%\s]/.test(v)
  )
    return null;
  if (v.includes("/")) {
    const n = normalizeSourceCIDR(v);
    if (!n) return null;
    const [ip, bits] = v.split("/"),
      whole = literalIP(ip);
    if (!whole || `${whole}/${bits}` !== n) return null;
    return n;
  }
  const ip = literalIP(v);
  if (ip) return ip;
  let host = v,
    port = "";
  if (v.includes(":")) {
    const match = v.startsWith("[")
      ? /^\[([^\]]+)\]:([0-9]+)$/.exec(v)
      : /^([^:]+):([0-9]+)$/.exec(v);
    if (!match) return null;
    host = match[1];
    const n = Number(match[2]);
    if (!Number.isSafeInteger(n) || n < 1 || n > 65535) return null;
    port = String(n);
  }
  const address = literalIP(host);
  if (address) host = address;
  else {
    host = host.toLowerCase();
    const dns = host.startsWith(".") ? host.slice(1) : host;
    if (
      !dns ||
      dns.length > 253 ||
      dns
        .split(".")
        .some(
          (l) =>
            !l || l.length > 63 || !/^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/.test(l),
        )
    )
      return null;
  }
  return port
    ? `${host.includes(":") ? "[" + host + "]" : host}:${port}`
    : host;
}
export function networkProfileError(
  v: unknown,
  d: ProviderNetworkDefinition | null,
  refs: NetworkReferences | null,
  pools: readonly string[] = [],
): string {
  if (v === null) return "";
  if (!d || !refs)
    return "Network metadata or admitted references are unavailable. Reload the console before editing.";
  if (
    !record(v) ||
    Object.keys(v).some(
      (k) => !d.fields.includes(k as never) && k !== "proxy_pool",
    )
  )
    return "Unsupported provider network profile.";
  if (Object.hasOwn(v, "proxy_pool")) {
    if (typeof v.proxy_pool !== "string" || !pools.includes(v.proxy_pool))
      return "Select a proxy pool admitted at startup.";
    if (v.proxy_url_env || (Array.isArray(v.no_proxy) && v.no_proxy.length))
      return "A required proxy pool cannot be combined with a single proxy or no-proxy rules.";
  }
  for (const k of networkSlots) {
    if (
      Object.hasOwn(v, k) &&
      (typeof v[k] !== "string" ||
        (v[k] !== "" && !refs[k].includes(v[k] as string)))
    )
      return "Select a reference admitted at startup for this provider and slot.";
  }
  if (!!v.client_cert_file_env !== !!v.client_key_file_env)
    return "Select both the client certificate and client key references.";
  if (Object.hasOwn(v, "no_proxy")) {
    const a = v.no_proxy;
    if (!Array.isArray(a) || a.length > d.no_proxy.max_items)
      return "Too many no-proxy rules.";
    const normalized = a.map((s) =>
      typeof s === "string" ? normalizeNoProxy(s, d.no_proxy.max_bytes) : null,
    );
    if (
      normalized.some((s) => s === null) ||
      new Set(normalized).size !== a.length
    )
      return "Use unique literal hosts, subdomain suffixes, IP addresses or network CIDRs; ports are optional for hosts and addresses.";
  }
  return "";
}
export function readNetworkFacts(
  v: unknown,
  enabled: boolean,
): NetworkFacts | null {
  const keys = [
    "configured",
    "source",
    "inherits_global",
    "ca_configured",
    "mtls_configured",
    "proxy_configured",
    "no_proxy_rules",
    "operational_enabled",
  ];
  if (
    !record(v) ||
    Object.keys(v).length !== keys.length ||
    !keys.every((k) => Object.hasOwn(v, k)) ||
    keys
      .filter((k) => !["source", "no_proxy_rules"].includes(k))
      .some((k) => typeof v[k] !== "boolean") ||
    !["global", "yaml", "console"].includes(v.source as string) ||
    v.configured === v.inherits_global ||
    (v.source === "global") !== v.inherits_global ||
    !Number.isSafeInteger(v.no_proxy_rules) ||
    Number(v.no_proxy_rules) < 0 ||
    Number(v.no_proxy_rules) > 64 ||
    v.operational_enabled !== (!v.configured || enabled)
  )
    return null;
  return structuredClone(v) as NetworkFacts;
}
export function readNetworkEditor(
  p: unknown,
  d: ProviderNetworkDefinition,
  enabled: boolean,
  pools: readonly string[] = [],
): {
  profile: ProviderNetwork | null;
  references: NetworkReferences;
  facts: NetworkFacts;
} | null {
  if (!record(p) || !Object.hasOwn(p, "network")) return null;
  const facts = readNetworkFacts(p.network_policy, enabled),
    references = readNetworkReferences(p.network_references, d, 2);
  if (
    !facts ||
    !references ||
    networkProfileError(p.network, d, references, pools) ||
    (p.network !== null) !== facts.configured
  )
    return null;
  const n = p.network as ProviderNetwork | null;
  if (
    n &&
    (!!n.ca_file_env !== facts.ca_configured ||
      !!n.client_cert_file_env !== facts.mtls_configured ||
      !!(n.proxy_url_env || n.proxy_pool) !== facts.proxy_configured ||
      (n.no_proxy?.length ?? 0) !== facts.no_proxy_rules)
  )
    return null;
  return { profile: structuredClone(n), references, facts };
}
export function networkPayload(
  dirty: boolean,
  profile: ProviderNetwork | null,
  d: ProviderNetworkDefinition | null,
  refs: NetworkReferences | null,
  pools: readonly string[] = [],
): { network?: ProviderNetwork | null } {
  if (!dirty) return {};
  const error = networkProfileError(profile, d, refs, pools);
  if (error) throw Error(error);
  if (profile === null) return { network: null };
  const out = structuredClone(profile);
  if (out.no_proxy)
    out.no_proxy = out.no_proxy.map(
      (v) => normalizeNoProxy(v, d!.no_proxy.max_bytes)!,
    );
  return { network: out };
}
