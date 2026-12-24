import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import {
  readDestinationPolicyState,
  destinationDraft,
  parseDestinationDraft,
  type DestinationDraftRow,
  type DestinationPolicyState,
} from "./destinationPolicyState";
import "./DestinationPolicyControl.css";

export function DestinationPolicyControl({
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
    config.features.log_destination_management === true &&
    ["admin", "viewer"].includes(config.admin_role) &&
    can(config, "destinations:read");
  const manage =
    allowed && config.can_manage && can(config, "destinations:manage");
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
    value: DestinationPolicyState;
  } | null>(null);
  const [draft, setDraft] = useState<{
    access: string;
    policy: DestinationDraftRow[];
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
    void api<unknown>("/log-destination-policy", { signal: abort.signal })
      .then((value) => {
        const parsed = readDestinationPolicyState(value);
        if (!parsed) throw new Error("Invalid destination policy response");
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
          "Destination configuration is unavailable. Reload after access or service recovery.",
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
          !parseDestinationDraft(currentDraft.policy, data.templates) ||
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
        "/log-destination-policy",
        {
          method: revert ? "DELETE" : "PUT",
          signal: abort.signal,
          body: JSON.stringify(
            revert
              ? { version: data.version }
              : {
                  version: currentDraft!.version,
                  destinations: parseDestinationDraft(
                    currentDraft!.policy,
                    data.templates,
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
  const rows =
    currentDraft?.policy ??
    (data ? destinationDraft(data.override ?? data.effective) : []);
  function edit(next: DestinationDraftRow[]) {
    if (data)
      setDraft({
        access,
        version: currentDraft?.version ?? data.version,
        policy: next,
      });
  }
  function update(i: number, patch: Partial<DestinationDraftRow>) {
    edit(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  }
  return (
    <InsightPanel
      title="Destination configuration"
      description="Create destination instances from operator-approved connection templates. Change batching and metadata without restarting; network targets and credential bindings require YAML and a rollout."
      action="Reload destination configuration"
      loading={busy}
      onRefresh={() => setReload((n) => n + 1)}
    >
      <div className="destination-policy-control">
        {error && <p role="alert">{error}</p>}
        {data && (
          <>
            <dl className="destination-policy-control__values">
              <div>
                <dt>Configuration version</dt>
                <dd>{data.version}</dd>
              </div>
              <div>
                <dt>Policy source</dt>
                <dd>{data.source}</dd>
              </div>
              <div>
                <dt>
                  Effective destinations
                  <Help>
                    Changes apply to new completions after each replica
                    refreshes. Accepted old batches drain to their old
                    destinations; delivery is bounded and best effort. Status
                    counters below belong to each worker generation.
                  </Help>
                </dt>
                <dd>{data.effective.length}</dd>
              </div>
            </dl>

            <details>
              <summary>
                Approved connection templates ({data.templates.length}) · trust
                changes require restart
              </summary>
              <ul>
                {data.templates.map((t) => (
                  <li key={t.id}>
                    <strong>{t.id}</strong> · {t.type} · <code>{t.target}</code>
                  </li>
                ))}
              </ul>
            </details>
            {!data.templates.length && (
              <p role="status">
                No approved templates. Declare connections in the YAML
                log_destinations block and roll out the gateway before creating
                instances here. This editor cannot choose new endpoints or
                environment secrets.
              </p>
            )}
            {manage && !canEdit && (
              <p role="status">
                Management access is unavailable. Refresh configuration or sign
                in again.
              </p>
            )}
            {canEdit && (
              <form
                onSubmit={(e) => {
                  e.preventDefault();
                  void save(false);
                }}
              >
                {rows.map((row, i) => (
                  <fieldset key={i} disabled={busy}>
                    <legend>Destination {i + 1}</legend>
                    <div className="destination-policy-control__fields">
                      <label>
                        Destination ID {i + 1}
                        <input
                          aria-label={`Destination ID ${i + 1}`}
                          value={row.id}
                          onChange={(e) => update(i, { id: e.target.value })}
                        />
                      </label>
                      <label>
                        Connection template {i + 1}
                        <select
                          aria-label={`Connection template ${i + 1}`}
                          value={row.template_id}
                          onChange={(e) =>
                            update(i, { template_id: e.target.value })
                          }
                        >
                          {data.templates.map((t) => (
                            <option key={t.id} value={t.id}>
                              {t.id} · {t.type}
                            </option>
                          ))}
                        </select>
                      </label>
                      <label>
                        Flush seconds {i + 1}
                        <input
                          aria-label={`Flush seconds ${i + 1}`}
                          inputMode="numeric"
                          value={row.flush_seconds}
                          onChange={(e) =>
                            update(i, { flush_seconds: e.target.value })
                          }
                        />
                        <small>1–300; 0 uses the default.</small>
                      </label>
                      <label>
                        Maximum batch {i + 1}
                        <input
                          aria-label={`Maximum batch ${i + 1}`}
                          inputMode="numeric"
                          value={row.max_batch}
                          onChange={(e) =>
                            update(i, { max_batch: e.target.value })
                          }
                        />
                        <small>1–5000; 0 uses the default.</small>
                      </label>
                      <label>
                        Object prefix {i + 1}
                        <input
                          aria-label={`Object prefix ${i + 1}`}
                          value={row.prefix}
                          onChange={(e) =>
                            update(i, { prefix: e.target.value })
                          }
                        />
                        <small>
                          Relative object path, up to 200 characters.
                        </small>
                      </label>
                      <label>
                        Service label {i + 1}
                        <textarea
                          aria-label={`Service label ${i + 1}`}
                          value={row.service}
                          onChange={(e) =>
                            update(i, { service: e.target.value })
                          }
                        />
                        <small>Up to 256 UTF-8 bytes; used by Datadog.</small>
                      </label>
                    </div>
                    <button
                      className="identity-button"
                      type="button"
                      onClick={() => edit(rows.filter((_, j) => j !== i))}
                    >
                      Remove destination {i + 1}
                    </button>
                  </fieldset>
                ))}
                {!rows.length && (
                  <p role="status">
                    This policy has no destinations. Saving it explicitly
                    disables delivery to every template.
                  </p>
                )}
                {currentDraft &&
                  !parseDestinationDraft(rows, data.templates) && (
                    <p role="status">
                      Use unique valid destination IDs, approved templates and
                      bounded values. Secret and endpoint fields cannot be
                      added.
                    </p>
                  )}
                {stale && (
                  <p role="status">
                    Draft version {currentDraft.version}; current version{" "}
                    {data.version}. Review before adopting the current version.
                  </p>
                )}
                <div className="destination-policy-control__actions">
                  <button
                    type="button"
                    className="identity-button"
                    disabled={
                      busy || rows.length >= 10 || !data.templates.length
                    }
                    onClick={() =>
                      edit([
                        ...rows,
                        {
                          id: "",
                          template_id: data.templates[0].id,
                          flush_seconds: "0",
                          max_batch: "0",
                          prefix: "",
                          service: "",
                        },
                      ])
                    }
                  >
                    Add destination
                  </button>
                  <button
                    type="button"
                    className="identity-button"
                    disabled={busy || !rows.length}
                    onClick={() => edit([])}
                  >
                    Disable all destinations
                  </button>
                  <button
                    type="submit"
                    className="identity-button"
                    disabled={
                      busy ||
                      conflict ||
                      !currentDraft ||
                      stale ||
                      !parseDestinationDraft(rows, data.templates)
                    }
                  >
                    Save destination configuration
                  </button>
                  {stale && (
                    <button
                      type="button"
                      className="identity-button"
                      disabled={busy}
                      onClick={() =>
                        setDraft({ ...currentDraft!, version: data.version })
                      }
                    >
                      Keep draft with current version
                    </button>
                  )}
                  <button
                    type="button"
                    className="identity-button"
                    disabled={busy || conflict || data.override === null}
                    onClick={() => void save(true)}
                  >
                    Revert destinations to YAML
                  </button>
                  {currentDraft && (
                    <button
                      type="button"
                      className="identity-button"
                      disabled={busy}
                      onClick={() => setDraft(null)}
                    >
                      Cancel destination draft
                    </button>
                  )}
                </div>
              </form>
            )}
            {!canEdit && (
              <ul>
                {data.effective.map((r) => (
                  <li key={r.id}>
                    <strong>{r.id}</strong> · template {r.template_id} ·{" "}
                    {r.flush_seconds}s / {r.max_batch} records · prefix{" "}
                    <code>{r.prefix || "(empty)"}</code>
                  </li>
                ))}
              </ul>
            )}
          </>
        )}
      </div>
    </InsightPanel>
  );
}
