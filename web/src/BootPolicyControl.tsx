import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import {
  readBootPolicyState,
  bootPolicyBody,
  bootPolicyDraft,
  draftBootPolicy,
  bootPolicySpecs,
  type BootPolicyDraft,
  type BootPolicyKey,
  type BootPolicyState,
} from "./bootPolicyState";
import "./BootPolicyControl.css";

export function BootPolicyControl({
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
    config.features.boot_settings_management === true &&
    ["admin", "viewer"].includes(config.admin_role) &&
    can(config, "boot_settings:read");
  const manage =
    allowed && config.can_manage && can(config, "boot_settings:manage");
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
    value: BootPolicyState;
  } | null>(null);
  const [draft, setDraft] = useState<{
    access: string;
    policy: BootPolicyDraft;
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
    // V25 is the restart DTO that names the listen backlog.
    void api<unknown>("/boot-settings?parameter_catalog_version=25", {
      signal: abort.signal,
    })
      .then((value) => {
        const parsed = readBootPolicyState(value);
        if (!parsed) throw new Error("Invalid boot settings response");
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
          "Restart state is unavailable. Reload after access or service recovery.",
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
      !data.applied ||
      !data.desired ||
      conflict ||
      (!revert &&
        (!currentDraft ||
          !draftBootPolicy(currentDraft.policy) ||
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
        "/boot-settings",
        {
          method: revert ? "DELETE" : "PUT",
          signal: abort.signal,
          body: JSON.stringify(
            revert
              ? { version: data.version }
              : {
                  version: currentDraft!.version,
                  server: bootPolicyBody(
                    draftBootPolicy(currentDraft!.policy)!,
                  ),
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
  const stored = data?.override ?? data?.desired;
  const form = currentDraft?.policy ?? (stored && bootPolicyDraft(stored));
  function update(key: BootPolicyKey, value: string) {
    if (data && form)
      setDraft({
        access,
        version: currentDraft?.version ?? data.version,
        policy: { ...form, [key]: value },
      });
  }
  return (
    <InsightPanel
      title="Restart-required settings"
      description="Save the three HTTP listener timeouts and the listen backlog for the next startup. Saving, reverting or changing the management flag does not modify the running listener or restart your deployment."
      action="Reload restart state"
      loading={busy}
      onRefresh={() => setReload((n) => n + 1)}
    >
      <div className="boot-policy-control">
        {error && <p role="alert">{error}</p>}
        {data && (
          <>
            <dl className="boot-policy-control__identity">
              <div>
                <dt>Gateway instance</dt>
                <dd>
                  <code>{data.process_instance_id}</code>
                </dd>
              </div>
              <div>
                <dt>Configuration version</dt>
                <dd>{data.version}</dd>
              </div>
              <div>
                <dt>
                  Restart state
                  <Help>
                    The stored override is shared; desired and applied values,
                    sources and pending state are evaluated for this instance.
                    Each replica adopts the policy on its own restart. A change
                    of source ownership can be pending even when the values
                    match.
                  </Help>
                </dt>
                <dd>
                  {data.pending_restart === null
                    ? "Applied state unavailable"
                    : data.pending_restart
                      ? "Restart pending"
                      : "Current values and sources match"}
                </dd>
              </div>
            </dl>

            {!data.applied && (
              <p role="status">
                This factory has no owned HTTP startup observation. Applied and
                next-startup state are unknown; saving is unavailable.
              </p>
            )}
            {data.applied &&
              data.desired &&
              data.applied_sources &&
              data.desired_sources && (
                <div className="boot-policy-control__values">
                  {bootPolicySpecs.map((spec) => (
                    <section key={spec.key} aria-label={spec.label}>
                      <h3>{spec.label}</h3>
                      <code>server.{spec.key}</code>
                      <dl>
                        <div>
                          <dt>Current listener</dt>
                          <dd>
                            {data.applied![spec.key]} ·{" "}
                            {data.applied_sources![spec.key]}
                          </dd>
                        </div>
                        <div>
                          <dt>Next startup</dt>
                          <dd>
                            {data.desired![spec.key]} ·{" "}
                            {data.desired_sources![spec.key]}
                          </dd>
                        </div>
                      </dl>
                    </section>
                  ))}
                </div>
              )}
            {data.desired_sources?.read_timeout === "environment" && (
              <p role="status">
                An environment override wins for the request read timeout. Saved
                choices remain stored; restarting alone does not bypass that
                override.
              </p>
            )}
            {data.applied_sources &&
              Object.values(data.applied_sources).includes("console") && (
                <p className="feature-help">
                  Console-applied HTTP values are shown here. For compatibility,
                  the legacy Boot settings table shows those console-sourced
                  rows as Unavailable.
                </p>
              )}
            {manage && !canEdit && (
              <p role="status">
                Management access is unavailable. Refresh configuration or sign
                in again.
              </p>
            )}
            {canEdit && data.applied && data.desired && form && (
              <form
                onSubmit={(e) => {
                  e.preventDefault();
                  void save(false);
                }}
              >
                <p className="feature-help">
                  Saving replaces all four raw choices. An empty field selects
                  its compiled default; a zero duration is not accepted, a zero
                  backlog selects the default. The backlog takes effect on
                  Windows only; Linux and macOS keep their kernel limit. Set a
                  non-default backlog only once every replica runs this version:
                  older gateways cannot read it and stop syncing. Environment
                  precedence remains in force.
                </p>
                <div className="boot-policy-control__fields">
                  {bootPolicySpecs.map((spec) => (
                    <div key={spec.key} className="field-with-help">
                      <label>
                        Next {spec.label.toLowerCase()}
                        <input
                          aria-label={`Next ${spec.label.toLowerCase()}`}
                          inputMode={
                            spec.kind === "integer" ? "numeric" : undefined
                          }
                          value={form[spec.key]}
                          placeholder={`Empty uses ${spec.default}`}
                          disabled={busy}
                          onChange={(e) => update(spec.key, e.target.value)}
                        />
                      </label>
                      <Help>
                        {spec.minimum}–{spec.maximum}; empty uses {spec.default}
                        .
                      </Help>
                    </div>
                  ))}
                </div>
                {currentDraft && !draftBootPolicy(form) && (
                  <p role="status">
                    Use valid Go durations and a whole backlog number within
                    each field's bounds. Empty uses the compiled default; 0s is
                    invalid.
                  </p>
                )}
                {stale && (
                  <p role="status">
                    Draft version {currentDraft.version}; current version{" "}
                    {data.version}. Review before adopting the current version.
                  </p>
                )}
                <div className="boot-policy-control__actions">
                  <button
                    className="identity-button"
                    type="submit"
                    disabled={
                      busy ||
                      conflict ||
                      !currentDraft ||
                      stale ||
                      !draftBootPolicy(form)
                    }
                  >
                    Save for next startup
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
                    disabled={busy || conflict || data.override === null}
                    onClick={() => void save(true)}
                  >
                    Revert next startup to YAML
                  </button>
                  {currentDraft && (
                    <button
                      className="identity-button"
                      type="button"
                      disabled={busy}
                      onClick={() => setDraft(null)}
                    >
                      Cancel startup draft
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
