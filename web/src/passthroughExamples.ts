import { configParameterCatalog } from "./parameterCatalog.ts";
import type { Config } from "./api";
import type { Endpoint } from "./endpointCatalog";
import {
  passthroughDefinition,
  passthroughModelError,
} from "./modelPassthrough.ts";
const quote = (v: string) => `'${v.replaceAll("'", "'\\''")}'`;
function matching(e: Endpoint, c: Config | null) {
  const d = passthroughDefinition(configParameterCatalog(c));
  return (
    c?.models.filter(
      (m) =>
        !m.disabled &&
        m.passthrough?.method === e.method &&
        (!e.path.endsWith("{suffix}") || m.passthrough.include_subpath) &&
        !passthroughModelError(
          m,
          d,
          c.providers.find((p) => p.id === m.targets[0]?.provider)?.protocol,
        ),
    ) ?? []
  );
}
export function passthroughEndpointState(
  e: Endpoint,
  c: Config | null,
): string {
  if (
    c?.inference_capability_flags?.passthrough !== "provider_passthrough" ||
    !c.features.provider_passthrough
  )
    return "Disabled by flag";
  const found = matching(e, c);
  if (!found.length) return "No configured alias for this method";
  return found.some(
    (m) =>
      (m.passthrough?.usage_profile ?? "none") === "none" ||
      c.features.provider_passthrough_usage,
  )
    ? "Available"
    : "Usage profile disabled by flag";
}
export function passthroughExampleFor(
  e: Endpoint,
  c: Config | null,
  origin: string,
): string {
  const model = matching(e, c)[0];
  const alias = model
    ? `PASSTHROUGH_ALIAS=${quote(model.id)}`
    : `: "${"${PASSTHROUGH_ALIAS:?Choose a configured exact passthrough alias for " + e.method + " from the gateway model catalog}"}"`;
  const suffix = e.path.endsWith("{suffix}");
  const base = `set -eu\nBASE_URL=${quote(origin)}\n${alias}\n: "${"${GATEWAY_API_KEY:?Set GATEWAY_API_KEY to a gateway key granted route:passthrough and this alias}"}"\n# This grant covers the configured native action/body. No upstream model rewrite or implicit retry.\n`;
  const suffixSetup = suffix
    ? `: "${"${PASSTHROUGH_SUFFIX:?Set an admitted relative path suffix, without query or leading slash}"}"\n`
    : "";
  const method = e.method === "HEAD" ? "--head" : `-X ${e.method}`;
  const body = ["POST", "PUT", "PATCH"].includes(e.method)
    ? `\n: "${"${PASSTHROUGH_BODY_FILE:?Set a local file with the exact provider request bytes}"}"\n: "${"${PASSTHROUGH_CONTENT_TYPE:?Set the provider-required content type}"}"\n`
    : "";
  return `${base}${suffixSetup}${body}curl --fail-with-body -sS ${method} "$BASE_URL/v1/passthrough/$PASSTHROUGH_ALIAS${suffix ? "/$PASSTHROUGH_SUFFIX" : ""}" \\\n  -H "Authorization: Bearer $GATEWAY_API_KEY"${body ? ' \\\n  -H "Content-Type: $PASSTHROUGH_CONTENT_TYPE" \\\n  --data-binary "@$PASSTHROUGH_BODY_FILE"' : ""}`;
}
