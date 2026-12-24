import "./latencyRouting.css";
import type { Model } from "./api";
import { goDurationSeconds } from "./ModelAdaptiveFields";
import { Help } from "./Help";

type Canary = NonNullable<Model["canary"]>;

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

/** Bounds mirror the server's canary validation. */
export function canaryError(model: Model): string {
  const p = model.canary;
  if (!p) return "";
  const n = model.targets.length;
  if (model.auto_route || model.passthrough)
    return "A canary cannot combine with automatic routing or passthrough.";
  if (!Number.isInteger(p.target) || p.target < 0 || p.target >= n)
    return "Choose the canary target.";
  if (!Number.isInteger(p.percent) || p.percent < 0 || p.percent > 100)
    return "The canary share must be 0–100%.";
  const sticky = p.sticky || "key";
  if (!["key", "session", "request"].includes(sticky))
    return "Stickiness is by key, session or request.";
  if (p.header) {
    if (sticky !== "session")
      return "The session header applies only to sticky session.";
    if (
      !/^[A-Za-z0-9-]{1,64}$/.test(p.header) ||
      forbiddenHeaders.has(p.header.toLowerCase())
    )
      return "The session header must be 1–64 letters, digits or dashes and not a credential or connection header.";
  }
  if (p.shadow) {
    const s = p.shadow;
    if (
      !Number.isInteger(s.target) ||
      s.target < 0 ||
      s.target >= n ||
      s.target === p.target
    )
      return "Choose a shadow target other than the canary.";
    if (
      s.percent !== undefined &&
      (!Number.isInteger(s.percent) || s.percent < 1 || s.percent > 100)
    )
      return "The shadow sample must be 1–100%.";
    if (
      s.max_concurrency !== undefined &&
      (!Number.isInteger(s.max_concurrency) ||
        s.max_concurrency < 1 ||
        s.max_concurrency > 64)
    )
      return "Shadow copies in flight must be 1–64.";
  }
  const stable = model.targets.filter(
    (_, i) => i !== p.target && i !== p.shadow?.target,
  ).length;
  if (stable < 1)
    return "Keep at least one stable target besides the canary and shadow.";
  const a = p.auto_rollback;
  if (a) {
    if (
      a.min_requests !== undefined &&
      (!Number.isInteger(a.min_requests) ||
        a.min_requests < 5 ||
        a.min_requests > 10000)
    )
      return "Rollback needs 5–10000 canary outcomes.";
    if (
      a.max_error_rate !== undefined &&
      !(a.max_error_rate >= 0.01 && a.max_error_rate <= 1)
    )
      return "The rollback error rate must be 0.01–1.";
    if (a.max_latency) {
      const seconds = goDurationSeconds(a.max_latency);
      if (!(seconds >= 0.001 && seconds <= 600))
        return "The rollback latency must be 1ms–10m (for example 800ms).";
    }
    if (
      a.evaluation_teams &&
      (a.evaluation_teams.length > 64 ||
        new Set(a.evaluation_teams).size !== a.evaluation_teams.length ||
        a.evaluation_teams.some((t) => !/^[a-z][a-z0-9_-]{1,63}$/.test(t)))
    )
      return "List at most 64 distinct team IDs that may roll the canary back.";
    if (a.window) {
      const seconds = goDurationSeconds(a.window);
      if (!(seconds >= 60 && seconds <= 3600))
        return "The rollback window must be 1m–1h (for example 5m).";
    }
  }
  return "";
}

function targetLabel(model: Model, i: number) {
  const t = model.targets[i];
  return `#${i} ${t.provider} / ${t.model}`;
}

function numberOrUndefined(value: string) {
  return value === "" ? undefined : Number(value);
}

export function ModelCanaryFields({
  model,
  enabled,
  shadowEnabled,
  rollbackEnabled,
  onChange,
}: {
  model: Model;
  enabled: boolean;
  shadowEnabled: boolean;
  rollbackEnabled: boolean;
  onChange: (model: Model) => void;
}) {
  const eligible =
    model.targets.length >= 2 && !model.auto_route && !model.passthrough;
  if (!eligible && !model.canary) return null;
  const p = model.canary;
  const error = canaryError(model);
  const set = (patch: Partial<Canary>) => {
    const next: Canary = { ...p!, ...patch };
    if (!next.header) delete next.header;
    if (!next.sticky || next.sticky === "key") delete next.sticky;
    if (!next.shadow) delete next.shadow;
    if (!next.auto_rollback) delete next.auto_rollback;
    onChange({ ...model, canary: next });
  };
  const setShadow = (patch: Partial<NonNullable<Canary["shadow"]>>) => {
    const next = { ...p!.shadow!, ...patch };
    if (next.percent === undefined || Number.isNaN(next.percent))
      delete next.percent;
    if (
      next.max_concurrency === undefined ||
      Number.isNaN(next.max_concurrency)
    )
      delete next.max_concurrency;
    set({ shadow: next });
  };
  const setRollback = (
    patch: Partial<NonNullable<Canary["auto_rollback"]>>,
  ) => {
    const next = { ...p!.auto_rollback!, ...patch };
    for (const key of Object.keys(next) as (keyof typeof next)[])
      if (
        next[key] === undefined ||
        next[key] === "" ||
        Number.isNaN(next[key] as number)
      )
        delete next[key];
    set({ auto_rollback: next });
  };
  const options = model.targets.map((_, i) => (
    <option key={i} value={i}>
      {targetLabel(model, i)}
    </option>
  ));
  return (
    <fieldset
      className="target-routing latency-policy"
      aria-label="Canary routing policy"
    >
      <legend>
        Canary
        <Help>
          Send a share of keys, sessions or requests to one canary target. The
          stable side never reaches the canary; the canary side falls back to
          the stable targets. Promotion is an ordinary save.
        </Help>
      </legend>
      {!enabled && (
        <small>
          {
            "Canary routing disabled; an alias with a policy routes to its stable targets only"
          }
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
              canary: e.target.checked
                ? { target: model.targets.length - 1, percent: 5 }
                : undefined,
            })
          }
        />
        Configure a canary
      </label>
      {p && (
        <>
          <label>
            Canary target
            <select
              value={p.target}
              onChange={(e) => set({ target: Number(e.target.value) })}
            >
              {options}
            </select>
          </label>
          <label>
            Canary share (%)
            <input
              type="number"
              min={0}
              max={100}
              step={1}
              value={p.percent}
              onChange={(e) => set({ percent: Number(e.target.value) })}
            />
          </label>
          <label>
            Sticky by
            <select
              value={p.sticky || "key"}
              onChange={(e) =>
                set({
                  sticky: e.target.value as Canary["sticky"],
                  ...(e.target.value !== "session" ? { header: "" } : {}),
                })
              }
            >
              <option value="key">API key</option>
              <option value="session">Session header</option>
              <option value="request">Each request</option>
            </select>
          </label>
          {p.sticky === "session" && (
            <label>
              Session header
              <input
                placeholder="X-Gateway-Session-Id"
                value={p.header || ""}
                onChange={(e) => set({ header: e.target.value })}
              />
            </label>
          )}
          <Help>
            A key or session keeps its side while the share holds; raising the
            share moves new keys to the canary, never the other way.
          </Help>
          {(shadowEnabled || p.shadow) && (
            <div className="canary-shadow" aria-label="Shadow copy">
              <label>
                <input
                  type="checkbox"
                  checked={Boolean(p.shadow)}
                  onChange={(e) =>
                    set({
                      // The last target that is not the canary.
                      shadow: e.target.checked
                        ? {
                            target:
                              [...model.targets.keys()]
                                .reverse()
                                .find((i) => i !== p.target) ?? 0,
                          }
                        : undefined,
                    })
                  }
                />
                Copy requests to a shadow target
              </label>
              {!shadowEnabled && (
                <small>
                  {"Shadow copies disabled; stored setting is inactive"}
                </small>
              )}
              {p.shadow && (
                <>
                  <label>
                    Shadow target
                    <select
                      value={p.shadow.target}
                      onChange={(e) =>
                        setShadow({ target: Number(e.target.value) })
                      }
                    >
                      {options}
                    </select>
                  </label>
                  <label>
                    Shadow sample (%)
                    <input
                      type="number"
                      min={1}
                      max={100}
                      placeholder="100"
                      value={p.shadow.percent ?? ""}
                      onChange={(e) =>
                        setShadow({
                          percent: numberOrUndefined(e.target.value),
                        })
                      }
                    />
                  </label>
                  <label>
                    Shadow copies in flight
                    <input
                      type="number"
                      min={1}
                      max={64}
                      placeholder="4"
                      value={p.shadow.max_concurrency ?? ""}
                      onChange={(e) =>
                        setShadow({
                          max_concurrency: numberOrUndefined(e.target.value),
                        })
                      }
                    />
                  </label>
                  <Help>
                    The copy is charged to the caller and tagged shadow; its
                    answer is discarded and never cached. Stateful calls, files,
                    batches and realtime are never copied.
                  </Help>
                </>
              )}
            </div>
          )}
          {(rollbackEnabled || p.auto_rollback) && (
            <div className="canary-rollback" aria-label="Automatic rollback">
              <label>
                <input
                  type="checkbox"
                  checked={Boolean(p.auto_rollback)}
                  onChange={(e) =>
                    set({ auto_rollback: e.target.checked ? {} : undefined })
                  }
                />
                Roll back automatically
              </label>
              {!rollbackEnabled && (
                <small>
                  {
                    "Automatic rollback disabled; stored thresholds are inactive"
                  }
                </small>
              )}
              {p.auto_rollback && (
                <>
                  <label>
                    Minimum canary outcomes
                    <input
                      type="number"
                      min={5}
                      max={10000}
                      placeholder="20"
                      value={p.auto_rollback.min_requests ?? ""}
                      onChange={(e) =>
                        setRollback({
                          min_requests: numberOrUndefined(e.target.value),
                        })
                      }
                    />
                  </label>
                  <label>
                    Maximum error rate
                    <input
                      type="number"
                      min={0.01}
                      max={1}
                      step={0.01}
                      placeholder="0.5"
                      value={p.auto_rollback.max_error_rate ?? ""}
                      onChange={(e) =>
                        setRollback({
                          max_error_rate: numberOrUndefined(e.target.value),
                        })
                      }
                    />
                  </label>
                  <label>
                    Maximum mean latency
                    <input
                      placeholder="off"
                      value={p.auto_rollback.max_latency || ""}
                      onChange={(e) =>
                        setRollback({ max_latency: e.target.value })
                      }
                    />
                  </label>
                  <label>
                    Window
                    <input
                      placeholder="5m"
                      value={p.auto_rollback.window || ""}
                      onChange={(e) => setRollback({ window: e.target.value })}
                    />
                  </label>
                  <label>
                    Teams whose route experiments may roll it back
                    <input
                      placeholder="none"
                      key={(p.auto_rollback.evaluation_teams || []).join(",")}
                      defaultValue={(
                        p.auto_rollback.evaluation_teams || []
                      ).join(", ")}
                      onBlur={(e) => {
                        const teams = e.target.value
                          .split(/[\s,]+/)
                          .filter(Boolean);
                        setRollback({
                          evaluation_teams: teams.length ? teams : undefined,
                        });
                      }}
                    />
                  </label>
                  <Help>
                    Past a threshold the share drops to 0 at once and the change
                    is saved as a routing version. Raising it again is yours.
                    The teams listed may also roll it back on their evaluator's
                    pass rate (route experiments).
                  </Help>
                </>
              )}
            </div>
          )}
          {error && <p role="alert">{error}</p>}
        </>
      )}
    </fieldset>
  );
}
