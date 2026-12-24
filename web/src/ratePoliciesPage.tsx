import { Modal } from "./Modal";
import { useRecordColumns } from "./DataResourceList";
import { RowMenu } from "./RowMenu";
import { DataList } from "./DataList";
import { PageTitle } from "./PageTitle";
import { Help } from "./Help";
import { configParameterCatalog } from "./parameterCatalog.ts";
import { useEffect, useRef, useState } from "react";
import { Plus } from "lucide-react";
import {
  api,
  can,
  getConfig,
  type Config,
  type ManagedKey,
  type RatePolicy,
  type Team,
} from "./api";
import { Empty } from "./components";
import { ListToolbar } from "./ListToolbar";
import { matchesSearch } from "./listFilters";
import {
  legacyRateBounds,
  modelRate,
  policyEnforced,
  policyWritable,
  rateAccess,
  rateAuthority,
  rateDefinition,
  rateDraft,
  ratePayload,
  readRateStatus,
  readVersionedRateStatus,
  validRateDraft,
  type RateDraft,
  type RateStatusView,
  type RateWindow,
} from "./ratePolicyState";
import "./ratePoliciesPage.css";

type Editor = {
  access: string;
  version: number;
  draft: RateDraft;
  original: RatePolicy | null;
  conflict: boolean;
  reviewVersion: number | null;
};
const deniedSnapshots = new WeakSet<Config>();
const durationLabel = (w: RateWindow) =>
  w === "1d" ? "day" : w === "1h" ? "hour" : "minute";
const resetLabel = (value: string) =>
  new Date(value).toLocaleString(undefined, {
    timeZone: "UTC",
    dateStyle: "medium",
    timeStyle: "short",
  }) + " UTC";

export function RatePoliciesPage({
  config,
  csrf,
  onChanged,
  policyID,
}: {
  config: Config | null;
  csrf: string;
  onChanged: (value: Config) => void;
  policyID?: string;
}) {
  const [query, setQuery] = useState(""),
    [statusFilter, setStatusFilter] = useState(""),
    [subjectFilter, setSubjectFilter] = useState("");
  const [keys, setKeys] = useState<ManagedKey[]>([]),
    [teams, setTeams] = useState<Team[]>([]),
    [inventoryAccess, setInventoryAccess] = useState("");
  const [editor, setEditor] = useState<Editor | null>(null),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const [status, setStatus] = useState<{
      access: string;
      version: number;
      value: RateStatusView;
    } | null>(null),
    [statusError, setStatusError] = useState("");
  const access = rateAuthority(config, csrf),
    latest = useRef(access);
  latest.current = access;
  const operation = useRef(0),
    mutation = useRef<AbortController | null>(null);
  const definition = rateDefinition(configParameterCatalog(config)),
    caps = rateAccess(config?.rate_policy_access),
    bounds = legacyRateBounds(definition);
  const canRead = !!config && can(config, "rates:read"),
    manage =
      !!config &&
      can(config, "rates:manage") &&
      !!config.features.rate_policy_management;
  const current = editor?.access === access ? editor : null,
    draft = current?.draft;
  const { visible, menu } = useRecordColumns(
    config?.admin_user_id || config?.admin_role || "",
    "rate-policies",
    ["Ceilings", "Current usage", "Status"],
  );
  const statusOn =
    canRead &&
    !!(config?.features.rate_limits || config?.features.concurrency_limits);
  const currentStatus =
    status?.access === access && status.version === config?.version
      ? status.value
      : null;
  useEffect(() => {
    operation.current++;
    mutation.current?.abort();
    setEditor(null);
    setBusy(false);
    setError("");
    setKeys([]);
    setTeams([]);
    setInventoryAccess("");
    setStatus(null);
    setStatusError("");
  }, [access]);
  useEffect(
    () => () => {
      operation.current++;
      mutation.current?.abort();
    },
    [],
  );
  useEffect(() => {
    if (!manage || !config) return;
    const controller = new AbortController(),
      stamp = access;
    const requests = [
      can(config, "keys:read")
        ? api<{ data: ManagedKey[] }>("/keys", { signal: controller.signal })
        : Promise.resolve({ data: [] }),
      can(config, "teams:read")
        ? api<{ data: Team[] }>("/teams", { signal: controller.signal })
        : Promise.resolve({ data: [] }),
    ] as const;
    void Promise.all(requests)
      .then(([k, t]) => {
        if (!controller.signal.aborted && latest.current === stamp) {
          setKeys(k.data);
          setTeams(t.data);
          setInventoryAccess(stamp);
        }
      })
      .catch(() => {
        if (!controller.signal.aborted && latest.current === stamp)
          setError(
            "Identity choices are unavailable. Reload after access or service recovery.",
          );
      });
    return () => controller.abort();
  }, [access, manage]);
  useEffect(() => {
    setStatus(null);
    if (!statusOn || !config) return;
    const stamp = access,
      version = config.version;
    let active = true,
      generation = 0,
      controller: AbortController | null = null;
    const load = () => {
      controller?.abort();
      controller = new AbortController();
      const own = controller,
        turn = ++generation;
      void api<unknown>("/rate-policies/status?status_version=2", {
        signal: own.signal,
      })
        .then((raw) => {
          if (
            !active ||
            own.signal.aborted ||
            latest.current !== stamp ||
            turn !== generation
          )
            return;
          const value = readRateStatus(raw, config);
          if (!value) throw Error();
          setStatus({ access: stamp, version, value });
          setStatusError("");
        })
        .catch(() => {
          if (
            active &&
            !own.signal.aborted &&
            latest.current === stamp &&
            turn === generation
          ) {
            setStatus(null);
            setStatusError(
              "Current usage is unavailable or belongs to a different policy snapshot. Refresh configuration before reviewing it.",
            );
          }
        });
    };
    load();
    const timer = setInterval(load, 15000);
    return () => {
      active = false;
      controller?.abort();
      clearInterval(timer);
    };
  }, [access, statusOn, config?.version]);
  useEffect(() => {
    if (
      !policyID ||
      !config ||
      !manage ||
      !canRead ||
      deniedSnapshots.has(config)
    )
      return;
    const controller = new AbortController();
    const turn = operation.current;
    const active = () =>
      !controller.signal.aborted &&
      latest.current === access &&
      operation.current === turn;
    void getConfig(controller.signal)
      .then(async (next) => {
        if (!active()) return;
        let linked = next.rate_policies?.find((p) => p.id === policyID);
        if (
          rateAuthority(next, csrf) !== access ||
          !linked ||
          !policyWritable(linked, next)
        ) {
          setError("This rate policy is unavailable for editing.");
          return;
        }
        if (
          next.features.rate_limit_observe_mode &&
          !linked.mode &&
          (linked.rpm || linked.requests_per_window)
        ) {
          const raw = await api<unknown>(
            "/rate-policies/status?status_version=2",
            {
              signal: controller.signal,
            },
          );
          if (!active()) return;
          const counter = readVersionedRateStatus(raw, next)?.items.get(
            policyID,
          );
          if (!counter) {
            setError(
              "The current rate policy mode is unavailable for editing.",
            );
            return;
          }
          if (counter.wouldLimit !== undefined)
            linked = { ...linked, mode: "observe" };
        }
        onChanged(next);
        setEditor({
          access,
          version: next.version,
          draft: rateDraft(linked),
          original: linked,
          conflict: false,
          reviewVersion: null,
        });
      })
      .catch((cause: Error) => {
        if (active()) setError(cause.message);
      });
    return () => controller.abort();
  }, [access, canRead, manage, policyID]);
  function close() {
    operation.current++;
    mutation.current?.abort();
    setEditor(null);
    setBusy(false);
  }
  function edit(p: RatePolicy | null) {
    if (!config || !manage || deniedSnapshots.has(config)) return;
    close();
    setError("");
    setEditor({
      access,
      version: config.version,
      draft: p
        ? rateDraft(p)
        : {
            id: `rpm_${crypto.randomUUID().slice(0, 8)}`,
            subject: "team",
            subject_id: "",
            rpm: bounds.rpm.creation_preset,
            max_concurrent: 0,
            disabled: false,
            requests_per_window: 0,
            window: "1m",
            model_id: "",
            mode: "enforce",
          },
      original: p,
      conflict: false,
      reviewVersion: null,
    });
  }
  function change(patch: Partial<RateDraft>) {
    setEditor((v) =>
      v?.access === access ? { ...v, draft: { ...v.draft, ...patch } } : null,
    );
  }
  const writable =
    !!config &&
    !!current &&
    !deniedSnapshots.has(config) &&
    (!current.original || policyWritable(current.original, config)) &&
    policyWritable(current.draft, config);
  async function save() {
    if (
      !config ||
      !current ||
      !manage ||
      !writable ||
      busy ||
      current.conflict ||
      !validRateDraft(current.draft, definition)
    )
      return;
    const turn = ++operation.current,
      controller = new AbortController();
    mutation.current?.abort();
    mutation.current = controller;
    const valid = () =>
      latest.current === access &&
      turn === operation.current &&
      !controller.signal.aborted;
    setBusy(true);
    setError("");
    try {
      await api(
        `/rate-policies/${encodeURIComponent(current.draft.id)}`,
        {
          method: "PUT",
          signal: controller.signal,
          body: JSON.stringify({
            version: current.version,
            policy: ratePayload(
              current.draft,
              !!current.original && modelRate(current.original),
            ),
          }),
        },
        csrf,
      );
      if (!valid()) return;
      const next = await getConfig();
      if (!valid()) return;
      onChanged(next);
      close();
    } catch (cause) {
      if (!valid()) return;
      const code = (cause as { status?: number }).status;
      if ([401, 403, 404].includes(code || 0)) {
        deniedSnapshots.add(config);
        setKeys([]);
        setTeams([]);
        setStatus(null);
        close();
        setError(
          "Editing was denied; drafts were discarded. Refresh the console to review current access.",
        );
      } else if (code === 422)
        setError(
          "Policy validation failed. Review the fields without changing the original configuration version.",
        );
      else {
        setEditor((v) =>
          v?.access === access
            ? { ...v, conflict: true, reviewVersion: null }
            : null,
        );
        setError(
          code === 409
            ? "Configuration changed. Your draft keeps its original version until explicit review."
            : "Update outcome is unavailable. Reload and review the current configuration before another write.",
        );
      }
    } finally {
      if (valid()) setBusy(false);
    }
  }
  async function review() {
    if (!config || !current || busy) return;
    const stamp = access,
      turn = ++operation.current,
      controller = new AbortController();
    mutation.current?.abort();
    mutation.current = controller;
    const valid = () =>
      latest.current === stamp &&
      turn === operation.current &&
      !controller.signal.aborted;
    setBusy(true);
    try {
      const next = await getConfig(controller.signal);
      if (!valid()) return;
      onChanged(next);
      if (rateAuthority(next, csrf) === stamp)
        setEditor((v) =>
          v?.access === stamp ? { ...v, reviewVersion: next.version } : null,
        );
    } catch {
      if (valid()) setError("Configuration review is unavailable.");
    } finally {
      if (valid()) setBusy(false);
    }
  }
  async function remove(p: RatePolicy) {
    if (
      !config ||
      !manage ||
      !policyWritable(p, config) ||
      deniedSnapshots.has(config) ||
      busy ||
      !window.confirm(`${p.declared ? "Revert" : "Delete"} ${p.id}?`)
    )
      return;
    const turn = ++operation.current,
      controller = new AbortController();
    mutation.current?.abort();
    mutation.current = controller;
    const valid = () =>
      latest.current === access &&
      turn === operation.current &&
      !controller.signal.aborted;
    setBusy(true);
    setError("");
    try {
      await api(
        `/rate-policies/${encodeURIComponent(p.id)}`,
        {
          method: "DELETE",
          signal: controller.signal,
          body: JSON.stringify({ version: config.version }),
        },
        csrf,
      );
      if (!valid()) return;
      const next = await getConfig();
      if (valid()) onChanged(next);
    } catch (cause) {
      if (!valid()) return;
      const code = (cause as { status?: number }).status;
      if ([401, 403, 404].includes(code || 0)) {
        deniedSnapshots.add(config);
        setEditor(null);
        setKeys([]);
        setTeams([]);
        setStatus(null);
      }
      setError(
        code === 409
          ? "Configuration changed. Refresh before deleting or reverting this policy."
          : "Policy removal was not confirmed. Refresh configuration and access before another attempt.",
      );
    } finally {
      if (valid()) setBusy(false);
    }
  }
  if (
    !config ||
    !canRead ||
    (!config.features.rate_policy_management && !statusOn)
  )
    return (
      <Empty label="Rate policy management is disabled by configuration" />
    );
  const availableKeys =
      inventoryAccess === access ? keys.filter((k) => !k.revoked_at) : [],
    availableTeams = inventoryAccess === access ? teams : [];
  const keyChoices = [
    ...new Map(
      [
        ...availableKeys.map((k) => [k.id, `${k.alias} (${k.id})`] as const),
        ...config.keys.map(
          (k) => [k.id, `${k.principal} (${k.id}, YAML)`] as const,
        ),
      ].map((v) => [v[0], { id: v[0], label: v[1] }]),
    ).values(),
  ];
  const models = config.models.filter(
    (m) => !m.alias_of && !m.follows && !m.id.endsWith("/*") && m.id !== "*",
  );
  const subjectName = (p: RatePolicy) => {
    if (p.subject === "team" || p.subject === "end_user")
      return (
        availableTeams.find((t) => t.id === p.subject_id)?.name || p.subject_id
      );
    if (p.subject === "key" || p.subject === "key_model")
      return (
        availableKeys.find((k) => k.id === p.subject_id)?.alias ||
        config.keys.find((k) => k.id === p.subject_id)?.principal ||
        p.subject_id
      );
    return p.subject_id;
  };
  const policies = config.rate_policies.filter(
    (p) =>
      matchesSearch(
        query,
        p.id,
        p.subject_id,
        subjectName(p),
        p.subject,
        p.model_id,
        p.window,
      ) &&
      (!statusFilter ||
        (p.disabled ? "disabled" : "active") === statusFilter) &&
      (!subjectFilter || p.subject === subjectFilter),
  );
  return (
    <>
      <div className="page-heading">
        <PageTitle title="Rate policies">
          Fixed UTC request windows are shared across replicas. Legacy RPM
          admission stays separate; model windows count an authorized operation
          once before work. Concurrency caps count in-flight requests on each
          replica. Request ceilings grant no model access. TPM and spending use
          separate accounting.
        </PageTitle>
        {manage && (
          <button
            className="identity-button primary"
            disabled={busy || deniedSnapshots.has(config)}
            onClick={() => edit(null)}
          >
            <Plus size={16} />
            Add policy
          </button>
        )}
      </div>
      {error && (
        <div className="error-banner" role="alert">
          {error}
        </div>
      )}
      {statusError && (
        <div className="error-banner" role="alert">
          {statusError}
        </div>
      )}
      {draft && current && manage && (
        <Modal
          title={current.original ? "Edit rate policy" : "New rate policy"}
          onClose={close}
          busy={busy && !current.conflict}
          wide
          help={
            <Help>
              Draft configuration version {current.version}. Reload and review
              explicitly after a conflict.
            </Help>
          }
        >
          {error && (
            <p role="alert" className="identity-message">
              {error}
            </p>
          )}
          <div className="identity-form rate-policy-editor">
            <div className="panel-head">
              <div className="panel-head-actions">
                <button
                  className="identity-button primary"
                  disabled={
                    busy ||
                    !writable ||
                    current.conflict ||
                    !validRateDraft(draft, definition)
                  }
                  onClick={() => void save()}
                >
                  Save policy
                </button>
                {current.conflict && (
                  <button
                    className="identity-button"
                    disabled={busy}
                    onClick={() => void review()}
                  >
                    Reload policy snapshot for review
                  </button>
                )}
                {current.reviewVersion !== null && (
                  <button
                    className="identity-button"
                    disabled={busy || !writable}
                    onClick={() => {
                      setEditor((v) =>
                        v
                          ? {
                              ...v,
                              version: v.reviewVersion!,
                              reviewVersion: null,
                              conflict: false,
                            }
                          : null,
                      );
                      setError("");
                    }}
                  >
                    Keep draft with reviewed configuration version
                  </button>
                )}
              </div>
            </div>

            {!writable && (
              <p role="status">
                This policy profile is read only for the current metadata,
                access or license.
              </p>
            )}
            <div className="identity-grid">
              <label>
                Policy ID
                <input value={draft.id} readOnly />
              </label>
              <div className="field-with-help">
                <label>
                  Subject
                  <select
                    aria-label="Subject"
                    value={draft.subject}
                    disabled={busy || !writable}
                    onChange={(e) => {
                      const subject = e.target.value as RatePolicy["subject"],
                        isModel = modelRate({ subject });
                      if (isModel && !definition) return;
                      change({
                        subject,
                        subject_id: "",
                        model_id: "",
                        rpm: isModel ? 0 : bounds.rpm.creation_preset,
                        max_concurrent: 0,
                        requests_per_window: isModel
                          ? definition!.requests_per_window.creation_preset
                          : 0,
                        window: "1m",
                      });
                    }}
                  >
                    <option value="team">Team</option>
                    <option value="key">API key</option>
                    {config.features.end_user_rate_limits && (
                      <option value="end_user">Each end user of a team</option>
                    )}
                    {config.features.organizations && (
                      <option value="tenant">
                        Tenant organization (RPM and concurrency, all its teams)
                      </option>
                    )}
                    <option
                      value="model"
                      disabled={!definition || !caps.model_write}
                    >
                      Model
                    </option>
                    <option
                      value="key_model"
                      disabled={!definition || !caps.keymodel_write}
                    >
                      API key × model
                    </option>
                  </select>
                </label>
                {modelRate(draft) && (
                  <Help>
                    Exact canonical aliases only. Alias-of requests share their
                    canonical counter; dynamic wildcard profiles are excluded.
                    Disabled enforcement flags stage this configuration.
                  </Help>
                )}
              </div>
              <label>
                {draft.subject === "model"
                  ? "Canonical model"
                  : draft.subject === "key" || draft.subject === "key_model"
                    ? "API key"
                    : "Team"}
                <select
                  aria-label={
                    draft.subject === "model"
                      ? "Canonical model"
                      : draft.subject === "key" || draft.subject === "key_model"
                        ? "API key"
                        : "Team"
                  }
                  value={draft.subject_id}
                  disabled={busy || !writable}
                  onChange={(e) => change({ subject_id: e.target.value })}
                >
                  <option value="">
                    Select an active{" "}
                    {draft.subject === "model"
                      ? "canonical model"
                      : draft.subject === "key" || draft.subject === "key_model"
                        ? "key"
                        : "team"}
                  </option>
                  {draft.subject === "model"
                    ? models.map((m) => (
                        <option key={m.id} value={m.id}>
                          {m.id}
                          {m.disabled ? " (disabled)" : ""}
                        </option>
                      ))
                    : (draft.subject === "key" || draft.subject === "key_model"
                        ? keyChoices
                        : availableTeams.map((t) => ({
                            id: t.id,
                            label: `${t.name} (${t.id})`,
                          }))
                      ).map((v) => (
                        <option key={v.id} value={v.id}>
                          {v.label}
                        </option>
                      ))}
                </select>
              </label>
              {draft.subject === "key_model" && (
                <label>
                  Canonical model
                  <select
                    aria-label="Canonical model"
                    value={draft.model_id}
                    disabled={busy || !writable}
                    onChange={(e) => change({ model_id: e.target.value })}
                  >
                    <option value="">Select a canonical model</option>
                    {models.map((m) => (
                      <option key={m.id} value={m.id}>
                        {m.id}
                        {m.disabled ? " (disabled)" : ""}
                      </option>
                    ))}
                  </select>
                </label>
              )}
              {modelRate(draft) ? (
                <>
                  <label>
                    Requests per window
                    <input
                      type="number"
                      min={definition?.requests_per_window.minimum}
                      max={definition?.requests_per_window.maximum}
                      value={draft.requests_per_window}
                      disabled={busy || !writable}
                      onChange={(e) =>
                        change({ requests_per_window: Number(e.target.value) })
                      }
                    />
                  </label>
                  <label>
                    Window
                    <select
                      aria-label="Window"
                      value={draft.window}
                      disabled={busy || !writable}
                      onChange={(e) =>
                        change({ window: e.target.value as RateWindow })
                      }
                    >
                      {(definition?.window.values || [draft.window]).map(
                        (v) => (
                          <option
                            key={v}
                            value={v}
                            disabled={v !== "1m" && !caps.window_write}
                          >
                            {v === "1m"
                              ? "1 minute"
                              : v === "1h"
                                ? "1 hour"
                                : "1 day"}
                          </option>
                        ),
                      )}
                    </select>
                  </label>
                </>
              ) : (
                <>
                  <label>
                    Requests per minute (0 for none)
                    <input
                      type="number"
                      min={bounds.rpm.minimum}
                      max={bounds.rpm.maximum}
                      value={draft.rpm}
                      disabled={busy || !writable}
                      onChange={(e) => change({ rpm: Number(e.target.value) })}
                    />
                  </label>
                  {draft.subject !== "end_user" && (
                    <label>
                      Concurrent requests per replica (0 for none)
                      <input
                        type="number"
                        min={bounds.max_concurrent.minimum}
                        max={bounds.max_concurrent.maximum}
                        value={draft.max_concurrent}
                        disabled={busy || !writable}
                        onChange={(e) =>
                          change({ max_concurrent: Number(e.target.value) })
                        }
                      />
                      {!config.features.concurrency_limits &&
                        draft.max_concurrent > 0 && (
                          <small>
                            Staged: enforced once concurrency_limits is on.
                          </small>
                        )}
                    </label>
                  )}
                </>
              )}
              {(config.features.rate_limit_observe_mode ||
                draft.mode === "observe") && (
                <label>
                  Mode
                  <select
                    aria-label="Rate policy mode"
                    value={draft.mode}
                    disabled={busy || !writable}
                    onChange={(e) =>
                      change({
                        mode: e.target.value as RateDraft["mode"],
                        ...(e.target.value === "observe"
                          ? { max_concurrent: 0 }
                          : {}),
                      })
                    }
                  >
                    <option value="enforce">
                      Enforce: refuse past the limit
                    </option>
                    <option
                      value="observe"
                      disabled={!config.features.rate_limit_observe_mode}
                    >
                      Observe only: count, never refuse
                    </option>
                  </select>
                  {draft.mode === "observe" && (
                    <small>
                      Requests past the limit are admitted and counted as would
                      limit (status, gateway_rate_limit_would_limit_total, the
                      rate_limit_would_limit alert event).
                      {!config.features.rate_limit_observe_mode &&
                        " Needs rate_limit_observe_mode to save."}
                    </small>
                  )}
                </label>
              )}
              <label className="rate-policy-check">
                <input
                  type="checkbox"
                  checked={draft.disabled}
                  disabled={busy || !writable}
                  onChange={(e) => change({ disabled: e.target.checked })}
                />
                Disabled
              </label>
            </div>
          </div>
        </Modal>
      )}
      <ListToolbar
        label="Rate policies"
        query={query}
        onQuery={setQuery}
        count={policies.length}
        total={config.rate_policies.length}
        active={!!(query || statusFilter || subjectFilter)}
        onReset={() => {
          setQuery("");
          setStatusFilter("");
          setSubjectFilter("");
        }}
      >
        <select
          aria-label="Policy status"
          value={statusFilter}
          onChange={(e) => setStatusFilter(e.target.value)}
        >
          <option value="">Any status</option>
          <option value="active">Active</option>
          <option value="disabled">Disabled</option>
        </select>
        <select
          aria-label="Policy subject"
          value={subjectFilter}
          onChange={(e) => setSubjectFilter(e.target.value)}
        >
          <option value="">All subjects</option>
          <option value="key">Key</option>
          <option value="team">Team</option>
          {config.features.end_user_rate_limits && (
            <option value="end_user">End users of team</option>
          )}
          {config.features.organizations && (
            <option value="tenant">Tenant organization</option>
          )}
          <option value="model">Model</option>
          <option value="key_model">Key × model</option>
        </select>
        {menu}
      </ListToolbar>
      {!policies.length && (
        <div className="panel list-empty" data-records>
          {config.rate_policies.length
            ? "No rate policies match these filters."
            : "No rate policies yet."}
        </div>
      )}
      {policies.length > 0 && (
        <DataList
          records
          label="Rate policy results"
          columns={[
            { label: "Policy", width: "1.4fr" },
            { label: "Ceilings", width: "1.1fr" },
            { label: "Current usage", width: "1.8fr" },
            { label: "Status", width: "6rem" },
            { label: "", width: "6rem" },
          ].filter((column) => visible(column.label))}
        >
          {[...policies]
            .sort((a, b) => a.id.localeCompare(b.id))
            .map((p) => {
              const counter = currentStatus?.items.get(p.id),
                concurrent = currentStatus?.concurrency?.items.find(
                  (v) => v.id === p.id,
                ),
                isModel = modelRate(p),
                window = (p.window || "1m") as RateWindow,
                limit = isModel ? p.requests_per_window : p.rpm;
              return (
                <div className="identity-row rate-policy-card" key={p.id}>
                  <div>
                    <strong>{p.id}</strong>
                    <small>
                      {p.subject === "team"
                        ? "Team"
                        : p.subject === "end_user"
                          ? "Each end user of team"
                          : p.subject === "model"
                            ? "Model"
                            : p.subject === "key_model"
                              ? "API key × model"
                              : p.subject === "tenant"
                                ? "Organization"
                                : "API key"}{" "}
                      · <span title={p.subject_id}>{subjectName(p)}</span>
                      {p.model_id && <> · {p.model_id}</>}
                      {" · "}
                      {p.source === "console" ? "Console override" : "YAML"}
                    </small>
                  </div>
                  {visible("Ceilings") && (
                    <div>
                      {!!limit && (
                        <strong className="rate-policy-value">
                          {limit.toLocaleString()}{" "}
                          <small>requests / {durationLabel(window)}</small>
                        </strong>
                      )}
                      {!!p.max_concurrent && (
                        <strong className="rate-policy-value">
                          {p.max_concurrent.toLocaleString()}{" "}
                          <small>concurrent / replica</small>
                        </strong>
                      )}
                    </div>
                  )}
                  {visible("Current usage") && (
                    <div>
                      {!p.disabled &&
                        !!p.max_concurrent &&
                        config.features.concurrency_limits &&
                        concurrent && (
                          <div className="rate-policy-usage">
                            <small>
                              {concurrent.in_flight.toLocaleString()} in flight
                              on this replica
                            </small>
                          </div>
                        )}
                      {!p.disabled &&
                        !!limit &&
                        policyEnforced(config, p) &&
                        (counter ? (
                          <div className="rate-policy-usage">
                            <div className="bar-track" aria-hidden="true">
                              <div
                                style={{
                                  width: `${Math.min(100, (counter.used / counter.limit) * 100)}%`,
                                }}
                              />
                            </div>
                            <small>
                              {counter.used.toLocaleString()} admitted ·{" "}
                              {counter.remaining.toLocaleString()} remaining ·
                              resets {resetLabel(counter.resetsAt)}
                            </small>
                            {counter.wouldLimit !== undefined && (
                              <small
                                className="rate-policy-would-limit"
                                data-testid={`would-limit-${p.id}`}
                              >
                                Observe only:{" "}
                                {counter.wouldLimit.toLocaleString()} would have
                                been refused in this window,{" "}
                                {counter.wouldLimit15m!.toLocaleString()} in the
                                last 15 minutes
                              </small>
                            )}
                          </div>
                        ) : (
                          <small>
                            {p.subject === "end_user"
                              ? "Counters are separate for each end user; no aggregate remaining value."
                              : "Current usage unavailable or loading…"}
                          </small>
                        ))}
                    </div>
                  )}
                  {visible("Status") && (
                    <span
                      className={
                        "feature-status" +
                        (!p.disabled && policyEnforced(config, p)
                          ? " enabled"
                          : "")
                      }
                    >
                      {p.disabled
                        ? "Disabled"
                        : policyEnforced(config, p)
                          ? p.mode === "observe"
                            ? "Observing"
                            : "Active"
                          : "Staged"}
                    </span>
                  )}
                  <div>
                    {manage && (
                      <RowMenu label={`Manage ${p.id}`}>
                        <button
                          className="identity-button"
                          disabled={busy || deniedSnapshots.has(config)}
                          onClick={() => edit(p)}
                        >
                          Edit
                        </button>
                        {p.source === "console" && (
                          <button
                            className="identity-button"
                            disabled={
                              busy ||
                              deniedSnapshots.has(config) ||
                              !policyWritable(p, config)
                            }
                            onClick={() => void remove(p)}
                          >
                            {p.declared ? "Revert" : "Delete"}
                          </button>
                        )}
                      </RowMenu>
                    )}
                  </div>
                </div>
              );
            })}
        </DataList>
      )}
      <details className="feature-group">
        <summary>Rate enforcement</summary>
        <div className="list-empty">
          <span className={"feature-status" + (statusOn ? " enabled" : "")}>
            {config.features.rate_limits && config.features.concurrency_limits
              ? "Request limits and concurrency enforced"
              : config.features.rate_limits
                ? "Request limits enforced"
                : config.features.concurrency_limits
                  ? "Concurrency enforced"
                  : "Enforcement disabled"}
          </span>
        </div>
      </details>
    </>
  );
}
