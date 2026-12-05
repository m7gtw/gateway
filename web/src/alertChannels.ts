import { managedDurationNanoseconds } from "./managedPolicy.ts";

export type AlertDigestPolicy = {
  enabled: boolean;
  interval?: string;
  max_alerts?: number;
};
export const defaultAlertDigest = Object.freeze({
  enabled: false,
  interval: "24h",
  max_alerts: 100,
});
export function effectiveAlertDigest(policy?: AlertDigestPolicy) {
  return {
    enabled: policy?.enabled ?? false,
    interval: policy?.interval || defaultAlertDigest.interval,
    max_alerts: policy?.max_alerts || defaultAlertDigest.max_alerts,
  };
}
export function alertDigestProblem(policy?: AlertDigestPolicy): string {
  if (policy === undefined) return "";
  if (!policy || typeof policy !== "object" || Array.isArray(policy))
    return "Digest policy must be an object.";
  if (typeof policy.enabled !== "boolean")
    return "Digest enabled must be true or false.";
  if (policy.interval !== undefined && typeof policy.interval !== "string")
    return "Digest interval must be from 1m through 168h.";
  if (
    policy.max_alerts !== undefined &&
    (!Number.isInteger(policy.max_alerts) ||
      !Number.isFinite(policy.max_alerts))
  )
    return "Digest maximum alerts must be a whole number from 1 through 500.";
  const effective = effectiveAlertDigest(policy);
  const interval = managedDurationNanoseconds(effective.interval);
  if (
    interval === null ||
    interval < 60_000_000_000n ||
    interval > 604_800_000_000_000n ||
    interval % 1_000_000_000n !== 0n
  )
    return "Digest interval must be from 1m through 168h.";
  if (
    !Number.isInteger(effective.max_alerts) ||
    effective.max_alerts < 1 ||
    effective.max_alerts > 500
  )
    return "Digest maximum alerts must be a whole number from 1 through 500.";
  return "";
}

export type AlertChannelDraft = {
  id: string;
  name: string;
  kind: "webhook" | "slack" | "teams" | "email" | "pagerduty";
  events: string[];
  disabled: boolean;
  url: string;
  signing_secret: string;
  clear_signing_secret: boolean;
  // A rotation keeps the stored secret signing next to the new one for the
  // configured overlap; ending the overlap stops the previous secret now.
  rotate_signing_secret?: boolean;
  end_signing_overlap?: boolean;
  digest?: AlertDigestPolicy;
  // Who may attach the channel to their own alert rules, as comma
  // separated IDs; they apply only with the alert_rule event.
  rule_organizations?: string;
  rule_teams?: string;
  // The webhook's own headers (alert_webhook_headers):
  // a plain value, or the name of the environment variable that holds a
  // secret one, which is never shown.
  headers?: AlertHeaderDraft[];
};

export type AlertHeaderDraft = {
  name: string;
  source: "value" | "env";
  value: string;
};

export type AlertHeader = { name: string; value?: string; value_env?: string };

const headerName = /^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,64}$/;
const reservedHeaders = [
  "content-type",
  "content-length",
  "content-encoding",
  "host",
  "user-agent",
  "idempotency-key",
  "traceparent",
  "tracestate",
  "baggage",
  "connection",
  "keep-alive",
  "transfer-encoding",
  "te",
  "trailer",
  "upgrade",
  "expect",
  "proxy-connection",
  "cookie",
];

// secretHeader mirrors the gateway: a credential-like name takes an
// environment variable, never a plain value the API would show.
export function secretHeader(name: string): boolean {
  const lower = name.toLowerCase();
  return (
    lower === "authorization" ||
    lower === "proxy-authorization" ||
    [
      "token",
      "secret",
      "key",
      "auth",
      "password",
      "signature",
      "session",
      "credential",
    ].some((w) => lower.includes(w))
  );
}

// alertHeaderProblem explains the first header the gateway would refuse.
export function alertHeaderProblem(
  headers: AlertHeaderDraft[] | undefined,
  max = 10,
): string {
  const list = headers ?? [];
  if (list.length > max) return `At most ${max} headers.`;
  const seen = new Set<string>();
  for (const h of list) {
    const lower = h.name.trim().toLowerCase();
    if (!headerName.test(h.name.trim()))
      return "A header name is 1 to 64 letters, digits or - _ . without spaces.";
    if (seen.has(lower)) return `Header ${h.name} is repeated.`;
    seen.add(lower);
    if (reservedHeaders.includes(lower) || lower.startsWith("x-gateway-"))
      return `${h.name} is set by the gateway or by HTTP and cannot be replaced.`;
    if (!h.value.trim()) return `Header ${h.name} needs a value.`;
    if (
      h.source === "env" &&
      !/^[A-Za-z_][A-Za-z0-9_]{0,127}$/.test(h.value.trim())
    )
      return `Header ${h.name}: enter an environment variable name.`;
    if (h.source === "value" && secretHeader(lower))
      return `${h.name} carries a credential: choose Environment variable and name the variable that holds it.`;
    if (h.source === "value" && !/^[\t\x20-\x7e]{1,1024}$/.test(h.value))
      return `Header ${h.name}: up to 1024 visible ASCII characters, no line breaks.`;
  }
  return "";
}

export function alertHeadersPayload(
  headers: AlertHeaderDraft[] | undefined,
): AlertHeader[] {
  return (headers ?? []).map((h) =>
    h.source === "env"
      ? { name: h.name.trim(), value_env: h.value.trim() }
      : { name: h.name.trim(), value: h.value.trim() },
  );
}

export function alertHeaderDrafts(
  headers: AlertHeader[] | undefined,
): AlertHeaderDraft[] {
  return (headers ?? []).map((h) =>
    h.value_env
      ? { name: h.name, source: "env", value: h.value_env }
      : { name: h.name, source: "value", value: h.value ?? "" },
  );
}

function ruleOwners(raw?: string): string[] {
  return (raw ?? "")
    .split(",")
    .map((v) => v.trim())
    .filter(Boolean);
}

// alertChannelPayload sends secrets only when typed: an empty URL keeps the
// stored one, and signing secrets apply only to generic webhooks.
export function alertChannelPayload(d: AlertChannelDraft, version: number) {
  const digestProblem = alertDigestProblem(d.digest);
  if (digestProblem) throw new Error(digestProblem);
  const headerProblem =
    d.kind === "webhook" ? alertHeaderProblem(d.headers) : "";
  if (headerProblem) throw new Error(headerProblem);
  const body: Record<string, unknown> = {
    version,
    channel: {
      id: d.id,
      name: d.name.trim(),
      kind: d.kind,
      events: d.events,
      disabled: d.disabled,
      ...(d.digest === undefined ? {} : { digest: { ...d.digest } }),
      ...(d.events.includes("alert_rule") &&
      ruleOwners(d.rule_organizations).length
        ? { rule_organizations: ruleOwners(d.rule_organizations) }
        : {}),
      ...(d.events.includes("alert_rule") && ruleOwners(d.rule_teams).length
        ? { rule_teams: ruleOwners(d.rule_teams) }
        : {}),
      ...(d.kind === "webhook" && d.headers?.length
        ? { headers: alertHeadersPayload(d.headers) }
        : {}),
    },
  };
  if (d.url.trim()) body.url = d.url.trim();
  if (d.kind === "webhook" && d.signing_secret) {
    body.signing_secret = d.signing_secret;
    if (d.rotate_signing_secret) body.rotate_signing_secret = true;
  } else if (d.kind === "webhook" && d.clear_signing_secret)
    body.clear_signing_secret = true;
  else if (d.kind === "webhook" && d.end_signing_overlap)
    body.end_signing_overlap = true;
  return body;
}

export function alertURLProblem(
  raw: string,
  isNew: boolean,
  kind: AlertChannelDraft["kind"] = "webhook",
): string {
  const value = raw.trim();
  if (!value) return isNew ? "A URL is required" : "";
  if (kind === "email") {
    try {
      const u = new URL(value);
      if (u.protocol !== "smtp:" && u.protocol !== "smtps:")
        return "Use smtps://host:465 or smtp://host:587 (STARTTLS)";
      if (!u.port) return "Include the SMTP port";
      if (!u.searchParams.get("from") || !u.searchParams.get("to"))
        return "Add ?from=sender@example.com&to=ops@example.com";
    } catch {
      return "Enter an smtp(s):// URL";
    }
    return "";
  }
  try {
    const u = new URL(value);
    if (u.username || u.password) return "URL must not contain credentials";
    if (u.hash) return "URL must not contain a fragment";
    if (u.protocol !== "https:") return "URL must use https";
    if (
      kind === "pagerduty" &&
      !/^[A-Za-z0-9]{20,64}$/.test(u.searchParams.get("routing_key") || "")
    )
      return "Add ?routing_key=<integration key>";
  } catch {
    return "Enter an absolute URL";
  }
  return "";
}
