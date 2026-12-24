import { Help } from "./Help";
import { useEffect, useState } from "react";
import { api, can, type Config, type InferenceHttpSnapshot } from "./api";
import "./mcpExecution.css";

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
    headers.quota_remaining === true && "quota remaining",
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
        <strong>
          Inference HTTP
          <Help>
            Restart required to change, except the response headers; not a
            health check.
          </Help>
        </strong>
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
            server.response_headers; each part is off by default and edited
            below.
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
      </div>
    </div>
  );
}

// The parts of server.response_headers in form order, with their labels.
const responseHeaderFields = [
  ["provider_rate_limits", "Provider rate limits (x-ratelimit-*)"],
  ["attempts", "Attempts (X-Gateway-Attempts)"],
  ["served_target", "Served model (X-Gateway-Served-Model)"],
  ["cost", "Cost (X-Gateway-Cost-USD)"],
  ["stream_cost", "Cost in streams (needs cost)"],
  ["body_cost", "Cost in answer bodies (needs cost)"],
  ["quota_remaining", "Quota remaining (X-Gateway-Quota-Remaining-*)"],
] as const;
type ResponseHeadersPolicy = Record<
  (typeof responseHeaderFields)[number][0],
  boolean
>;
type ResponseHeadersView = {
  version: number;
  response_headers: ResponseHeadersPolicy;
  override: ResponseHeadersPolicy | null;
  sources: Record<string, string>;
};

// The run-time editor of server.response_headers: the block in force, the
// source of each part, save and revert, from the next request.
export function ResponseHeadersSettings({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [view, setView] = useState<ResponseHeadersView | null>(null);
  const [draft, setDraft] = useState<ResponseHeadersPolicy | null>(null);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [reload, setReload] = useState(0);
  const editable = can(config, "features:manage");
  useEffect(() => {
    const controller = new AbortController();
    api<ResponseHeadersView>("/response-headers/settings", {
      signal: controller.signal,
    })
      .then((v) => {
        // Only a whole answer: anything else shows nothing.
        if (
          typeof v?.version !== "number" ||
          typeof v.response_headers !== "object" ||
          typeof v.sources !== "object"
        )
          return;
        setView(v);
        setDraft({ ...v.response_headers });
      })
      .catch((e: Error & { status?: number }) => {
        // A replica from before the setting was editable has no such
        // route: the read-only line above is then all there is.
        if (!controller.signal.aborted && e.status !== 404)
          setMessage(e.message);
      });
    return () => controller.abort();
  }, [reload]);
  if (!view || !draft)
    return message ? (
      <p className="error-banner" role="alert">
        {message}
      </p>
    ) : null;
  const save = (revert: boolean) => {
    setBusy(true);
    setMessage("");
    api<void>(
      "/response-headers/settings",
      {
        method: revert ? "DELETE" : "PUT",
        body: JSON.stringify(
          revert
            ? { version: view.version }
            : { version: view.version, response_headers: draft },
        ),
      },
      csrf,
    )
      .then(() => {
        setMessage(
          revert
            ? "Reverted to YAML."
            : "Saved; applies from the next request.",
        );
        setReload((n) => n + 1);
      })
      .catch((e: Error & { status?: number }) => {
        if (e.status !== 409) return setMessage(e.message);
        setMessage(
          "Changed elsewhere; the current settings are loaded. Save again.",
        );
        setReload((n) => n + 1);
      })
      .finally(() => setBusy(false));
  };
  return (
    <form
      className="panel mcp-apps-policy"
      aria-label="Response header settings"
      onSubmit={(e) => {
        e.preventDefault();
        save(false);
      }}
    >
      <fieldset disabled={!editable || busy}>
        <legend>
          Response headers{" "}
          <small>
            (
            {view.override
              ? "console override"
              : "YAML server.response_headers block"}
            ; applies from the next request)
          </small>
        </legend>
        {responseHeaderFields.map(([name, label]) => (
          <label key={name}>
            <input
              type="checkbox"
              checked={draft[name]}
              onChange={(e) => setDraft({ ...draft, [name]: e.target.checked })}
            />{" "}
            {label}
            <small className="mcp-execution-note">
              {" "}
              ({view.sources[name]})
            </small>
          </label>
        ))}
        <button type="submit">Save</button>
        {view.override && (
          <button
            type="button"
            className="secondary"
            onClick={() => save(true)}
          >
            Revert to YAML
          </button>
        )}
      </fieldset>
      {!editable && (
        <p className="mcp-execution-note">Changing it needs features:manage.</p>
      )}
      {message && (
        <p className="mcp-execution-note" role="status">
          {message}
        </p>
      )}
    </form>
  );
}
