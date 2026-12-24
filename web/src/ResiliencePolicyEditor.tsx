import { Modal } from "./Modal";
import { Help } from "./Help";
import { configParameterCatalog } from "./parameterCatalog.ts";
import { ActiveResiliencePolicyEditor } from "./ActiveResiliencePolicyEditor";
import { activeResilienceDefinitions } from "./activeResilience";
import { matchingParameterCatalog } from "./parameterCatalog.ts";
import {
  managedPolicy,
  managedRange,
  validManagedDuration,
  validManagedInteger,
} from "./managedPolicy.ts";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { readCircuitPolicy, type CircuitPolicy } from "./resilienceSettings";
import { InsightPanel } from "./InsightPanel";
import "./resiliencePolicy.css";

type Draft = {
  version: number;
  threshold: number;
  duration: string;
  access: string;
};
function LegacyResiliencePolicyEditor({
  config,
  csrf,
  onChanged,
}: {
  config: Config;
  csrf: string;
  onChanged: () => Promise<void>;
}) {
  const catalog = configParameterCatalog(config);
  const catalogValid = matchingParameterCatalog(catalog);
  const allowed =
    !!config.features.resilience_management && can(config, "resilience:read");
  const manage = allowed && can(config, "resilience:manage");
  const access = `${config.admin_user_id}:${config.admin_role}:${[...config.permissions].sort().join(",")}:${allowed}:${manage}:${catalogValid}`;
  const latestAccess = useRef(access);
  latestAccess.current = access;
  const previousAccess = useRef(access),
    request = useRef(0),
    mutation = useRef<AbortController | null>(null);
  const [loaded, setLoaded] = useState<{
    access: string;
    policy: CircuitPolicy;
  } | null>(null);
  const [storedDraft, setDraft] = useState<Draft | null>(null);
  const data =
    allowed && catalogValid && loaded?.access === access ? loaded.policy : null;
  const draft =
    manage && catalogValid && storedDraft?.access === access
      ? storedDraft
      : null;
  const [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [reload, setReload] = useState(0);
  useEffect(
    () => () => {
      request.current++;
      mutation.current?.abort();
    },
    [],
  );
  useEffect(() => {
    const id = ++request.current,
      abort = new AbortController();
    if (previousAccess.current !== access) {
      previousAccess.current = access;
      mutation.current?.abort();
      setDraft(null);
    }
    setLoaded(null);
    setError("");
    if (!allowed || !catalogValid) {
      setDraft(null);
      setBusy(false);
      return () => abort.abort();
    }
    const current = () =>
      !abort.signal.aborted &&
      id === request.current &&
      latestAccess.current === access;
    setBusy(true);
    void api<unknown>("/resiliency", { signal: abort.signal })
      .then((value) => {
        const policy = readCircuitPolicy(value, catalog);
        if (!policy) throw new Error("Invalid resilience policy response");
        if (current()) setLoaded({ access, policy });
      })
      .catch((e: Error) => {
        if (current()) {
          setError(e.message);
          setLoaded(null);
          setDraft(null);
        }
      })
      .finally(() => {
        if (current()) setBusy(false);
      });
    return () => abort.abort();
  }, [config.version, reload, access, allowed, catalogValid]);
  async function save(revert: boolean) {
    if (busy || !data || !manage || (!revert && !draft)) return;
    if (
      !revert &&
      draft &&
      (!validManagedInteger(
        "resiliency.circuit_breaker.failure_threshold",
        draft.threshold,
      ) ||
        !validManagedDuration(
          "resiliency.circuit_breaker.open_duration",
          draft.duration,
        ))
    ) {
      setError("Policy value is outside its accepted range");
      return;
    }
    request.current++;
    const abort = new AbortController();
    mutation.current?.abort();
    mutation.current = abort;
    const current = () =>
      !abort.signal.aborted && latestAccess.current === access;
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
              ? { version: data.version }
              : {
                  version: draft?.version,
                  resiliency: {
                    circuit_breaker: {
                      failure_threshold: draft?.threshold,
                      open_duration: draft?.duration,
                    },
                  },
                },
          ),
        },
        csrf,
      );
      if (!current()) return;
      setDraft(null);
      await onChanged();
      if (current()) setReload((v) => v + 1);
    } catch (e) {
      if (!current()) return;
      if ([401, 403, 404].includes((e as { status?: number }).status || 0)) {
        request.current++;
        setLoaded(null);
        setDraft(null);
      }
      setError((e as Error).message);
    } finally {
      if (current()) setBusy(false);
    }
  }
  if (!allowed) return null;
  return (
    <InsightPanel
      title="Circuit breaker policy"
      description="Validated configuration shared through PostgreSQL. Each replica keeps its own circuit observations; updating this policy resets local observations as the new snapshot is applied."
      action={draft ? undefined : "Reload circuit policy"}
      loading={busy}
      onRefresh={() => setReload((v) => v + 1)}
    >
      <div className="resiliency-policy">
        {!catalogValid && <p role="alert">Policy metadata unavailable</p>}
        {!draft && error && <p role="alert">{error}</p>}
        {data && (
          <p className="feature-help">
            Source: {data.source} · opens after{" "}
            {data.effective.failure_threshold} consecutive failures · cooldown{" "}
            {data.effective.open_duration_ms / 1000}s · configuration version{" "}
            {data.version}
          </p>
        )}
        {config.features.boot_settings_view && data?.settings && (
          <div aria-label="Circuit policy metadata">
            {data.settings.map((row, index) => {
              const label = index === 0 ? "Failure threshold" : "Open duration";
              return (
                <p className="feature-help" key={row.key}>
                  {label}{" "}
                  <span aria-label={`${label} value`}>
                    {row.value ?? "Unavailable"}
                  </span>{" "}
                  · default{" "}
                  <span aria-label={`${label} default`}>{row.default}</span> ·{" "}
                  <span aria-label={`${label} source`}>
                    {row.source === "yaml"
                      ? "YAML"
                      : row.source === "console"
                        ? "Console"
                        : row.source === "default"
                          ? "Default"
                          : "Unavailable"}
                  </span>{" "}
                  ·{" "}
                  {row.restart_required
                    ? "File change requires rollout"
                    : "Runtime override"}
                </p>
              );
            })}
            <p className="feature-help">
              API overrides apply to new attempts after refresh. YAML file edits
              require a rollout. Circuit observations remain process-local; this
              is not provider health.
            </p>
          </div>
        )}
        {data && manage && !draft && (
          <div className="resiliency-actions">
            <button
              className="identity-button"
              disabled={busy}
              onClick={() =>
                setDraft({
                  version: data.version,
                  threshold: data.effective.failure_threshold,
                  duration: `${data.effective.open_duration_ms / 1000}s`,
                  access,
                })
              }
            >
              Edit circuit policy
            </button>
            {data.source === "console" && (
              <button
                className="identity-button"
                disabled={busy}
                onClick={() => void save(true)}
              >
                Revert circuit policy to YAML
              </button>
            )}
          </div>
        )}
        {draft && (
          <Modal
            title="Edit circuit policy"
            onClose={() => setDraft(null)}
            busy={busy}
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
                  aria-label="Consecutive failures"
                  type="number"
                  min={Number(
                    managedPolicy(
                      "resiliency.circuit_breaker.failure_threshold",
                    ).minimum,
                  )}
                  max={Number(
                    managedPolicy(
                      "resiliency.circuit_breaker.failure_threshold",
                    ).maximum,
                  )}
                  required
                  disabled={busy}
                  value={draft.threshold}
                  onChange={(e) =>
                    setDraft({ ...draft, threshold: Number(e.target.value) })
                  }
                />
              </label>
              <div className="field-with-help">
                <label>
                  Open duration
                  <input
                    aria-label="Open duration"
                    required
                    disabled={busy}
                    value={draft.duration}
                    onChange={(e) =>
                      setDraft({ ...draft, duration: e.target.value })
                    }
                  />
                </label>
                <Help>
                  Allowed duration:{" "}
                  {managedRange("resiliency.circuit_breaker.open_duration")}.
                  This draft keeps configuration version {draft.version}; reload
                  does not silently advance it.
                </Help>
              </div>

              <div className="resiliency-actions">
                <button
                  type="submit"
                  className="identity-button"
                  disabled={busy}
                >
                  Save circuit policy
                </button>
                <button
                  type="button"
                  className="identity-button"
                  disabled={busy}
                  onClick={() => setDraft(null)}
                >
                  Cancel circuit policy
                </button>
                <button
                  type="button"
                  className="identity-button"
                  disabled={busy}
                  onClick={() => setReload((v) => v + 1)}
                >
                  Reload circuit policy
                </button>
              </div>
            </form>
          </Modal>
        )}
      </div>
    </InsightPanel>
  );
}

export function ResiliencePolicyEditor(props: {
  config: Config;
  csrf: string;
  onChanged: () => Promise<void>;
}) {
  if (activeResilienceDefinitions(configParameterCatalog(props.config)))
    return <ActiveResiliencePolicyEditor {...props} />;
  if (
    props.config.features.active_health_checks ||
    props.config.features.health_based_routing ||
    props.config.features.shared_circuit_breaker
  )
    return (
      <InsightPanel
        title="Resilience policy"
        description="Active resilience metadata is unavailable; reload with a compatible console."
        loading={false}
        action="Reload console"
        onRefresh={() => window.location.reload()}
      >
        <p role="alert">
          New resilience profiles remain read only without their typed metadata.
        </p>
      </InsightPanel>
    );
  return <LegacyResiliencePolicyEditor {...props} />;
}
