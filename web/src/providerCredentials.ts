import type { Config, ProviderCredentialView } from "./api";
import {
  matchingParameterCatalog,
  type ProviderCredentialPoolDefinition,
} from "./parameterCatalog.ts";

export type CredentialDraft = {
  id: string;
  weight: string;
  cooldown: string;
  disabled: boolean;
  secret: string;
  existing: boolean;
  weightSource?: string;
  cooldownSource?: string;
  credentialSource?: string;
  configured?: boolean;
};
export type ProviderPoolDraft = {
  entries: CredentialDraft[];
  primary: string;
  statuses: string;
  maxBody: string;
  source?: string;
  statusesSource?: string;
  bodySource?: string;
};
export type ProviderPoolView = {
  entries: ProviderCredentialView[];
  primary: string;
  statuses: number[];
  maxBody: number;
  source: "yaml" | "console";
  statusesSource: "default" | "yaml" | "console";
  bodySource: "default" | "yaml" | "console";
};
const record = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const source = (v: unknown) =>
  v === "default" || v === "yaml" || v === "console";
const integer = (v: unknown, min: number, max: number): v is number =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= min && v <= max;
function milliseconds(value: string): number | null {
  if (!value || value.length > 64) return null;
  const units: Record<string, bigint> = {
    h: 3600000n,
    m: 60000n,
    s: 1000n,
    ms: 1n,
  };
  let total = 0n,
    pos = 0;
  for (const match of value.matchAll(/(\d+(?:\.\d+)?)(ms|h|m|s)/g)) {
    if (match.index !== pos) return null;
    const [whole, fraction = ""] = match[1].split(".");
    const scale = 10n ** BigInt(fraction.length),
      product =
        (BigInt(whole) * scale + BigInt(fraction || "0")) * units[match[2]];
    if (product % scale !== 0n) return null;
    total += product / scale;
    pos += match[0].length;
  }
  return pos === value.length && total <= BigInt(Number.MAX_SAFE_INTEGER)
    ? Number(total)
    : null;
}

export function readProviderPoolDefinition(
  catalog: unknown,
): ProviderCredentialPoolDefinition | null {
  if (
    !record(catalog) ||
    (catalog.version !== 13 &&
      catalog.version !== 14 &&
      catalog.version !== 15 &&
      catalog.version !== 16 &&
      catalog.version !== 17 &&
      catalog.version !== 18 &&
      catalog.version !== 19 &&
      catalog.version !== 20 &&
      catalog.version !== 21 &&
      catalog.version !== 22 &&
      catalog.version !== 23 &&
      catalog.version !== 24 &&
      catalog.version !== 25 &&
      catalog.version !== 26 &&
      catalog.version !== 27) ||
    !matchingParameterCatalog(catalog) ||
    !Array.isArray(catalog.parameters)
  )
    return null;
  const found = catalog.parameters.find(
    (v) => record(v) && v.kind === "provider_credential_pool",
  );
  return found
    ? (structuredClone(found) as ProviderCredentialPoolDefinition)
    : null;
}
// The pool view of one entry of config.providers, by id: the console reads the
// pool fields (primary_credential_id, credential_cooldown_statuses and
// credential_selection_max_body_bytes) from the providers list the API serves.
export function findProviderPoolView(
  providers: unknown,
  id: string,
  policy: ProviderCredentialPoolDefinition,
): ProviderPoolView | null {
  if (!Array.isArray(providers)) return null;
  return readProviderPoolView(
    providers.find((p) => record(p) && p.id === id),
    policy,
  );
}
export function readProviderPoolView(
  provider: unknown,
  policy: ProviderCredentialPoolDefinition,
): ProviderPoolView | null {
  if (
    !record(provider) ||
    !Array.isArray(provider.credentials) ||
    !provider.credentials.length ||
    provider.credentials.length > policy.max_entries ||
    typeof provider.primary_credential_id !== "string" ||
    (provider.credential_pool_source !== "yaml" &&
      provider.credential_pool_source !== "console") ||
    !Array.isArray(provider.credential_cooldown_statuses) ||
    provider.credential_cooldown_statuses.length >
      policy.cooldown_statuses.max_items ||
    !source(provider.credential_cooldown_statuses_source) ||
    !source(provider.credential_selection_max_body_bytes_source) ||
    !integer(
      provider.credential_selection_max_body_bytes,
      policy.selection_max_body_bytes.minimum,
      policy.selection_max_body_bytes.maximum,
    )
  )
    return null;
  const ids = new Set<string>(),
    entries: ProviderCredentialView[] = [];
  for (const raw of provider.credentials) {
    if (
      !record(raw) ||
      Object.keys(raw).length !== 8 ||
      ![
        "id",
        "weight",
        "weight_source",
        "cooldown",
        "cooldown_source",
        "disabled",
        "credential_configured",
        "credential_source",
      ].every((k) => Object.hasOwn(raw, k)) ||
      typeof raw.id !== "string" ||
      !new RegExp(policy.credential_id_pattern).test(raw.id) ||
      ids.has(raw.id) ||
      !integer(raw.weight, policy.weight.minimum, policy.weight.maximum) ||
      !source(raw.weight_source) ||
      !source(raw.cooldown_source) ||
      typeof raw.cooldown !== "string" ||
      typeof raw.disabled !== "boolean" ||
      typeof raw.credential_configured !== "boolean" ||
      !["yaml", "console", "unconfigured"].includes(
        String(raw.credential_source),
      )
    )
      return null;
    const duration = milliseconds(raw.cooldown),
      max = milliseconds(policy.cooldown.maximum);
    if (duration === null || max === null || duration < 0 || duration > max)
      return null;
    if (
      (raw.weight_source === "default" &&
        raw.weight !== policy.weight.default) ||
      (raw.cooldown_source === "default" &&
        duration !== milliseconds(policy.cooldown.default)) ||
      (raw.credential_source === "unconfigured" && raw.credential_configured)
    )
      return null;
    ids.add(raw.id);
    entries.push({ ...raw } as ProviderCredentialView);
  }
  if (!ids.has(provider.primary_credential_id)) return null;
  const statuses = provider.credential_cooldown_statuses;
  if (
    statuses.some(
      (v) =>
        !integer(
          v,
          policy.cooldown_statuses.minimum,
          policy.cooldown_statuses.maximum,
        ),
    ) ||
    new Set(statuses).size !== statuses.length
  )
    return null;
  if (
    (provider.credential_cooldown_statuses_source === "default" &&
      JSON.stringify(statuses) !==
        JSON.stringify(policy.cooldown_statuses.default)) ||
    (provider.credential_selection_max_body_bytes_source === "default" &&
      provider.credential_selection_max_body_bytes !==
        policy.selection_max_body_bytes.default)
  )
    return null;
  return {
    entries,
    primary: provider.primary_credential_id,
    statuses: [...statuses],
    maxBody: provider.credential_selection_max_body_bytes,
    source: provider.credential_pool_source,
    statusesSource:
      provider.credential_cooldown_statuses_source as ProviderPoolView["statusesSource"],
    bodySource:
      provider.credential_selection_max_body_bytes_source as ProviderPoolView["bodySource"],
  };
}
export function providerPoolDraft(view: ProviderPoolView): ProviderPoolDraft {
  return {
    entries: view.entries.map((v) => ({
      id: v.id,
      weight: String(v.weight),
      cooldown: v.cooldown,
      disabled: v.disabled,
      secret: "",
      existing: true,
      weightSource: v.weight_source,
      cooldownSource: v.cooldown_source,
      credentialSource: v.credential_source,
      configured: v.credential_configured,
    })),
    primary: view.primary,
    statuses: view.statuses.join(", "),
    maxBody: String(view.maxBody),
    source: view.source,
    statusesSource: view.statusesSource,
    bodySource: view.bodySource,
  };
}
export function newProviderCredential(
  policy: ProviderCredentialPoolDefinition,
): CredentialDraft {
  return {
    id: "",
    weight: String(policy.weight.default),
    cooldown: policy.cooldown.default,
    disabled: false,
    secret: "",
    existing: false,
  };
}
export function providerPoolPayload(
  draft: ProviderPoolDraft,
  policy: ProviderCredentialPoolDefinition,
) {
  const num = (s: string, min: number, max: number) =>
    /^(0|[1-9][0-9]*)$/.test(s) && integer(Number(s), min, max)
      ? Number(s)
      : null;
  if (!draft.entries.length || draft.entries.length > policy.max_entries)
    throw Error(
      "A pool requires one or more credentials within its published limit.",
    );
  const ids = new Set<string>(),
    secrets: Record<string, string> = {};
  const credentials = draft.entries.map((v) => {
    const weight = num(v.weight, policy.weight.minimum, policy.weight.maximum),
      duration = milliseconds(v.cooldown),
      max = milliseconds(policy.cooldown.maximum);
    if (
      !new RegExp(policy.credential_id_pattern).test(v.id) ||
      ids.has(v.id) ||
      weight === null ||
      duration === null ||
      max === null ||
      duration > max ||
      duration < 0
    )
      throw Error(
        "Review credential IDs, weights and whole-millisecond cooldowns.",
      );
    const size = new TextEncoder().encode(v.secret).length;
    if (
      v.secret &&
      (size < policy.secret.minimum_bytes ||
        size > policy.secret.maximum_bytes ||
        /[\u0000-\u0008\u000a-\u001f\u007f]/.test(v.secret))
    )
      throw Error("A credential secret exceeds its published bounds.");
    if (!v.existing && !v.secret)
      throw Error("New credentials need a fresh API key.");
    if (v.secret) secrets[v.id] = v.secret;
    ids.add(v.id);
    return { id: v.id, weight, cooldown: v.cooldown, disabled: v.disabled };
  });
  const statuses = draft.statuses.trim()
    ? draft.statuses
        .split(",")
        .map((v) =>
          num(
            v.trim(),
            policy.cooldown_statuses.minimum,
            policy.cooldown_statuses.maximum,
          ),
        )
    : [];
  const body = num(
    draft.maxBody,
    policy.selection_max_body_bytes.zero_selects_default
      ? 0
      : policy.selection_max_body_bytes.minimum,
    policy.selection_max_body_bytes.maximum,
  );
  if (
    !ids.has(draft.primary) ||
    statuses.length > policy.cooldown_statuses.max_items ||
    statuses.some((v) => v === null) ||
    new Set(statuses).size !== statuses.length ||
    body === null ||
    (body !== 0 && body < policy.selection_max_body_bytes.minimum)
  )
    throw Error(
      "Review the primary, cooldown statuses and selection body limit.",
    );
  return {
    provider: {
      credentials,
      primary_credential_id: draft.primary,
      credential_cooldown_statuses: statuses as number[],
      credential_selection_max_body_bytes: body,
    },
    credential_secrets: secrets,
  };
}
export function readProviderCredentialAccess(value: unknown): {
  pool_write: boolean;
  cooldown_write: boolean;
} {
  if (
    !record(value) ||
    Object.keys(value).length !== 2 ||
    typeof value.pool_write !== "boolean" ||
    typeof value.cooldown_write !== "boolean" ||
    !Object.hasOwn(value, "pool_write") ||
    !Object.hasOwn(value, "cooldown_write") ||
    (value.cooldown_write && !value.pool_write)
  )
    return { pool_write: false, cooldown_write: false };
  return { pool_write: value.pool_write, cooldown_write: value.cooldown_write };
}
export function poolCooldownIsCustom(
  value: string,
  policy: ProviderCredentialPoolDefinition,
) {
  return milliseconds(value) !== milliseconds(policy.cooldown.default);
}
export function poolCooldownIsPositive(value: string) {
  const d = milliseconds(value);
  return d !== null && d > 0;
}
export function providerPoolAccess(
  config: Config | null | undefined,
  csrf: string,
) {
  return JSON.stringify([
    readProviderCredentialAccess(config?.provider_credential_access),
    config?.admin_user_id,
    config?.admin_role,
    config?.permissions,
    config?.features.provider_management,
    config?.features.provider_credential_pools,
    config?.features.provider_credential_cooldowns,
    csrf,
  ]);
}
