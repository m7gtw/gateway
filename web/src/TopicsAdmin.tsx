import { Modal } from "./Modal";
import { Help } from "./Help";
import { useEffect, useState } from "react";
import { Lock, TriangleAlert } from "lucide-react";
import { api, can, type Config, type Team } from "./api";
import { localTime, utcTitle } from "./format";
import {
  count,
  embeddingChanged,
  embeddingLockText,
  runFacetNotes,
  runFacets,
  settingFields,
  settingsBlock,
  settingsDraft,
  validateSettings,
  type SettingField,
  type SettingsDraft,
  type TopicFacet,
  type TopicFindingKinds,
  type TopicRun,
  type TopicsSettings,
} from "./topicsModel.ts";

// The parts of the Topics screen that are not the explorer: the
// run history of a map, the facets (built in and a team's own), the kinds
// of findings, and the gateway-wide settings.

type ApiError = Error & {
  status?: number;
  body?: { error?: { code?: string } };
};

// --- run history ---

export function TopicRunHistory({ mapID }: { mapID: string }) {
  const [open, setOpen] = useState(false);
  const [runs, setRuns] = useState<TopicRun[] | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    setRuns(null);
    setError("");
    if (!open) return;
    const controller = new AbortController();
    api<{ runs: TopicRun[] }>(
      `/topics/maps/${encodeURIComponent(mapID)}/runs`,
      { signal: controller.signal },
    )
      .then((r) => setRuns(r.runs ?? []))
      .catch((e: Error) => {
        if (!controller.signal.aborted) setError(e.message);
      });
    return () => controller.abort();
  }, [mapID, open]);
  return (
    <details
      className="topics-panel topics-runs"
      open={open}
      onToggle={(e) => setOpen((e.target as HTMLDetailsElement).open)}
    >
      <summary>Run history</summary>
      <div className="topics-panel-body">
        {error && (
          <div className="journey-error" role="alert">
            {error}
          </div>
        )}
        {!runs && !error && <p className="drawer-intro">Loading runs…</p>}
        {runs && runs.length === 0 && (
          <p className="drawer-intro">
            No fit has run yet. The first one runs once enough units are
            summarised, or when a manager asks for a refresh.
          </p>
        )}
        {runs && runs.length > 0 && (
          <ol className="topics-run-list" aria-label="Fits of this map">
            {runs.map((run) => (
              <li key={run.id}>
                <div className="topics-run-head">
                  <span
                    className={`trace-chip topics-tone-${run.status === "succeeded" ? "ok" : run.status === "failed" ? "danger" : "muted"}`}
                  >
                    {run.status}
                  </span>
                  <strong>{run.kind}</strong>
                  <span title={utcTitle(run.started_at)}>
                    {localTime(run.started_at)}
                  </span>
                  {run.finished_at && (
                    <span className="topics-run-took">
                      took{" "}
                      {Math.max(
                        0,
                        Math.round(
                          (Date.parse(run.finished_at) -
                            Date.parse(run.started_at)) /
                            1000,
                        ),
                      )}{" "}
                      s
                    </span>
                  )}
                </div>
                {run.error && <p className="topics-run-error">{run.error}</p>}
                {runFacets(run).length > 0 && (
                  <div className="topics-table-wrap">
                    <div
                      className="topics-table topics-run-facets"
                      role="table"
                      aria-label={`Facets of run ${run.id}`}
                    >
                      <div className="topics-tr topics-th" role="row">
                        <span role="columnheader" className="topics-td-name">
                          Facet
                        </span>
                        {["Cohort", "Topics", "New", "Retired", "Outliers"].map(
                          (h) => (
                            <span
                              key={h}
                              role="columnheader"
                              className="topics-td-num"
                            >
                              {h}
                            </span>
                          ),
                        )}
                        <span role="columnheader">Notes</span>
                      </div>
                      {runFacets(run).map((f) => (
                        <div
                          key={f.facet}
                          className="topics-tr topics-row"
                          role="row"
                        >
                          <span role="cell" className="topics-td-name">
                            {f.facet}
                          </span>
                          {(
                            [
                              ["Cohort", f.cohort],
                              ["Topics", f.topics],
                              ["New", f.new_topics],
                              ["Retired", f.retired],
                              ["Outliers", f.outliers],
                            ] as [string, number][]
                          ).map(([label, v]) => (
                            <span
                              key={label}
                              role="cell"
                              className="topics-td-num"
                              data-label={label}
                            >
                              {count(v ?? 0)}
                            </span>
                          ))}
                          <span role="cell" data-label="Notes">
                            {runFacetNotes(f).join(" · ") || "—"}
                          </span>
                        </div>
                      ))}
                    </div>
                  </div>
                )}
              </li>
            ))}
          </ol>
        )}
      </div>
    </details>
  );
}

// --- facets ---

const blankFacet = { team_id: "", key: "", name: "", prompt: "", labels: "" };

export function TopicFacets({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [facets, setFacets] = useState<TopicFacet[] | null>(null);
  const [customOn, setCustomOn] = useState(false);
  const [maxPerTeam, setMaxPerTeam] = useState(0);
  const [teams, setTeams] = useState<Team[]>([]);
  const [error, setError] = useState("");
  const [draft, setDraft] = useState<typeof blankFacet | null>(null);
  const [formError, setFormError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState(false);
  const [tick, setTick] = useState(0);
  const canEdit =
    customOn &&
    !!config.features.topics_custom_facets &&
    can(config, "topics:manage");

  useEffect(() => {
    const controller = new AbortController();
    api<{ facets: TopicFacet[]; custom_facets: boolean; max_per_team: number }>(
      "/topics/facets",
      { signal: controller.signal },
    )
      .then((r) => {
        setFacets(r.facets ?? []);
        setCustomOn(!!r.custom_facets);
        setMaxPerTeam(r.max_per_team ?? 0);
        setError("");
      })
      .catch((e: Error) => {
        if (!controller.signal.aborted) setError(e.message);
      });
    return () => controller.abort();
  }, [tick]);
  useEffect(() => {
    if (!canEdit) return;
    api<{ data: Team[] }>("/teams")
      .then((r) => setTeams(r.data ?? []))
      .catch(() => setTeams([]));
  }, [canEdit]);

  const save = async () => {
    if (!draft) return;
    setBusy(true);
    setFormError("");
    try {
      await api(
        `/topics/facets/${encodeURIComponent(draft.key.trim())}`,
        {
          method: "PUT",
          body: JSON.stringify({
            team_id: draft.team_id,
            name: draft.name.trim(),
            prompt: draft.prompt.trim(),
            labels: draft.labels
              .split(",")
              .map((l) => l.trim())
              .filter(Boolean),
          }),
        },
        csrf,
      );
      setNotice(`Facet ${draft.key.trim()} was saved.`);
      setDraft(null);
      setTick((n) => n + 1);
    } catch (e) {
      setFormError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  const remove = async (f: TopicFacet) => {
    setBusy(true);
    setError("");
    try {
      await api(
        `/topics/facets/${encodeURIComponent(f.key)}?team=${encodeURIComponent(f.team_id ?? "")}`,
        { method: "DELETE" },
        csrf,
      );
      setNotice(`Facet ${f.key} was deleted.`);
      setTick((n) => n + 1);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="topics-section" aria-label="Facets">
      {error && (
        <div className="journey-error" role="alert">
          {error}
        </div>
      )}
      {notice && (
        <div className="success-banner topics-notice" role="status">
          {notice}
        </div>
      )}
      {!facets && !error && <p className="drawer-intro">Loading facets…</p>}
      <ul className="topics-facet-list" data-records aria-label="Facets">
        {(facets ?? []).map((f) => (
          <li key={`${f.team_id ?? ""}:${f.key}`}>
            <div className="topics-facet-head">
              <strong>{f.name}</strong>
              <code>{f.key}</code>
              <span className="trace-chip">
                {f.builtin ? "built in" : `team ${f.team_id}`}
              </span>
              {f.model_free && (
                <span className="trace-chip">no model call</span>
              )}
              <span className="trace-chip">version {f.version}</span>
              {!f.builtin && canEdit && (
                <span className="topics-facet-actions">
                  <button
                    type="button"
                    className="link-button"
                    onClick={() => {
                      setFormError("");
                      setDraft({
                        team_id: f.team_id ?? "",
                        key: f.key,
                        name: f.name,
                        prompt: f.prompt ?? "",
                        labels: (f.labels ?? []).join(", "),
                      });
                    }}
                  >
                    Edit
                  </button>
                  <button
                    type="button"
                    className="link-button"
                    disabled={busy}
                    onClick={() => void remove(f)}
                  >
                    Delete
                  </button>
                </span>
              )}
            </div>
            {(f.labels?.length ?? 0) > 0 && (
              <p className="topics-facet-labels">
                Labels: {f.labels?.join(", ")}
              </p>
            )}
            {f.prompt && (
              <details>
                <summary>What the summary model is asked</summary>
                <pre>{f.prompt}</pre>
              </details>
            )}
          </li>
        ))}
      </ul>
      {canEdit && !draft && (
        <button
          type="button"
          className="identity-button"
          onClick={() => {
            setFormError("");
            setDraft({ ...blankFacet, team_id: teams[0]?.id ?? "" });
          }}
        >
          New facet
        </button>
      )}
      {canEdit && draft && (
        <Modal
          title="Custom facet"
          onClose={() => setDraft(null)}
          busy={busy}
          help={
            <Help>
              Changing the prompt or the labels starts a new version: summaries
              of the old version are not mixed with the new one in a fit.
            </Help>
          }
        >
          {error && (
            <p role="alert" className="identity-message">
              {error}
            </p>
          )}
          <form
            className="topics-panel topics-facet-form"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
          >
            {formError && (
              <p className="journey-error" role="alert">
                {formError}
              </p>
            )}
            <div className="topics-form-grid">
              <label>
                <span>Team</span>
                <select
                  name="team_id"
                  value={draft.team_id}
                  onChange={(e) =>
                    setDraft({ ...draft, team_id: e.target.value })
                  }
                >
                  {!teams.some((t) => t.id === draft.team_id) && (
                    <option value={draft.team_id}>
                      {draft.team_id || "No team"}
                    </option>
                  )}
                  {teams.map((t) => (
                    <option key={t.id} value={t.id}>
                      {t.name || t.id}
                    </option>
                  ))}
                </select>
              </label>
              <label>
                <span>Key (2 to 32: a-z, 0-9, _)</span>
                <input
                  name="key"
                  type="text"
                  maxLength={32}
                  value={draft.key}
                  onChange={(e) => setDraft({ ...draft, key: e.target.value })}
                />
              </label>
              <label>
                <span>Name (at most 60 characters)</span>
                <input
                  name="name"
                  type="text"
                  maxLength={60}
                  value={draft.name}
                  onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                />
              </label>
              <label>
                <span>Labels (optional, comma separated, at most 16)</span>
                <input
                  name="labels"
                  type="text"
                  value={draft.labels}
                  onChange={(e) =>
                    setDraft({ ...draft, labels: e.target.value })
                  }
                />
              </label>
              <label className="topics-form-wide">
                <span>Prompt: what to summarise (at most 4000 characters)</span>
                <textarea
                  name="prompt"
                  rows={5}
                  maxLength={4000}
                  value={draft.prompt}
                  onChange={(e) =>
                    setDraft({ ...draft, prompt: e.target.value })
                  }
                />
              </label>
            </div>

            <div className="traces-dialog-foot">
              <button
                type="button"
                className="identity-button"
                onClick={() => setDraft(null)}
              >
                Cancel
              </button>
              <button
                type="submit"
                className="identity-button primary"
                disabled={
                  busy ||
                  !draft.team_id ||
                  !/^[a-z][a-z0-9_]{1,31}$/.test(draft.key.trim()) ||
                  !draft.name.trim() ||
                  !draft.prompt.trim()
                }
              >
                Save facet
              </button>
            </div>
          </form>
        </Modal>
      )}
      <details className="feature-group">
        <summary>About facets</summary>
        <p className="drawer-intro">
          A facet is one question asked of every unit: its answer is summarised
          and the summaries of a facet are grouped into topics. The built-in
          facets are the gateway's own;{" "}
          {customOn
            ? `a team can add up to ${count(maxPerTeam)} of its own.`
            : "a team's own facets need the topics_custom_facets feature."}
        </p>
      </details>
    </section>
  );
}

// --- findings ---

export function TopicFindings({
  config,
  onOpenAlerts,
}: {
  config: Config;
  onOpenAlerts?: () => void;
}) {
  const [data, setData] = useState<TopicFindingKinds | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    const controller = new AbortController();
    api<TopicFindingKinds>("/topics/findings", { signal: controller.signal })
      .then(setData)
      .catch((e: Error) => {
        if (!controller.signal.aborted) setError(e.message);
      });
    return () => controller.abort();
  }, []);
  const flagOn = !!config.features.topics_findings;
  return (
    <section className="topics-section" aria-label="Findings">
      {error && (
        <div className="journey-error" role="alert">
          {error}
        </div>
      )}
      {data && (
        <>
          <div
            className={`topics-callout${data.enabled ? "" : " is-warning"}`}
            role="status"
          >
            {data.enabled ? (
              <>
                <span>
                  Findings are on. They are listed on the Alerts screen with the
                  source <code>topics</code> or <code>insights</code>.
                </span>
                {onOpenAlerts && (
                  <button
                    type="button"
                    className="identity-button"
                    onClick={onOpenAlerts}
                  >
                    Open Alerts
                  </button>
                )}
              </>
            ) : (
              <span>
                Findings are off: none is raised.{" "}
                {flagOn
                  ? "The alert_rules feature is needed to raise them."
                  : "An administrator can turn on the topics_findings feature (it needs alert_rules) under Settings, Features."}
              </span>
            )}
          </div>
          <div className="topics-table-wrap" data-records>
            <div
              className="topics-table topics-findings"
              role="table"
              aria-label="Finding kinds"
            >
              <div className="topics-tr topics-th" role="row">
                <span role="columnheader" className="topics-td-name">
                  Kind
                </span>
                <span role="columnheader">Source</span>
                <span role="columnheader">Impact</span>
                <span role="columnheader">What it means</span>
              </div>
              {data.kinds.map((k) => (
                <div key={k.kind} className="topics-tr topics-row" role="row">
                  <span role="cell" className="topics-td-name">
                    <code>{k.kind}</code>
                  </span>
                  <span role="cell" data-label="Source">
                    {k.source}
                  </span>
                  <span role="cell" data-label="Impact">
                    {k.impact}
                  </span>
                  <span role="cell" className="topics-td-wrap">
                    {k.summary}
                  </span>
                </div>
              ))}
            </div>
          </div>
          <h3 aria-label="Thresholds">
            Thresholds
            <Help>
              The thresholds are part of the Topics settings (the{" "}
              <code>findings</code> group).
            </Help>
          </h3>
          <dl className="topic-facts" aria-label="Finding thresholds">
            {Object.entries(data.thresholds).map(([name, value]) => (
              <div key={name}>
                <dt>
                  <code>findings.{name}</code>
                </dt>
                <dd>
                  {Array.isArray(value)
                    ? value.length
                      ? value.join(", ")
                      : "none"
                    : String(value)}
                </dd>
              </div>
            ))}
          </dl>
        </>
      )}
      <details className="feature-group">
        <summary>About findings</summary>
        <p className="drawer-intro">
          Findings are what the gateway notices by itself in topics and in
          stored spans, with no model call and no content read. Each one is
          raised as an alert, reopened when it returns and resolved when a pass
          no longer finds it.
        </p>
      </details>
    </section>
  );
}

// --- settings ---

const groups: SettingField["group"][] = [
  "Models",
  "Schedule",
  "Bounds",
  "Worker",
  "Findings",
];

export function TopicSettings({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const canConfigure = can(config, "topics:configure");
  const [settings, setSettings] = useState<TopicsSettings | null>(null);
  const [draft, setDraft] = useState<SettingsDraft>({});
  const [error, setError] = useState("");
  const [saveError, setSaveError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState(false);
  const [confirm, setConfirm] = useState("");
  const [tick, setTick] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    api<TopicsSettings>("/topics/settings", { signal: controller.signal })
      .then((s) => {
        setSettings(s);
        setDraft(settingsDraft(s.topics));
        setError("");
      })
      .catch((e: Error) => {
        if (!controller.signal.aborted) setError(e.message);
      });
    return () => controller.abort();
  }, [tick]);

  if (error)
    return (
      <div className="journey-error" role="alert">
        Could not load the settings. {error}
      </div>
    );
  if (!settings) return <p className="drawer-intro">Loading settings…</p>;

  const errors = validateSettings(draft);
  const lock = settings.embedding_lock;
  const lockBroken = embeddingChanged(draft, lock);
  const initial = settingsDraft(settings.topics);
  const dirty = settingFields.some(
    (f) => (draft[f.name] ?? "") !== (initial[f.name] ?? ""),
  );
  const write = async (method: "PUT" | "DELETE") => {
    setBusy(true);
    setSaveError("");
    setNotice("");
    try {
      await api(
        "/topics/settings",
        {
          method,
          body: JSON.stringify(
            method === "PUT"
              ? { version: settings.version, topics: settingsBlock(draft) }
              : { version: settings.version },
          ),
        },
        csrf,
      );
      setNotice(
        method === "PUT"
          ? "Settings saved. They apply at the next worker tick, with no restart."
          : "Settings reverted to the YAML block.",
      );
      setTick((n) => n + 1);
    } catch (e) {
      const err = e as ApiError;
      setSaveError(
        err.body?.error?.code === "version_conflict"
          ? "The settings changed since you opened them. Reload before saving."
          : err.message,
      );
    } finally {
      setBusy(false);
    }
  };
  const reset = async () => {
    setBusy(true);
    setSaveError("");
    setNotice("");
    try {
      const r = await api<{ deleted_summaries: number }>(
        "/topics/reset",
        { method: "POST", body: JSON.stringify({ confirm }) },
        csrf,
      );
      setConfirm("");
      setNotice(
        `Topics was reset: ${count(r.deleted_summaries)} summaries deleted. The embedding model can change now.`,
      );
      setTick((n) => n + 1);
    } catch (e) {
      setSaveError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  const control = (f: SettingField) => {
    const common = {
      id: `topics-setting-${f.name}`,
      name: f.name,
      disabled: !canConfigure || busy,
      "aria-invalid": errors[f.name] ? true : undefined,
      "aria-describedby": `topics-setting-${f.name}-help`,
      value: draft[f.name] ?? "",
    };
    const change = (value: string) =>
      setDraft((d) => ({ ...d, [f.name]: value }));
    if (f.kind === "severity")
      return (
        <select {...common} onChange={(e) => change(e.target.value)}>
          {["info", "warning", "critical"].map((s) => (
            <option key={s} value={s}>
              {s}
            </option>
          ))}
        </select>
      );
    if (f.kind === "model")
      return (
        <>
          <input
            {...common}
            type="text"
            maxLength={128}
            list="topics-model-aliases"
            placeholder={
              f.name === "naming_model" ? "Same as summary_model" : "Not set"
            }
            onChange={(e) => change(e.target.value)}
          />
        </>
      );
    return (
      <input
        {...common}
        type={f.kind === "int" || f.kind === "float" ? "number" : "text"}
        min={f.min}
        max={f.max}
        step={f.kind === "int" ? 1 : f.kind === "float" ? "any" : undefined}
        onChange={(e) => change(e.target.value)}
      />
    );
  };

  return (
    <section className="topics-section topics-settings" aria-label="Settings">
      <p className="drawer-intro">
        The <code>topics</code> block of the configuration, for the whole
        gateway. A save stores the block whole and replaces the YAML one;
        reverting returns to the YAML.{" "}
        {canConfigure
          ? ""
          : "Your role reads these settings; changing them takes topics:configure (the gateway administrator)."}
      </p>
      <div className="topics-settings-state">
        <span className="trace-chip">
          Source: {settings.source === "api" ? "console or API" : "YAML"}
        </span>
        <span className="trace-chip">Version {settings.version}</span>
        <span className="trace-chip">
          {settings.restart_required
            ? "Needs a restart"
            : "Applies at the next worker tick"}
        </span>
      </div>
      {lock.locked && (
        <div className="topics-callout is-warning" role="note">
          <Lock size={15} aria-hidden="true" />
          <span>{embeddingLockText(lock)}</span>
        </div>
      )}
      {saveError && (
        <div className="journey-error" role="alert">
          {saveError}
        </div>
      )}
      {notice && (
        <div className="success-banner topics-notice" role="status">
          {notice}
        </div>
      )}
      <form
        aria-label="Topics settings"
        onSubmit={(e) => {
          e.preventDefault();
          void write("PUT");
        }}
      >
        <datalist id="topics-model-aliases">
          {(config.models ?? []).map((m) => (
            <option key={m.id} value={m.id} />
          ))}
        </datalist>
        {groups.map((group) => (
          <fieldset key={group} className="topics-settings-group">
            <legend>{group}</legend>
            {settingFields
              .filter((f) => f.group === group)
              .map((f) => (
                <div
                  key={f.name}
                  className={`topics-setting${errors[f.name] ? " is-invalid" : ""}`}
                >
                  <label htmlFor={`topics-setting-${f.name}`}>
                    <code>{f.name}</code>
                  </label>
                  <div className="topics-setting-control">{control(f)}</div>
                  <p
                    className="topics-setting-help"
                    id={`topics-setting-${f.name}-help`}
                  >
                    {f.note} Default: {f.fallback}. Allowed: {f.bounds}.
                    {errors[f.name] && (
                      <strong className="topics-setting-error">
                        {" "}
                        {errors[f.name]}
                      </strong>
                    )}
                    {lock.locked &&
                      (f.name === "embedding_model" ||
                        f.name === "embedding_dimensions") && (
                        <strong className="topics-setting-error">
                          {lockBroken
                            ? " Locked: reset Topics before changing it."
                            : " Locked while summaries are embedded."}
                        </strong>
                      )}
                  </p>
                </div>
              ))}
          </fieldset>
        ))}
        {canConfigure && (
          <div className="topics-settings-actions">
            <button
              type="submit"
              className="identity-button primary"
              disabled={
                busy || !dirty || Object.keys(errors).length > 0 || lockBroken
              }
            >
              Save settings
            </button>
            <button
              type="button"
              className="identity-button"
              disabled={busy || !dirty}
              onClick={() => setDraft(initial)}
            >
              Discard changes
            </button>
            <button
              type="button"
              className="identity-button"
              disabled={busy || settings.source !== "api"}
              title={
                settings.source === "api"
                  ? "Removes the stored settings; the YAML block applies again"
                  : "The YAML block already applies"
              }
              onClick={() => void write("DELETE")}
            >
              Revert to YAML
            </button>
          </div>
        )}
      </form>
      {canConfigure && (
        <fieldset className="topics-settings-group topics-reset">
          <legend>Reset Topics</legend>
          <div className="topics-callout is-danger" role="note">
            <TriangleAlert size={15} aria-hidden="true" />
            <span>
              A reset deletes every stored summary, topic and assignment of
              every team. Maps stay and start again from nothing. It is the only
              way to change the embedding model or its size, and it cannot be
              undone.
            </span>
          </div>
          <label htmlFor="topics-reset-confirm">
            Type <code>delete summaries</code> to confirm
          </label>
          <div className="topics-reset-row">
            <input
              id="topics-reset-confirm"
              name="confirm"
              type="text"
              autoComplete="off"
              value={confirm}
              onChange={(e) => setConfirm(e.target.value)}
            />
            <button
              type="button"
              className="identity-button topics-danger"
              disabled={busy || confirm !== "delete summaries"}
              onClick={() => void reset()}
            >
              Reset Topics
            </button>
          </div>
        </fieldset>
      )}
    </section>
  );
}
