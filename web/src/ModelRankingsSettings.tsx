import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { readRankingsSettings, type RankingsSettings } from "./modelRankings";
export function ModelRankingsSettings({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const allowed = Boolean(
    config.features.model_rankings_management &&
      config.features.model_rankings &&
      config.features.external_model_catalog &&
      can(config, "catalog:read") &&
      can(config, "config:read"),
  );
  const writable = allowed && can(config, "models:manage");
  const context = JSON.stringify([
    config.admin_user_id,
    config.admin_role,
    config.permissions,
    config.version,
    allowed,
    writable,
  ]);
  const current = useRef(context);
  current.current = context;
  const abort = useRef<AbortController | null>(null);
  const [result, setResult] = useState<{
    context: string;
    settings: RankingsSettings;
  } | null>(null);
  const [draft, setDraft] = useState({
    fetch_timeout: "30s",
    cache_ttl: "15m",
  });
  const [error, setError] = useState<{
      context: string;
      message: string;
    } | null>(null),
    [busy, setBusy] = useState(false),
    [conflict, setConflict] = useState(false),
    [reload, setReload] = useState(0);
  useEffect(() => {
    abort.current?.abort();
    setResult(null);
    setError(null);
    setConflict(false);
    setDraft({ fetch_timeout: "30s", cache_ttl: "15m" });
    if (!allowed) {
      setBusy(false);
      return;
    }
    const controller = new AbortController();
    abort.current = controller;
    setBusy(true);
    api<unknown>("/model-rankings/settings", { signal: controller.signal })
      .then((raw) => {
        if (!controller.signal.aborted && current.current === context) {
          const settings = readRankingsSettings(raw);
          setResult({ context, settings });
          setDraft(settings.effective);
        }
      })
      .catch(() => {
        if (!controller.signal.aborted && current.current === context)
          setError({
            context,
            message:
              "Ranking settings are unavailable for this identity or storage profile.",
          });
      })
      .finally(() => {
        if (!controller.signal.aborted && current.current === context)
          setBusy(false);
      });
    return () => controller.abort();
  }, [context, allowed, reload]);
  const settings = result?.context === context ? result.settings : null;
  async function mutate(remove: boolean) {
    if (!writable || !settings || busy || conflict) return;
    abort.current?.abort();
    const controller = new AbortController();
    abort.current = controller;
    setBusy(true);
    setError(null);
    try {
      await api<void>(
        "/model-rankings/settings",
        {
          method: remove ? "DELETE" : "PUT",
          signal: controller.signal,
          body: JSON.stringify(
            remove
              ? { version: settings.version }
              : { version: settings.version, model_rankings: draft },
          ),
        },
        csrf,
      );
      if (!controller.signal.aborted && current.current === context)
        setReload((value) => value + 1);
    } catch (e) {
      if (!controller.signal.aborted && current.current === context) {
        const status = (e as { status?: number }).status;
        if (status === 409) setConflict(true);
        setError({
          context,
          message:
            status === 409
              ? "Settings changed elsewhere. Reload settings and review before saving again."
              : status === 400
                ? "Use a fetch timeout from 1s to 2m and cache TTL from 1m to 24h."
                : status === 401 || status === 403
                  ? "Your current identity cannot change ranking settings."
                  : "Ranking settings could not be changed. Reload to verify the current state.",
        });
      }
    } finally {
      if (!controller.signal.aborted && current.current === context)
        setBusy(false);
    }
  }
  if (!allowed) return null;
  return (
    <details className="model-rankings-settings">
      <summary>Source fetch settings</summary>
      <p>
        Defaults: fetch timeout 30s; cache TTL 15m. Changes apply to new fetches
        and cache lookups, without a restart.
      </p>
      <button
        className="identity-button"
        disabled={busy}
        onClick={() => setReload((value) => value + 1)}
      >
        Reload settings
      </button>
      {error?.context === context && <p role="alert">{error.message}</p>}
      {settings && (
        <>
          <div className="model-rankings-settings-fields">
            <div>
              <label htmlFor="rankings-fetch-timeout">Fetch timeout</label>
              <input
                id="rankings-fetch-timeout"
                value={draft.fetch_timeout}
                readOnly={!writable}
                onChange={(e) =>
                  setDraft((value) => ({
                    ...value,
                    fetch_timeout: e.target.value,
                  }))
                }
              />
              <small>
                1s–2m · effective {settings.effective.fetch_timeout} ·{" "}
                {settings.sources.fetch_timeout}
              </small>
            </div>
            <div>
              <label htmlFor="rankings-cache-ttl">Cache TTL</label>
              <input
                id="rankings-cache-ttl"
                value={draft.cache_ttl}
                readOnly={!writable}
                onChange={(e) =>
                  setDraft((value) => ({ ...value, cache_ttl: e.target.value }))
                }
              />
              <small>
                1m–24h · effective {settings.effective.cache_ttl} ·{" "}
                {settings.sources.cache_ttl}
              </small>
            </div>
          </div>
          <p>
            Settings version {settings.version}.{" "}
            {settings.override
              ? "Console override active."
              : "Using the declarative baseline."}
          </p>
          {writable && (
            <div className="model-rankings-settings-actions">
              <button
                className="identity-button primary"
                disabled={
                  busy ||
                  conflict ||
                  !draft.fetch_timeout.trim() ||
                  !draft.cache_ttl.trim()
                }
                onClick={() => void mutate(false)}
              >
                Save ranking settings
              </button>
              <button
                className="identity-button"
                disabled={busy || conflict || !settings.override}
                onClick={() => void mutate(true)}
              >
                Revert ranking settings to YAML
              </button>
            </div>
          )}
        </>
      )}
    </details>
  );
}
