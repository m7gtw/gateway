import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import {
  canReadManagedKeyCache,
  managedKeyCachePath,
  managedKeyCacheDraft,
  managedKeyCacheReasons,
  parseManagedKeyCacheDraft,
  readManagedKeyCacheState,
  type ManagedKeyCacheDraft,
  type ManagedKeyCacheState,
} from "./managedKeyCachePolicy";
import "./ManagedKeyCacheControl.css";

export function ManagedKeyCacheControl({
  config,
  csrf,
  onChanged,
}: {
  config: Config;
  csrf: string;
  onChanged: () => Promise<void>;
}) {
  const allowed = canReadManagedKeyCache(config);
  const manage =
    allowed &&
    config.admin_role === "admin" &&
    config.can_manage &&
    can(config, "features:manage");
  const access = JSON.stringify([
    config.admin_user_id,
    config.admin_role,
    [...config.permissions].sort(),
    allowed,
    manage,
    csrf,
    config.features.managed_key_cache,
    config.features.attribution_requirements,
    config.features.identity_ownership,
    config.features.mcp_user_oauth,
    config.features.source_ip_controls,
  ]);
  const latest = useRef(access);
  latest.current = access;
  const latestConfig = useRef(config);
  latestConfig.current = config;
  const generation = useRef(0);
  const active = useRef<AbortController | null>(null);
  const [deniedConfig, setDeniedConfig] = useState<Config | null>(null);
  const editable = manage && deniedConfig !== config;
  const [loaded, setLoaded] = useState<{
    access: string;
    state: ManagedKeyCacheState;
  } | null>(null);
  const [draft, setDraft] = useState<{
    access: string;
    policy: ManagedKeyCacheDraft;
    version: number;
    base: string;
  } | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [reload, setReload] = useState(0);
  const [conflict, setConflict] = useState(false);
  const [conflictReload, setConflictReload] = useState(-1);
  const data = allowed && loaded?.access === access ? loaded.state : null;
  const currentDraft = editable && draft?.access === access ? draft : null;
  const stale =
    !!currentDraft &&
    !!data &&
    (currentDraft.version !== data.version ||
      currentDraft.base !== data.base_fingerprint);
  const invalidate = () => {
    generation.current++;
    active.current?.abort();
    setLoaded(null);
    setDraft(null);
    setDeniedConfig(latestConfig.current);
  };
  useEffect(() => {
    const id = ++generation.current,
      controller = new AbortController();
    active.current?.abort();
    active.current = controller;
    setLoaded(null);
    setError("");
    setDraft((d) => (d?.access === access && manage ? d : null));
    if (!allowed) {
      setBusy(false);
      return () => controller.abort();
    }
    const current = () =>
      !controller.signal.aborted &&
      generation.current === id &&
      latest.current === access;
    setBusy(true);
    void api<unknown>(managedKeyCachePath, { signal: controller.signal })
      .then((raw) => {
        const state = readManagedKeyCacheState(raw);
        if (!state) throw new Error("Invalid policy state");
        if (current()) {
          setLoaded({ access, state });
          if (!currentDraft) setConflict(false);
        }
      })
      .catch(async (cause: unknown) => {
        if (!current()) return;
        const denied = [401, 403, 404].includes(
          (cause as { status?: number })?.status || 0,
        );
        if (denied) {
          invalidate();
          setBusy(false);
        }
        setError(
          "Managed key cache policy is unavailable. Reload after access or service recovery.",
        );
        if (denied) await onChanged().catch(() => {});
      })
      .finally(() => {
        if (current()) setBusy(false);
      });
    return () => {
      generation.current++;
      controller.abort();
    };
  }, [access, allowed, manage, reload, config.version]);
  // The effective security.managed_key_cache policy, under the YAML name.
  const managed_key_cache = data?.effective;
  const form =
    currentDraft?.policy ??
    (data ? managedKeyCacheDraft(data.override ?? data.effective) : null);
  function update(field: keyof ManagedKeyCacheDraft, value: string) {
    if (!data || !form || !editable) return;
    setDraft({
      access,
      policy: { ...form, [field]: value },
      version: currentDraft?.version ?? data.version,
      base: currentDraft?.base ?? data.base_fingerprint,
    });
  }
  async function mutate(revert: boolean) {
    if (
      !editable ||
      !data ||
      busy ||
      stale ||
      conflict ||
      (revert ? !data.override : !form || !parseManagedKeyCacheDraft(form))
    )
      return;
    const id = ++generation.current,
      controller = new AbortController();
    active.current?.abort();
    active.current = controller;
    const current = () =>
      !controller.signal.aborted &&
      generation.current === id &&
      latest.current === access;
    setBusy(true);
    setError("");
    setDraft(
      currentDraft ?? {
        access,
        policy: form!,
        version: data.version,
        base: data.base_fingerprint,
      },
    );
    try {
      await api(
        managedKeyCachePath,
        {
          method: revert ? "DELETE" : "PUT",
          signal: controller.signal,
          body: JSON.stringify({
            version: currentDraft?.version ?? data.version,
            expected_base_fingerprint:
              currentDraft?.base ?? data.base_fingerprint,
            ...(revert
              ? {}
              : { managed_key_cache: parseManagedKeyCacheDraft(form!) }),
          }),
        },
        csrf,
      );
      if (!current()) return;
      setDraft(null);
      await onChanged();
      if (current()) setReload((n) => n + 1);
    } catch (cause: unknown) {
      if (!current()) return;
      const status = (cause as { status?: number })?.status;
      if (status === 409) {
        setConflict(true);
        setConflictReload(reload);
        setError(
          "Configuration changed. Your draft and reviewed version are preserved; reload policy, then review the new version before saving.",
        );
      } else {
        if ([401, 403, 404].includes(status || 0)) {
          invalidate();
          setBusy(false);
          await onChanged().catch(() => {});
        } else setLoaded(null);
        setError(
          "Update outcome unavailable. Reload current policy before trying again.",
        );
      }
    } finally {
      if (current()) setBusy(false);
    }
  }
  if (!allowed) return null;
  return (
    <InsightPanel
      title="Managed key authentication cache"
      description="An optional local authentication snapshot for previously verified managed bearer keys. It does not make PostgreSQL, authorization or financial checks optional."
      action="Reload managed key cache policy"
      loading={busy}
      onRefresh={() => setReload((n) => n + 1)}
    >
      <div className="managed-key-cache-control">
        {error && <p role="alert">{error}</p>}
        {data && (
          <>
            <dl>
              <div>
                <dt>Operational flag</dt>
                <dd>{data.enabled ? "Enabled" : "Disabled"}</dd>
              </div>
              <div>
                <dt>
                  Policy eligibility
                  <Help>
                    Eligibility is not database health, a permission grant or
                    proof of a cache hit. Attribution requirements and financial
                    ownership stay live; MCP user OAuth also requires current
                    key owner proof. JWT, ephemeral realtime and administrator
                    sessions are outside this cache profile.
                  </Help>
                </dt>
                <dd>
                  {data.active
                    ? "Eligible for new managed bearer lookups"
                    : "Bypassed; live lookup applies"}
                </dd>
              </div>
              <div>
                <dt>Effective policy source</dt>
                <dd>{data.source}</dd>
              </div>
              <div>
                <dt>Effective TTL / outage tolerance</dt>
                <dd>
                  {data.effective.ttl} /{" "}
                  {data.effective.stale_on_database_error}
                </dd>
              </div>
              <div>
                <dt>Effective capacity</dt>
                <dd>
                  {managed_key_cache?.max_entries} entries /{" "}
                  {managed_key_cache?.max_bytes_mib} MiB
                </dd>
              </div>
            </dl>
            {data.bypass_reasons.length > 0 && (
              <ul aria-label="Cache bypass reasons">
                {data.bypass_reasons.map((reason) => (
                  <li key={reason}>{managedKeyCacheReasons[reason]}</li>
                ))}
              </ul>
            )}

            <dl aria-label="This replica cache counters">
              <div>
                <dt>
                  Entries / accounted bytes
                  <Help>
                    Counters belong to this replica. Accounted bytes are cache
                    weight, not process RSS. A restart is cold. Cache hits and
                    database failures never extend a credential's deadline.
                  </Help>
                </dt>
                <dd>
                  {data.cache.entries} / {data.cache.bytes}
                </dd>
              </div>
              <div>
                <dt>Hits / misses</dt>
                <dd>
                  {data.cache.hits} / {data.cache.misses}
                </dd>
              </div>
              <div>
                <dt>Stale hits / evictions</dt>
                <dd>
                  {data.cache.stale_hits} / {data.cache.evictions}
                </dd>
              </div>
            </dl>

            {editable && form && (
              <form
                onSubmit={(event) => {
                  event.preventDefault();
                  void mutate(false);
                }}
              >
                <p>
                  Configuration may be staged while the flag is disabled.
                  Changes apply to new managed bearer lookups, without a
                  restart. Increasing TTL or outage tolerance delays observation
                  of changes on other replicas; previously verified expiry and
                  retirement deadlines remain hard limits. Newly changed
                  deadlines on another replica are observed within the
                  configured windows. Downstream policy and quota checks still
                  fail closed.
                </p>
                <div className="managed-key-cache-control__fields">
                  {(
                    [
                      [
                        "ttl",
                        "Fresh TTL",
                        "0s–60s, whole milliseconds. Empty or 0s uses live lookup.",
                      ],
                      [
                        "stale_on_database_error",
                        "Stale on database error",
                        "0s–5m, whole milliseconds. Default 0s refuses stale authentication.",
                      ],
                      [
                        "max_entries",
                        "Maximum entries",
                        "1–65,536; raw 0 selects 4,096.",
                      ],
                      [
                        "max_bytes_mib",
                        "Maximum accounted MiB",
                        "1–64 MiB; raw 0 selects 8 MiB.",
                      ],
                    ] as const
                  ).map(([field, label, help]) => (
                    <div key={field}>
                      <label htmlFor={`managed-key-cache-${field}`}>
                        {label}
                      </label>
                      <input
                        id={`managed-key-cache-${field}`}
                        aria-describedby={`managed-key-cache-help-${field}`}
                        inputMode={
                          field.startsWith("max_") ? "numeric" : undefined
                        }
                        value={form[field]}
                        onChange={(e) => update(field, e.target.value)}
                        disabled={busy}
                      />
                      <small id={`managed-key-cache-help-${field}`}>
                        {help}
                      </small>
                    </div>
                  ))}
                </div>
                {!parseManagedKeyCacheDraft(form) && (
                  <p role="alert">
                    Use whole-millisecond durations and bounded whole-number
                    capacities.
                  </p>
                )}
                {stale && (
                  <p role="status">
                    Draft version {currentDraft!.version}; current version{" "}
                    {data.version}. Review the latest base and version before
                    keeping this draft.
                  </p>
                )}
                <div className="managed-key-cache-control__actions">
                  <button
                    className="identity-button primary"
                    disabled={
                      busy ||
                      stale ||
                      conflict ||
                      !parseManagedKeyCacheDraft(form)
                    }
                  >
                    Save managed key cache policy
                  </button>
                  <button
                    type="button"
                    className="identity-button"
                    disabled={busy || stale || conflict || !data.override}
                    onClick={() => void mutate(true)}
                  >
                    Revert managed key cache to YAML
                  </button>
                  {(stale || (conflict && reload > conflictReload)) && (
                    <button
                      type="button"
                      className="identity-button"
                      onClick={() => {
                        setDraft({
                          access,
                          policy: form,
                          version: data.version,
                          base: data.base_fingerprint,
                        });
                        setConflict(false);
                        setError("");
                      }}
                    >
                      Keep draft with reviewed current version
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
