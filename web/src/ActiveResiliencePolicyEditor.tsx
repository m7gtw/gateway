import { Modal } from "./Modal";
import { Help } from "./Help";
import { configParameterCatalog } from "./parameterCatalog.ts";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import {
  activeResilienceDefinitions,
  readResiliencePolicyV2,
  activeSettingsError,
  retentionError,
  stateTimeoutError,
  healthAuthority,
  type ResiliencePolicyV2,
  type HealthSettings,
  type SharedSettings,
} from "./activeResilience";
import {
  validManagedDuration,
  validManagedInteger,
  managedDurationNanoseconds,
} from "./managedPolicy";
import "./resiliencePolicy.css";
const deniedSnapshots = new WeakSet<Config>();
type Draft = {
  version: number;
  threshold: number;
  duration: string;
  health: Partial<HealthSettings> | null;
  shared: Partial<SharedSettings> | null;
  retention: string;
  stateTimeout: string;
  access: string;
};
export function ActiveResiliencePolicyEditor({
  config,
  csrf,
  onChanged,
}: {
  config: Config;
  csrf: string;
  onChanged: () => Promise<void>;
}) {
  const defs = activeResilienceDefinitions(configParameterCatalog(config)),
    allowed =
      !!config.features.resilience_management && can(config, "resilience:read"),
    manage =
      allowed &&
      can(config, "resilience:manage") &&
      !deniedSnapshots.has(config),
    access = healthAuthority(config, csrf) + ":" + manage,
    latest = useRef(access);
  latest.current = access;
  const operation = useRef(0),
    request = useRef<AbortController | null>(null),
    [data, setData] = useState<{
      access: string;
      policy: ResiliencePolicyV2;
    } | null>(null),
    [storedDraft, setDraft] = useState<Draft | null>(null),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [reload, setReload] = useState(0);
  const current = data?.access === access ? data.policy : null,
    draft = storedDraft?.access === access ? storedDraft : null;
  useEffect(() => {
    const generation = ++operation.current,
      abort = new AbortController();
    request.current?.abort();
    request.current = abort;
    setData(null);
    setDraft(null);
    if (!deniedSnapshots.has(config)) setError("");
    if (!allowed || !defs) {
      setBusy(false);
      return () => abort.abort();
    }
    const fresh = () =>
      operation.current === generation &&
      latest.current === access &&
      !abort.signal.aborted;
    setBusy(true);
    api<unknown>("/resiliency?version=2", { signal: abort.signal })
      .then((raw) => {
        const policy = readResiliencePolicyV2(
          raw,
          configParameterCatalog(config),
        );
        if (!policy || policy.version !== config.version)
          throw Error(
            "Resilience policy or configuration version changed; reload the console.",
          );
        if (fresh()) setData({ access, policy });
      })
      .catch((e) => {
        if (fresh()) {
          setError(e.message);
          setData(null);
        }
      })
      .finally(() => {
        if (fresh()) setBusy(false);
      });
    return () => {
      abort.abort();
    };
  }, [access, config.version, reload, allowed]);
  useEffect(
    () => () => {
      operation.current++;
      request.current?.abort();
    },
    [],
  );
  const readonly =
    !!current &&
    ((current.resiliency.health_checks !== null &&
      !current.access.health_write) ||
      (current.resiliency.shared_circuit !== null &&
        !current.access.shared_write) ||
      ((current.resiliency.state_retention !== "" ||
        current.resiliency.state_timeout !== "") &&
        (!current.access.health_write || !current.access.shared_write)));
  const begin = () => {
    if (!current || !manage || readonly) return;
    setDraft({
      version: current.version,
      threshold: current.effective.circuit_breaker.failure_threshold,
      duration:
        current.resiliency.circuit_breaker.open_duration ||
        `${current.effective.circuit_breaker.open_duration_ms}ms`,
      health: structuredClone(current.resiliency.health_checks),
      shared: structuredClone(current.resiliency.shared_circuit),
      retention: current.resiliency.state_retention,
      stateTimeout: current.resiliency.state_timeout,
      access,
    });
  };
  async function save(revert: boolean) {
    if (!current || !manage || readonly || busy || !defs || (!revert && !draft))
      return;
    const candidate = draft;
    if (!revert && candidate) {
      const health = { ...current.defaults.health_checks, ...candidate.health },
        shared = { ...current.defaults.shared_circuit, ...candidate.shared },
        issue =
          !validManagedInteger(
            "resiliency.circuit_breaker.failure_threshold",
            candidate.threshold,
          ) ||
          !validManagedDuration(
            "resiliency.circuit_breaker.open_duration",
            candidate.duration,
          )
            ? "Invalid circuit bounds."
            : (candidate.health &&
                activeSettingsError(
                  candidate.health,
                  "health_checks",
                  defs.global,
                  true,
                )) ||
              (candidate.shared &&
                activeSettingsError(
                  candidate.shared,
                  "shared_circuit",
                  defs.global,
                  true,
                )) ||
              retentionError(
                candidate.retention,
                health,
                shared,
                Number(
                  managedDurationNanoseconds(candidate.duration)! / 1000000n,
                ),
                defs.global,
              ) ||
              stateTimeoutError(candidate.stateTimeout, defs.global);
      if (issue) {
        setError(String(issue));
        return;
      }
    }
    const turn = ++operation.current,
      abort = new AbortController();
    request.current?.abort();
    request.current = abort;
    const fresh = () =>
      turn === operation.current &&
      latest.current === access &&
      !abort.signal.aborted;
    setBusy(true);
    setError("");
    try {
      await api(
        "/resiliency",
        {
          method: revert ? "DELETE" : "PUT",
          signal: abort.signal,
          body: JSON.stringify(
            revert
              ? { version: current.version }
              : {
                  version: candidate!.version,
                  resiliency: {
                    circuit_breaker: {
                      failure_threshold: candidate!.threshold,
                      open_duration: candidate!.duration,
                    },
                    health_checks: candidate!.health,
                    shared_circuit: candidate!.shared,
                    state_retention: candidate!.retention || null,
                    state_timeout: candidate!.stateTimeout || null,
                  },
                },
          ),
        },
        csrf,
      );
      if (!fresh()) return;
      setDraft(null);
      await onChanged();
      if (fresh()) setReload((n) => n + 1);
    } catch (e) {
      if (!fresh()) return;
      const status = (e as { status?: number }).status;
      if ([401, 403, 404].includes(status ?? 0)) {
        deniedSnapshots.add(config);
        setDraft(null);
        setData(null);
      }
      setError((e as Error).message);
    } finally {
      if (fresh()) setBusy(false);
    }
  }
  if (!allowed) return null;
  return (
    <InsightPanel
      title="Resilience policy"
      description="Versioned configuration for new work. Active endpoint observations and shared circuit state are separate from policy, inference quality and connection-pool certification."
      action="Reload resilience policy"
      loading={busy}
      onRefresh={() => {
        setDraft(null);
        setReload((n) => n + 1);
      }}
    >
      <div className="resiliency-policy">
        {!(draft && current && defs) && error && <p role="alert">{error}</p>}
        {deniedSnapshots.has(config) && (
          <p role="status">
            Access changed. Recheck permissions and reload the console to
            restore editing.
          </p>
        )}
        {current && (
          <>
            <p className="feature-help">
              Source: {current.source} · configuration version {current.version}{" "}
              · active probes{" "}
              {current.flags.active_health_checks ? "enabled" : "disabled"} ·
              health routing{" "}
              {current.flags.health_based_routing ? "enabled" : "disabled"} ·
              shared circuit{" "}
              {current.flags.shared_circuit_breaker ? "enabled" : "disabled"}
            </p>
            <div className="resiliency-effective">
              {defs?.global.fields.map((f) => {
                const [scope, key] = f.key.split("."),
                  scalar = !f.key.includes(".");
                const value = scalar
                    ? (current.effective as unknown as Record<string, unknown>)[
                        f.key
                      ]
                    : (
                        current.effective[
                          scope as "health_checks" | "shared_circuit"
                        ] as unknown as Record<string, unknown>
                      )[key],
                  source = scalar
                    ? (current.sources as unknown as Record<string, unknown>)[
                        f.key
                      ]
                    : (
                        current.sources[
                          scope as "health_checks" | "shared_circuit"
                        ] as unknown as Record<string, unknown>
                      )[key];
                return (
                  <p className="feature-help" key={f.key}>
                    {f.key}: <strong>{String(value)}</strong> · source{" "}
                    {String(source)} · default {f.default}
                  </p>
                );
              })}
            </div>
            {readonly && (
              <p role="status">
                This override contains read-only health, routing, shared circuit
                or retention configuration. Both health rights are required for
                the shared health profile; retention requires all three rights.
              </p>
            )}
            {manage && !draft && !readonly && (
              <div className="resiliency-actions">
                <button
                  className="identity-button"
                  disabled={busy}
                  onClick={begin}
                >
                  Edit resilience policy
                </button>
                {current.source === "console" && (
                  <button
                    className="identity-button"
                    disabled={busy}
                    onClick={() => void save(true)}
                  >
                    Revert resilience policy to YAML
                  </button>
                )}
              </div>
            )}
          </>
        )}
        {draft && current && defs && (
          <Modal
            title="Edit active resilience policy"
            onClose={() => setDraft(null)}
            busy={busy}
            wide
          >
            {error && <p role="alert">{error}</p>}
            <form
              className="resiliency-form"
              onSubmit={(e) => {
                e.preventDefault();
                void save(false);
              }}
            >
              <label>
                Consecutive failures
                <input
                  type="number"
                  min={1}
                  max={100}
                  value={draft.threshold}
                  required
                  disabled={busy}
                  onChange={(e) =>
                    setDraft({ ...draft, threshold: Number(e.target.value) })
                  }
                />
              </label>
              <label>
                Open duration
                <input
                  value={draft.duration}
                  required
                  disabled={busy}
                  onChange={(e) =>
                    setDraft({ ...draft, duration: e.target.value })
                  }
                />
              </label>
              {(["health_checks", "shared_circuit"] as const).map((scope) => {
                const health = scope === "health_checks",
                  profile = health ? draft.health : draft.shared,
                  write = health
                    ? current.access.health_write
                    : current.access.shared_write;
                return (
                  <fieldset className="resiliency-profile" key={scope}>
                    <legend>
                      {health
                        ? "Active probe settings"
                        : "Shared circuit settings"}
                    </legend>
                    <div className="resiliency-actions">
                      <button
                        type="button"
                        className="identity-button"
                        disabled={busy || !write}
                        onClick={() =>
                          setDraft({
                            ...draft,
                            ...(health
                              ? {
                                  health: structuredClone(
                                    current.defaults.health_checks,
                                  ),
                                }
                              : {
                                  shared: structuredClone(
                                    current.defaults.shared_circuit,
                                  ),
                                }),
                          })
                        }
                      >
                        Set {health ? "probe" : "shared circuit"} defaults
                      </button>
                      <button
                        type="button"
                        className="identity-button"
                        disabled={busy || !write || profile === null}
                        onClick={() =>
                          setDraft({
                            ...draft,
                            ...(health ? { health: null } : { shared: null }),
                          })
                        }
                      >
                        Use default {health ? "probe" : "shared circuit"} policy
                      </button>
                    </div>
                    {profile === null ? (
                      <p className="feature-help">
                        No explicit profile. Effective defaults apply.
                      </p>
                    ) : (
                      defs.global.fields
                        .filter((f) => f.key.startsWith(scope + "."))
                        .map((f) => {
                          const key = f.key.split(".")[1],
                            value =
                              (profile as Record<string, unknown>)[key] ??
                              (
                                current.defaults[scope] as unknown as Record<
                                  string,
                                  unknown
                                >
                              )[key];
                          return (
                            <div key={f.key} className="field-with-help">
                              <label>
                                {f.key}
                                {f.kind === "enum" ? (
                                  <select
                                    aria-label={f.key}
                                    value={String(value)}
                                    disabled={busy || !write}
                                    onChange={(e) =>
                                      setDraft({
                                        ...draft,
                                        ...(health
                                          ? {
                                              health: {
                                                ...draft.health,
                                                [key]: e.target.value,
                                              },
                                            }
                                          : {
                                              shared: {
                                                ...draft.shared,
                                                [key]: e.target.value,
                                              },
                                            }),
                                      })
                                    }
                                  >
                                    {f.values?.map((v) => (
                                      <option key={v}>{v}</option>
                                    ))}
                                  </select>
                                ) : (
                                  <input
                                    aria-label={f.key}
                                    value={String(value)}
                                    type={
                                      f.kind === "integer" ? "number" : "text"
                                    }
                                    min={
                                      f.kind === "integer"
                                        ? Number(f.minimum)
                                        : undefined
                                    }
                                    max={
                                      f.kind === "integer"
                                        ? Number(f.maximum)
                                        : undefined
                                    }
                                    required
                                    disabled={busy || !write}
                                    onChange={(e) =>
                                      setDraft({
                                        ...draft,
                                        ...(health
                                          ? {
                                              health: {
                                                ...draft.health,
                                                [key]:
                                                  f.kind === "integer"
                                                    ? Number(e.target.value)
                                                    : e.target.value,
                                              },
                                            }
                                          : {
                                              shared: {
                                                ...draft.shared,
                                                [key]: e.target.value,
                                              },
                                            }),
                                      })
                                    }
                                  />
                                )}
                              </label>
                              <Help>
                                Default {f.default};{" "}
                                {f.minimum
                                  ? `${f.minimum}…${f.maximum}`
                                  : f.values?.join(" / ")}
                              </Help>
                            </div>
                          );
                        })
                    )}
                  </fieldset>
                );
              })}
              <div className="field-with-help identity-wide">
                <label className="identity-wide">
                  State retention
                  <input
                    aria-label="State retention"
                    value={draft.retention}
                    disabled={
                      busy ||
                      !current.access.health_write ||
                      !current.access.shared_write
                    }
                    placeholder={String(current.defaults.state_retention)}
                    onChange={(e) =>
                      setDraft({ ...draft, retention: e.target.value })
                    }
                  />
                </label>
                <Help>
                  Empty uses the default. Retention must cover stale health,
                  half-open lease and circuit cooldown; active leases are
                  retained.
                </Help>
              </div>
              <div className="field-with-help identity-wide">
                <label className="identity-wide">
                  State operation timeout
                  <input
                    aria-label="State operation timeout"
                    value={draft.stateTimeout}
                    disabled={
                      busy ||
                      !current.access.health_write ||
                      !current.access.shared_write
                    }
                    placeholder={String(current.defaults.state_timeout)}
                    onChange={(e) =>
                      setDraft({ ...draft, stateTimeout: e.target.value })
                    }
                  />
                </label>
                <Help>
                  Empty uses the default. This bounds each shared-state database
                  operation independently of probe network timeout.
                </Help>
              </div>
              <p className="feature-help">
                This draft retains reviewed configuration version{" "}
                {draft.version}. A conflict never silently advances it. Unknown
                or stale configured targets follow unknown_policy; unmonitored
                targets keep existing eligibility. Disabled flags stage
                profiles.
              </p>
              <div className="resiliency-actions">
                <button
                  type="submit"
                  className="identity-button"
                  disabled={busy || readonly}
                >
                  Save resilience policy
                </button>
                <button
                  type="button"
                  className="identity-button"
                  onClick={() => {
                    operation.current++;
                    request.current?.abort();
                    setBusy(false);
                    setDraft(null);
                  }}
                >
                  Cancel resilience policy
                </button>
              </div>
            </form>
          </Modal>
        )}
      </div>
    </InsightPanel>
  );
}
