import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import {
  databaseBoundKeys,
  databaseBoundsBody,
  databaseBoundsDraft,
  describeSource,
  describeWarning,
  readDatabaseSettings,
  savePinsDerivedAdmin,
  validBound,
  type DatabaseBoundKey,
  type DatabaseBounds,
  type DatabaseSettingsState,
} from "./databaseBounds";
import "./BootPolicyControl.css";
import "./DatabaseBoundsControl.css";

// The database step bounds and pool shares: what this instance applies,
// where each value came from, and what its next restart applies. The three
// step bounds are saved here (boot_settings_management) and adopted by each
// replica at its next restart.
export function DatabaseBoundsControl({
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
    (config.features.boot_settings_management === true ||
      config.features.boot_settings_view === true) &&
    ["admin", "viewer"].includes(config.admin_role) &&
    can(config, "boot_settings:read");
  const manage =
    allowed &&
    config.features.boot_settings_management === true &&
    config.can_manage &&
    can(config, "boot_settings:manage");
  const access = `${config.admin_user_id}:${config.admin_role}:${allowed}:${manage}:${csrf}`;
  const latest = useRef(access);
  latest.current = access;
  const request = useRef(0);
  const [state, setState] = useState<DatabaseSettingsState | null>(null);
  const [draft, setDraft] = useState<{
    version: number;
    bounds: DatabaseBounds;
  } | null>(null);
  const [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [conflict, setConflict] = useState(false),
    [reload, setReload] = useState(0);

  useEffect(() => {
    if (!allowed) return;
    const id = ++request.current,
      abort = new AbortController();
    const current = () =>
      !abort.signal.aborted &&
      request.current === id &&
      latest.current === access;
    setBusy(true);
    setError("");
    void api<unknown>("/database-settings", { signal: abort.signal })
      .then((value) => {
        const parsed = readDatabaseSettings(value);
        if (!parsed) throw new Error("Invalid database settings response");
        if (current()) {
          setState(parsed);
          setConflict(false);
        }
      })
      .catch(() => {
        if (current()) {
          setState(null);
          setError(
            "Database settings are unavailable. Reload after access or service recovery.",
          );
        }
      })
      .finally(() => {
        if (current()) setBusy(false);
      });
    return () => {
      request.current++;
      abort.abort();
    };
  }, [access, allowed, reload]);

  async function save(revert: boolean) {
    if (!manage || busy || !state || conflict) return;
    const body = revert
      ? JSON.stringify({ version: state.version })
      : draft && databaseBoundsBody(draft.version, draft.bounds);
    if (!body || (revert && !state.override)) return;
    const id = ++request.current;
    const current = () => request.current === id && latest.current === access;
    setBusy(true);
    setError("");
    try {
      const value = await api<unknown>(
        "/database-settings",
        { method: revert ? "DELETE" : "PUT", body },
        csrf,
      );
      if (!current()) return;
      setDraft(null);
      setState(readDatabaseSettings(value));
      await onChanged();
    } catch (cause: unknown) {
      if (!current()) return;
      const status = (cause as { status?: number })?.status;
      if (status === 409) {
        setConflict(true);
        setError(
          "Configuration changed. Your draft is kept; reload and review the latest values.",
        );
      } else if (status === 400) {
        setError(
          "Each bound must be a duration from 250ms to 30s, for example 2s or 1500ms.",
        );
      } else {
        setError(
          "Update outcome unavailable. Reload current settings before trying again.",
        );
      }
    } finally {
      if (current()) setBusy(false);
    }
  }

  if (!allowed) return null;
  const form = draft?.bounds ?? (state && databaseBoundsDraft(state));
  const formValid =
    !!form && databaseBoundKeys.every((key) => validBound(form[key]));
  function update(key: DatabaseBoundKey, value: string) {
    if (state && form)
      setDraft({
        version: draft?.version ?? state.version,
        bounds: { ...form, [key]: value },
      });
  }
  return (
    <InsightPanel
      title="Database step bounds"
      description="How long each kind of database step may take, and how the connection pool is shared between them. Every value applies when a gateway restarts; saving here does not change a running gateway."
      action="Reload database settings"
      loading={busy}
      onRefresh={() => {
        setConflict(false);
        setReload((n) => n + 1);
      }}
    >
      <div className="boot-policy-control database-bounds">
        {error && <p role="alert">{error}</p>}
        {state && (
          <>
            <dl className="boot-policy-control__identity">
              <div>
                <dt>Gateway instance</dt>
                <dd>
                  <code>{state.process_instance_id}</code>
                </dd>
              </div>
              <div>
                <dt>
                  Restart state
                  <Help>
                    A value saved here beats the YAML from the next restart on;
                    Revert to YAML removes it. Each replica adopts the values at
                    its own restart.
                    {savePinsDerivedAdmin(state)
                      ? " Saving writes all three values: the console step timeout, now derived from admission_timeout, is saved as shown and no longer follows it."
                      : ""}
                  </Help>
                </dt>
                <dd>
                  {state.pending_restart
                    ? "Restart pending: the next start applies new values"
                    : "Current values match the next start"}
                </dd>
              </div>
            </dl>

            <div className="boot-policy-control__values">
              {state.settings.map((row) => (
                <section key={row.name} aria-label={row.label}>
                  <h3>{row.label}</h3>
                  <code>storage.database.{row.name}</code>
                  <dl>
                    <div>
                      <dt>Now</dt>
                      <dd>
                        {row.value} · {describeSource(row, row.source)}
                      </dd>
                    </div>
                    <div>
                      <dt>Next restart</dt>
                      <dd>
                        {row.desired} ·{" "}
                        {describeSource(row, row.desired_source)}
                      </dd>
                    </div>
                    <div>
                      <dt>YAML</dt>
                      <dd>{row.yaml ?? "not set"}</dd>
                    </div>
                  </dl>
                </section>
              ))}
            </div>
            {state.warnings.length > 0 && (
              <div role="status">
                <p>These settings work against each other now:</p>
                <ul>
                  {state.warnings.map((w) => (
                    <li key={w.check}>{describeWarning(w)}</li>
                  ))}
                </ul>
              </div>
            )}
            {state.pending_restart && state.desired_warnings.length > 0 && (
              <div role="status">
                <p>After the next restart:</p>
                <ul>
                  {state.desired_warnings.map((w) => (
                    <li key={w.check}>{describeWarning(w)}</li>
                  ))}
                </ul>
              </div>
            )}
            {manage && form && (
              <form
                onSubmit={(e) => {
                  e.preventDefault();
                  void save(false);
                }}
              >
                <div className="boot-policy-control__fields">
                  {databaseBoundKeys.map((key) => {
                    const row = state.settings.find((r) => r.name === key)!;
                    return (
                      <div key={key} className="field-with-help">
                        <label>
                          Next {row.label.toLowerCase()}
                          <input
                            aria-label={`Next ${row.label.toLowerCase()}`}
                            value={form[key]}
                            disabled={busy}
                            onChange={(e) => update(key, e.target.value)}
                          />
                        </label>
                        <Help>
                          {row.minimum}–{row.maximum}; default {row.default}.
                        </Help>
                      </div>
                    );
                  })}
                </div>
                {draft && !formValid && (
                  <p role="status">
                    Use a duration from 250ms to 30s in each field, for example
                    2s or 1500ms.
                  </p>
                )}
                {form.admission_timeout &&
                  validBound(form.admission_timeout) &&
                  form.admission_timeout.trim() === "250ms" && (
                    <p role="status">
                      A request whose admission takes longer than 250ms is
                      refused with 503: keep room for a few database round
                      trips.
                    </p>
                  )}
                <div className="boot-policy-control__actions">
                  <button
                    className="identity-button"
                    type="submit"
                    disabled={busy || conflict || !draft || !formValid}
                  >
                    Save for next restart
                  </button>
                  <button
                    className="identity-button"
                    type="button"
                    disabled={busy || conflict || state.override === null}
                    onClick={() => void save(true)}
                  >
                    Revert to YAML
                  </button>
                  {draft && (
                    <button
                      className="identity-button"
                      type="button"
                      disabled={busy}
                      onClick={() => setDraft(null)}
                    >
                      Cancel draft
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
