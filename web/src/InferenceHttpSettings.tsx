import type { InferenceHttpSnapshot } from "./api";

function sourceLabel(source: unknown) {
  return source === "yaml"
    ? "YAML"
    : source === "default"
      ? "Default"
      : "Unavailable";
}

function mib(value: unknown) {
  return Number.isSafeInteger(value) ? `${value} MiB` : "Unavailable";
}

// A Go duration as the server prints it, nothing else.
function duration(value: unknown) {
  return typeof value === "string" && /^[0-9hms.]{2,16}$/.test(value)
    ? value
    : "Unavailable";
}

// The allowed CORS origins, the first few named.
function originsText(value: unknown) {
  if (!Array.isArray(value)) return "Unavailable";
  const origins = value.filter(
    (o): o is string => typeof o === "string" && o.length <= 200,
  );
  if (origins.length !== value.length || origins.length === 0)
    return "Unavailable";
  if (origins.length === 1 && origins[0] === "*") return "any origin";
  const shown = origins.slice(0, 3).join(", ");
  return origins.length > 3 ? `${shown} +${origins.length - 3} more` : shown;
}

// The opt-in parts of server.response_headers, in display order. Each
// is read as its own field of the response_headers object, never through a
// list of names, so a renamed key breaks the build instead of the screen.
function responseHeaderParts(
  headers: NonNullable<InferenceHttpSnapshot["response_headers"]>,
) {
  return [
    headers.provider_rate_limits === true && "provider rate limits",
    headers.attempts === true && "attempts",
    headers.served_target === true && "served model",
    headers.cost === true && "cost",
    headers.stream_cost === true && "cost in streams",
    headers.body_cost === true && "cost in answer bodies",
  ].filter((label): label is string => typeof label === "string");
}

// The request headers server.cors.allowed_headers lets a browser send.
function headersText(value: unknown) {
  if (!Array.isArray(value)) return "Unavailable";
  const names = value.filter(
    (h): h is string => typeof h === "string" && h.length <= 100,
  );
  if (names.length !== value.length || names.length === 0) return "none";
  const shown = names.slice(0, 4).join(", ");
  return names.length > 4 ? `${shown} +${names.length - 4} more` : shown;
}

// Read-only startup view of what an inference client may send and receive.
// Each part is shown only when the gateway reports it.
export function InferenceHttpSettings({
  settings,
}: {
  settings: InferenceHttpSnapshot;
}) {
  const body = settings.request_body;
  const keepalive = settings.client_keepalive;
  const headers = settings.response_headers;
  const cors = settings.cors;
  return (
    <div className="setting-row">
      <div>
        <strong>Inference HTTP</strong>
        {body && (
          <small aria-label="Request body limits">
            Request body {mib(body.chat_mib)} chat · {mib(body.other_mib)} other
            routes · {sourceLabel(body.source)}. network.max_request_body_mib;
            aliases can set their own {mib(body.min_mib)}–{mib(body.max_mib)}.
          </small>
        )}
        {keepalive && (
          <small aria-label="Stream keepalive">
            Stream keepalive{" "}
            {keepalive.interval === null
              ? "Off"
              : `every ${duration(keepalive.interval)} of silence`}{" "}
            · {sourceLabel(keepalive.source)}.
            network.client_keepalive_interval, {duration(keepalive.min)}–
            {duration(keepalive.max)}.
          </small>
        )}
        {headers && (
          <small aria-label="Response headers">
            Response headers:{" "}
            {responseHeaderParts(headers).join(", ") || "none"}.
            server.response_headers; each part is off by default.
          </small>
        )}
        {cors && (
          <small aria-label="CORS">
            CORS{" "}
            {cors.enabled !== true
              ? "Off"
              : `for ${originsText(cors.allowed_origins)} · headers ${headersText(cors.allowed_headers)} · preflight cache ${duration(cors.max_age)}${cors.allow_credentials === true ? " · credentials" : ""}`}
            . server.cors; inference API only, never the console.
          </small>
        )}
        <small>Restart required to change; not a health check.</small>
      </div>
    </div>
  );
}
