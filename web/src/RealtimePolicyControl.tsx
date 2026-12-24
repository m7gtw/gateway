import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import {
  readRealtimePolicyState,
  realtimeDraft,
  parseRealtimeDraft,
  type RealtimeDraft,
  type RealtimePolicyState,
} from "./realtimePolicyState";
import "./RealtimePolicyControl.css";

export function RealtimePolicyControl({
  config,
  csrf,
  onChanged,
}: {
  config: Config;
  csrf: string;
  onChanged: () => Promise<void>;
}) {
  const allowed =
    config.features.ui === true &&
    config.features.realtime_management === true &&
    ["admin", "viewer"].includes(config.admin_role) &&
    can(config, "realtime:read");
  const manage = allowed && config.can_manage && can(config, "realtime:manage");
  // A read still succeeds for a demoted viewer. Only a fresh parent Config,
  // not that read alone, can renew management after a known denial.
  const [deniedConfig, setDeniedConfig] = useState<Config | null>(null);
  const canEdit = manage && deniedConfig !== config;
  const latestConfig = useRef(config);
  latestConfig.current = config;
  const access = `${config.admin_user_id}:${config.admin_role}:${[...config.permissions].sort().join(",")}:${allowed}:${manage}:${csrf}`;
  const latest = useRef(access);
  latest.current = access;
  const request = useRef(0),
    mutation = useRef<AbortController | null>(null);
  const [loaded, setLoaded] = useState<{
    access: string;
    value: RealtimePolicyState;
  } | null>(null);
  const [draft, setDraft] = useState<{
    access: string;
    policy: RealtimeDraft;
    version: number;
  } | null>(null);
  const [error, setError] = useState(""),
    [conflict, setConflict] = useState(false),
    [busy, setBusy] = useState(false),
    [reload, setReload] = useState(0);
  const data = allowed && loaded?.access === access ? loaded.value : null;
  const currentDraft = canEdit && draft?.access === access ? draft : null;

  useEffect(() => {
    const id = ++request.current,
      abort = new AbortController();
    mutation.current?.abort();
    setLoaded(null);
    setError("");
    setDraft((value) => (value?.access === access && manage ? value : null));
    if (!allowed) {
      setBusy(false);
      return () => abort.abort();
    }
    const current = () =>
      !abort.signal.aborted &&
      request.current === id &&
      latest.current === access;
    setBusy(true);
    void api<unknown>("/realtime-policy", { signal: abort.signal })
      .then((value) => {
        const parsed = readRealtimePolicyState(value);
        if (!parsed) throw new Error("Invalid Realtime policy response");
        if (current()) {
          setLoaded({ access, value: parsed });
          setConflict(false);
        }
      })
      .catch(async (cause: unknown) => {
        if (!current()) return;
        const denied = [401, 403, 404].includes(
          (cause as { status?: number })?.status || 0,
        );
        if (denied) {
          setDraft(null);
          setDeniedConfig(latestConfig.current);
        }
        setError(
          "Realtime policy is unavailable. Reload after access or service recovery.",
        );
        if (denied) await onChanged().catch(() => {});
      })
      .finally(() => {
        if (current()) setBusy(false);
      });
    return () => {
      request.current++;
      abort.abort();
      mutation.current?.abort();
    };
  }, [access, allowed, manage, reload]);

  async function save(revert: boolean) {
    if (
      !canEdit ||
      busy ||
      !data ||
      conflict ||
      (!revert &&
        (!currentDraft ||
          !parseRealtimeDraft(currentDraft.policy) ||
          currentDraft.version !== data.version)) ||
      (revert && !data.override)
    )
      return;
    const id = ++request.current,
      abort = new AbortController();
    mutation.current = abort;
    const current = () =>
      !abort.signal.aborted &&
      request.current === id &&
      latest.current === access;
    setBusy(true);
    setError("");
    try {
      await api(
        "/realtime-policy",
        {
          method: revert ? "DELETE" : "PUT",
          signal: abort.signal,
          body: JSON.stringify(
            revert
              ? { version: data.version }
              : {
                  version: currentDraft!.version,
                  realtime: parseRealtimeDraft(currentDraft!.policy),
                },
          ),
        },
        csrf,
      );
      if (!current()) return;
      setDraft(null);
      await onChanged();
      if (current()) setReload((value) => value + 1);
    } catch (cause: unknown) {
      if (!current()) return;
      const status = (cause as { status?: number })?.status;
      if (status === 409) {
        setConflict(true);
        setError(
          "Configuration changed. Your draft is preserved; reload and review the latest version.",
        );
      } else {
        const denied = [401, 403, 404].includes(status || 0);
        if (denied) {
          setDraft(null);
          setDeniedConfig(latestConfig.current);
        }
        setLoaded(null);
        setError(
          "Update outcome unavailable. Reload current settings before trying again.",
        );
        if (denied) await onChanged().catch(() => {});
      }
    } finally {
      if (current()) setBusy(false);
    }
  }

  if (!allowed) return null;
  const stale = !!currentDraft && currentDraft.version !== data?.version;
  const form =
    currentDraft?.policy ??
    (data ? realtimeDraft(data.override ?? data.effective) : null);
  const update = (patch: Partial<RealtimeDraft>) => {
    if (!data || !form) return;
    setDraft({
      access,
      version: currentDraft?.version ?? data.version,
      policy: { ...form, ...patch },
    });
  };
  return (
    <InsightPanel
      title="Realtime policy"
      description="Manage limits for new connections. Connected sessions keep their captured policy and leases; the output value sizes quota reservations and does not cap the provider's response."
      action="Reload Realtime policy"
      loading={busy}
      onRefresh={() => setReload((n) => n + 1)}
    >
      <div className="realtime-policy-control">
        {error && <p role="alert">{error}</p>}
        {data && (
          <>
            <dl className="realtime-policy-control__values">
              <div>
                <dt>New-session duration</dt>
                <dd>
                  {data.effective.max_session} ·{" "}
                  {data.sources.max_session ?? "Unavailable"}
                </dd>
              </div>
              <div>
                <dt>Default sessions per key</dt>
                <dd>
                  {data.effective.max_sessions_per_key} ·{" "}
                  {data.sources.max_sessions_per_key ?? "Unavailable"}
                </dd>
              </div>
              <div>
                <dt>Output reservation fallback</dt>
                <dd>
                  {data.effective.default_max_output_tokens} ·{" "}
                  {data.sources.default_max_output_tokens ?? "Unavailable"}
                </dd>
              </div>
              <div>
                <dt>
                  Configuration version
                  <Help>
                    YAML is the baseline. A saved override replaces all four
                    fields; replicas converge asynchronously. The Infrastructure
                    inspector remains the immutable startup view. Existing
                    sessions are not restarted.
                  </Help>
                </dt>
                <dd>{data.version}</dd>
              </div>
            </dl>

            <details>
              <summary>
                Effective per-key limits (
                {Object.keys(data.effective.key_session_limits).length})
              </summary>
              <ul>
                {Object.entries(data.effective.key_session_limits).map(
                  ([id, n]) => (
                    <li key={id}>
                      <code>{id}</code>: {n}
                    </li>
                  ),
                )}
              </ul>
            </details>
            {manage && !canEdit && (
              <p role="status">
                Management access is unavailable. Refresh configuration or sign
                in again.
              </p>
            )}
            {canEdit && form && (
              <form
                onSubmit={(e) => {
                  e.preventDefault();
                  void save(false);
                }}
              >
                <div className="realtime-policy-control__fields">
                  <div className="field-with-help">
                    <label>
                      Maximum session duration
                      <input
                        aria-label="Maximum session duration"
                        value={form.max_session}
                        disabled={busy}
                        placeholder="Empty uses 30m"
                        onChange={(e) =>
                          update({ max_session: e.target.value })
                        }
                      />
                    </label>
                    <Help>Go duration, 1m–24h; empty uses the default.</Help>
                  </div>
                  <div className="field-with-help">
                    <label>
                      Sessions per key
                      <input
                        aria-label="Sessions per key"
                        value={form.max_sessions_per_key}
                        disabled={busy}
                        inputMode="numeric"
                        onChange={(e) =>
                          update({ max_sessions_per_key: e.target.value })
                        }
                      />
                    </label>
                    <Help>1–100000; 0 uses the default 100.</Help>
                  </div>
                  <div className="field-with-help">
                    <label>
                      Output reservation tokens
                      <input
                        aria-label="Output reservation tokens"
                        value={form.default_max_output_tokens}
                        disabled={busy}
                        inputMode="numeric"
                        onChange={(e) =>
                          update({ default_max_output_tokens: e.target.value })
                        }
                      />
                    </label>
                    <Help>1–100000; 0 uses the default 4096.</Help>
                  </div>
                </div>
                <fieldset disabled={busy}>
                  <legend>Per-key session overrides</legend>
                  {form.keys.map((row, i) => (
                    <div className="realtime-policy-control__key" key={i}>
                      <label>
                        Key ID {i + 1}
                        <input
                          value={row.id}
                          onChange={(e) =>
                            update({
                              keys: form.keys.map((x, j) =>
                                j === i ? { ...x, id: e.target.value } : x,
                              ),
                            })
                          }
                        />
                      </label>
                      <label>
                        Session limit {i + 1}
                        <input
                          inputMode="numeric"
                          value={row.limit}
                          onChange={(e) =>
                            update({
                              keys: form.keys.map((x, j) =>
                                j === i ? { ...x, limit: e.target.value } : x,
                              ),
                            })
                          }
                        />
                      </label>
                      <button
                        type="button"
                        className="identity-button"
                        onClick={() =>
                          update({ keys: form.keys.filter((_, j) => j !== i) })
                        }
                      >
                        Remove key override {i + 1}
                      </button>
                    </div>
                  ))}
                  <button
                    type="button"
                    className="identity-button"
                    disabled={form.keys.length >= 1024}
                    onClick={() =>
                      update({ keys: [...form.keys, { id: "", limit: "1" }] })
                    }
                  >
                    Add key override
                  </button>
                </fieldset>
                {currentDraft && !parseRealtimeDraft(form) && (
                  <p role="status">
                    Use valid durations and whole-number limits. Key IDs must be
                    unique and bounded; per-key limits cannot be zero.
                  </p>
                )}
                {stale && (
                  <p role="status">
                    Draft version {currentDraft.version}; current version{" "}
                    {data.version}. Review before adopting the current version.
                  </p>
                )}
                <div className="realtime-policy-control__actions">
                  <button
                    className="identity-button"
                    type="submit"
                    disabled={
                      busy ||
                      conflict ||
                      !currentDraft ||
                      stale ||
                      !parseRealtimeDraft(form)
                    }
                  >
                    Save Realtime policy
                  </button>
                  {stale && (
                    <button
                      className="identity-button"
                      type="button"
                      disabled={busy}
                      onClick={() =>
                        setDraft({ ...currentDraft!, version: data.version })
                      }
                    >
                      Keep draft with current version
                    </button>
                  )}
                  <button
                    className="identity-button"
                    type="button"
                    disabled={busy || conflict || !data.override}
                    onClick={() => void save(true)}
                  >
                    Revert Realtime to YAML
                  </button>
                  {currentDraft && (
                    <button
                      className="identity-button"
                      type="button"
                      disabled={busy}
                      onClick={() => setDraft(null)}
                    >
                      Cancel Realtime draft
                    </button>
                  )}
                </div>
              </form>
            )}
          </>
        )}
      </div>
    </InsightPanel>
  );
}
