import "./latencyRouting.css";
import type { Model } from "./api";
import { goDurationSeconds } from "./ModelAdaptiveFields";
import { Help } from "./Help";

const forbiddenHeaders = new Set([
  "authorization",
  "proxy-authorization",
  "cookie",
  "set-cookie",
  "x-api-key",
  "api-key",
  "x-goog-api-key",
  "anthropic-api-key",
  "connection",
  "host",
  "content-length",
  "transfer-encoding",
]);

/** Bounds mirror the server's routing affinity validation. */
export function routingAffinityError(model: Model): string {
  const p = model.affinity;
  if (!p) return "";
  if (model.targets.length < 2 || model.auto_route)
    return "Routing affinity needs two or more targets and no automatic routing.";
  if (p.mode !== "session" && p.mode !== "key")
    return "Routing affinity mode must be session or key.";
  if (p.header) {
    if (p.mode !== "session")
      return "The session header applies only to session mode.";
    if (
      !/^[A-Za-z0-9-]{1,64}$/.test(p.header) ||
      forbiddenHeaders.has(p.header.toLowerCase())
    )
      return "The session header must be 1–64 letters, digits or dashes and not a credential or connection header.";
  }
  if (p.ttl) {
    const seconds = goDurationSeconds(p.ttl);
    if (!(seconds >= 60 && seconds <= 86400))
      return "The pin lifetime must be a duration from 1m to 24h (for example 30m).";
  }
  if (
    p.max_entries !== undefined &&
    (!Number.isInteger(p.max_entries) ||
      p.max_entries < 100 ||
      p.max_entries > 100000)
  )
    return "Pins per replica must be 100–100000.";
  return "";
}

export function ModelAffinityFields({
  model,
  enabled,
  onChange,
}: {
  model: Model;
  enabled: boolean;
  onChange: (model: Model) => void;
}) {
  const eligible = model.targets.length >= 2 && !model.auto_route;
  if (!eligible && !model.affinity) return null;
  const p = model.affinity;
  const error = routingAffinityError(model);
  const set = (patch: Partial<NonNullable<Model["affinity"]>>) => {
    const next: NonNullable<Model["affinity"]> = { ...p!, ...patch };
    // Empty fields are left out, so the server applies its defaults.
    if (!next.header) delete next.header;
    if (!next.ttl) delete next.ttl;
    if (next.max_entries === undefined || Number.isNaN(next.max_entries))
      delete next.max_entries;
    onChange({ ...model, affinity: next });
  };
  return (
    <fieldset
      className="target-routing latency-policy"
      aria-label="Routing affinity policy"
    >
      <legend>
        Routing affinity
        <Help>
          Keep the requests of one session or one key on the target that last
          answered them, while it stays eligible, healthy and under capacity.
          The weights or the routing strategy choose for a new session; budgets,
          ceilings and fallback are unchanged.
        </Help>
      </legend>
      {!enabled && (
        <small>
          {"Global routing affinity disabled; stored policy is inactive"}
        </small>
      )}
      <label>
        <input
          type="checkbox"
          checked={Boolean(p)}
          disabled={!eligible && !p}
          onChange={(e) =>
            onChange({
              ...model,
              affinity: e.target.checked ? { mode: "session" } : undefined,
            })
          }
        />
        Configure routing affinity
      </label>
      {!eligible && (
        <p role="alert">
          Use at least two targets and no automatic routing, or remove this
          policy before saving.
        </p>
      )}
      {p && (
        <>
          <label>
            Pin by
            <select
              value={p.mode}
              onChange={(e) =>
                set({
                  mode: e.target.value as "session" | "key",
                  ...(e.target.value === "key" ? { header: "" } : {}),
                })
              }
            >
              <option value="session">Session header</option>
              <option value="key">API key</option>
            </select>
          </label>
          {p.mode === "session" && (
            <label>
              Session header
              <input
                placeholder="X-Gateway-Session-Id"
                value={p.header || ""}
                onChange={(e) => set({ header: e.target.value })}
              />
            </label>
          )}
          <label>
            Pin lifetime after last use
            <input
              placeholder="1h"
              value={p.ttl || ""}
              onChange={(e) => set({ ttl: e.target.value })}
            />
          </label>
          <label>
            Pins per replica
            <input
              type="number"
              min={100}
              max={100000}
              placeholder="10000"
              value={p.max_entries ?? ""}
              onChange={(e) =>
                set({
                  max_entries:
                    e.target.value === "" ? undefined : Number(e.target.value),
                })
              }
            />
          </label>
          <Help>
            Lifetime 1m–24h (default 1h); 100–100000 pins (default 10000), least
            recently used evicted. Pins are scoped by organization, team and
            key: a session value never steers another tenant.
          </Help>
          {error && <p role="alert">{error}</p>}
        </>
      )}
    </fieldset>
  );
}
