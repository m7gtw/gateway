import type { Model, PassthroughPolicy } from "./api";
import {
  matchingParameterCatalog,
  type PassthroughDefinition,
} from "./parameterCatalog.ts";
import {
  configuredModelPolicy,
  modelPolicySource,
} from "./modelSystemPrompt.ts";
const record = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
export function passthroughDefinition(
  v: unknown,
): PassthroughDefinition | null {
  if (
    !record(v) ||
    (v.version !== 22 &&
      v.version !== 23 &&
      v.version !== 24 &&
      v.version !== 25 &&
      v.version !== 26 &&
      v.version !== 27) ||
    !matchingParameterCatalog(v) ||
    !Array.isArray(v.parameters)
  )
    return null;
  const p = v.parameters.find(
    (p) => record(p) && p.kind === "provider_passthrough",
  );
  return p ? (structuredClone(p) as PassthroughDefinition) : null;
}
export function passthroughAccess(v: unknown): {
  write: boolean;
  usage_write: boolean;
} {
  if (
    !record(v) ||
    Object.keys(v).length !== 2 ||
    typeof v.write !== "boolean" ||
    typeof v.usage_write !== "boolean" ||
    (v.usage_write && !v.write)
  )
    return { write: false, usage_write: false };
  return { write: v.write, usage_write: v.usage_write };
}
export function validPassthroughPath(v: unknown, max = 2048): boolean {
  if (
    typeof v !== "string" ||
    v.length < 1 ||
    v.length > max ||
    !v.startsWith("/") ||
    v.includes("//") ||
    /[^\x21-\x7e]|[%\\?#]/.test(v)
  )
    return false;
  return !v.split("/").some((s) => s === "." || s === "..");
}
export function validPassthroughQueryName(v: unknown, max = 64): boolean {
  if (
    typeof v !== "string" ||
    new TextEncoder().encode(v).length > max ||
    /^[A-Za-z][A-Za-z0-9_.-]*$/.exec(v)?.[0] !== v
  )
    return false;
  const n = v.toLowerCase().replaceAll("-", "").replaceAll("_", "");
  return ![
    "authorization",
    "authentication",
    "apikey",
    "accesskey",
    "secret",
    "token",
    "credential",
    "password",
    "cookie",
    "forwarded",
    "realip",
    "proxy",
    "connection",
    "upgrade",
    "transferencoding",
    "trailer",
    "host",
    "signature",
    "sig",
    "key",
    "auth",
    "contentlength",
    "acceptencoding",
  ].some((s) => n.includes(s));
}
export function passthroughPolicyError(
  p: unknown,
  d: PassthroughDefinition | null,
  protocol?: string,
): string {
  if (p === undefined) return "";
  if (!d)
    return "Passthrough metadata is unavailable; reload with a compatible console before editing.";
  if (
    !record(p) ||
    Object.keys(p).some(
      (k) =>
        ![
          "method",
          "upstream_path",
          "include_subpath",
          "usage_profile",
          "allowed_query_params",
          "client_keepalive",
        ].includes(k),
    ) ||
    typeof p.method !== "string" ||
    !d.method.values.includes(p.method as never) ||
    !validPassthroughPath(p.upstream_path, d.upstream_path.maximum_bytes) ||
    (Object.hasOwn(p, "include_subpath") &&
      typeof p.include_subpath !== "boolean") ||
    (Object.hasOwn(p, "client_keepalive") &&
      typeof p.client_keepalive !== "boolean") ||
    (Object.hasOwn(p, "usage_profile") &&
      !d.usage_profile.values.includes(p.usage_profile as never))
  )
    return "Select one supported method and a rooted upstream path without a URL, query, fragments or path traversal.";
  const usage = p.usage_profile ?? d.usage_profile.default;
  if (
    protocol &&
    usage !== "none" &&
    ((String(usage).startsWith("openai_") && protocol !== "openai") ||
      (usage === "anthropic_messages" && protocol !== "anthropic") ||
      (usage === "gemini_generate_content" && protocol !== "gemini"))
  )
    return "Select a usage decoder compatible with this provider protocol.";
  if (Object.hasOwn(p, "allowed_query_params")) {
    const a = p.allowed_query_params;
    if (
      !Array.isArray(a) ||
      a.length > d.allowed_query_params.maximum_items ||
      new Set(a).size !== a.length ||
      a.some(
        (v) =>
          !validPassthroughQueryName(
            v,
            d.allowed_query_params.maximum_name_bytes,
          ),
      )
    )
      return "Use unique bounded query names; credential, identity, hop-by-hop and tracing controls are forbidden.";
  }
  return "";
}
export function passthroughModelError(
  m: Model,
  d: PassthroughDefinition | null,
  protocol?: string,
): string {
  if (m.passthrough === undefined && !m.capabilities?.includes("passthrough"))
    return "";
  if (!d || new RegExp(d.alias_pattern).exec(m.id)?.[0] !== m.id)
    return "A passthrough alias needs a safe ASCII ID and current typed metadata.";
  if (
    m.capabilities?.length !== 1 ||
    m.capabilities[0] !== "passthrough" ||
    m.targets.length !== 1 ||
    !m.passthrough
  )
    return "A passthrough alias requires only the passthrough capability, one target and one native action policy.";
  if (
    m.auto_route ||
    m.system_prompt ||
    m.cache ||
    m.semantic_cache ||
    m.retry ||
    m.context_window_fallback ||
    m.content_policy_fallback ||
    m.routing_strategy ||
    m.latency_routing ||
    m.adaptive_routing ||
    m.affinity ||
    m.canary ||
    m.unsupported_parameters ||
    m.stream_usage
  )
    return "Remove incompatible prompt, cache, retry, fallback or transformation policies before selecting a native action.";
  const t = m.targets[0];
  if (
    t.api ||
    Object.keys(t.paths ?? {}).length ||
    Object.keys(t.request_defaults ?? {}).length ||
    Object.keys(t.request_overrides ?? {}).length ||
    t.drop_parameters?.length ||
    t.drop_presets?.length ||
    t.thinking_mode ||
    t.max_output_tokens ||
    t.max_input_tokens ||
    t.max_input_tokens_margin_percent !== undefined ||
    t.prompt_cache
  )
    return "Remove target model rewrites, prompt transforms and inference-only limits before selecting a native action.";
  return passthroughPolicyError(m.passthrough, d, protocol);
}
export function passthroughMutationError(
  m: Model,
  models: readonly Model[],
  cap: unknown,
  d: PassthroughDefinition | null,
): string {
  const before = configuredModelPolicy(m.id, models)?.passthrough,
    after = modelPolicySource(m, models)?.passthrough,
    a = passthroughAccess(cap);
  if ((before || after) && (!d || !a.write))
    return "Passthrough configuration is read only for this permission or license.";
  if (
    [before, after].some(
      (p) => p && (p.usage_profile ?? d?.usage_profile.default) !== "none",
    ) &&
    !a.usage_write
  )
    return "Passthrough usage configuration is read only for this permission or license.";
  return "";
}
export function newPassthroughPolicy(
  d: PassthroughDefinition,
): PassthroughPolicy {
  return {
    method: d.method.creation_preset,
    upstream_path: "",
    include_subpath: d.include_subpath.default,
    usage_profile: d.usage_profile.default,
    allowed_query_params: [...d.allowed_query_params.default],
  };
}
