import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import {
  loggingLevels,
  readLoggingControl,
  type LogLevel,
  type LoggingControlState,
} from "./loggingControlState";
import "./LoggingControl.css";

export function LoggingControl({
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
    config.features.logging_management === true &&
    ["admin", "viewer"].includes(config.admin_role) &&
    can(config, "logging:read");
  const manage = allowed && config.can_manage && can(config, "logging:manage");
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
    value: LoggingControlState;
  } | null>(null);
  const [draft, setDraft] = useState<{
    access: string;
    level: LogLevel;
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
    void api<unknown>("/logging", { signal: abort.signal })
      .then((value) => {
        const parsed = readLoggingControl(value);
        if (!parsed) throw new Error("Invalid logging control response");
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
          "Logging control is unavailable. Reload after access or service recovery.",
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
      !data.applied.level ||
      conflict ||
      (!revert && (!currentDraft || currentDraft.version !== data.version)) ||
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
        "/logging",
        {
          method: revert ? "DELETE" : "PUT",
          signal: abort.signal,
          body: JSON.stringify(
            revert
              ? { version: data.version }
              : { version: currentDraft!.version, level: currentDraft!.level },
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
  return (
    <InsightPanel
      title="Runtime logging"
      description="Change the minimum severity without restarting. Existing requests use the current threshold for each log record; payloads and credentials remain excluded."
      action="Reload current logging"
      loading={busy}
      onRefresh={() => setReload((value) => value + 1)}
    >
      <div className="logging-control">
        {error && <p role="alert">{error}</p>}
        {data && (
          <>
            <dl className="logging-control__values">
              <div>
                <dt>Current minimum</dt>
                <dd>
                  {data.applied.level || "Unavailable"} ·{" "}
                  {data.applied.source || "Unavailable"}
                </dd>
              </div>
              <div>
                <dt>
                  Effective policy
                  <Help>
                    The Infrastructure logging row is the startup snapshot. This
                    runtime override is persisted, audited and synchronized
                    across replicas. YAML remains the baseline.
                  </Help>
                </dt>
                <dd>
                  {data.effective.level} ·{" "}
                  {data.effective.source || "Unavailable"}
                </dd>
              </div>
              <div>
                <dt>Configuration version</dt>
                <dd>{data.version}</dd>
              </div>
            </dl>

            {!data.applied.level && (
              <p role="status">
                This process has no available owned logging controller. Changes
                are unavailable.
              </p>
            )}
            {manage && !canEdit && (
              <p role="status">
                Management access is unavailable. Refresh configuration or sign
                in again.
              </p>
            )}
            {canEdit && data.applied.level && (
              <form
                onSubmit={(event) => {
                  event.preventDefault();
                  void save(false);
                }}
              >
                <label>
                  Minimum logging level
                  <select
                    aria-label="Minimum logging level"
                    disabled={busy}
                    value={currentDraft?.level ?? data.effective.level}
                    onChange={(event) =>
                      setDraft({
                        access,
                        level: event.target.value as LogLevel,
                        version: currentDraft?.version ?? data.version,
                      })
                    }
                  >
                    {loggingLevels.map((value) => (
                      <option key={value} value={value}>
                        {value}
                      </option>
                    ))}
                  </select>
                </label>
                {stale && (
                  <p role="status">
                    Draft version {currentDraft.version}; current version{" "}
                    {data.version}. Review your selection before adopting the
                    current version.
                  </p>
                )}
                <div className="logging-control__actions">
                  <button
                    className="identity-button"
                    type="submit"
                    disabled={busy || conflict || !currentDraft || stale}
                  >
                    Save logging level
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
                    Revert logging to YAML
                  </button>
                  {currentDraft && (
                    <button
                      className="identity-button"
                      type="button"
                      disabled={busy}
                      onClick={() => setDraft(null)}
                    >
                      Cancel logging draft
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
