import { Modal } from "./Modal";
import { RowMenu } from "./RowMenu";
import { EvalsAction } from "./EvalsEmpty";
import { Help } from "./Help";
import { useEffect, useState } from "react";
import { X } from "lucide-react";
import { api, time } from "./api";
import { Identifier } from "./Identifier";
import { EvaluationSettings } from "./EvaluationSettings";

// Experiments as traces (experiment_traces) and regression
// suites (regression_suites): the dataset's version history with a diff
// and a note per version, an item's history with restore and the runs
// that used it, judging a past run again with a cost estimate, the
// suites and their CI verdicts, and the experiments an alias serves.

type Runner = <T>(
  action: () => Promise<T>,
  done: (r: T) => string,
) => Promise<T | undefined>;
type Sender = (
  path: string,
  method: string,
  body?: unknown,
  contentType?: string,
) => Promise<unknown>;

export type DatasetVersion = {
  version: number;
  at: string;
  added: number;
  changed: number;
  removed: number;
  items: number;
  actor?: string;
  source?: string;
  note?: string;
};

export type DatasetStat = {
  versions: number;
  experiments: number;
  last_run_id?: string;
  last_run_name?: string;
  last_run_at?: string;
};

type VersionedItem = {
  id: string;
  input: unknown;
  expected_output?: unknown;
  metadata?: unknown;
  valid_from: string;
  valid_to?: string;
  source?: string;
  source_trace_id?: string;
  source_span_id?: string;
  created_by?: string;
};

type Change = {
  item_id: string;
  change: "added" | "changed" | "removed";
  fields?: string[];
  before?: VersionedItem;
  after?: VersionedItem;
};

const show = (v: unknown) =>
  v === undefined || v === null
    ? "—"
    : typeof v === "string"
      ? v
      : JSON.stringify(v);

/** "+2 ~1 −0": what one version changed. */
export function changeSummary(v: DatasetVersion): string {
  return `+${v.added} ~${v.changed} −${v.removed}`;
}

/** The address of a trace (optionally at a span) in the console. */
export function traceHref(traceID: string, spanID?: string): string {
  return `#/traces/${encodeURIComponent(traceID)}${spanID ? `?span=${encodeURIComponent(spanID)}` : ""}`;
}

/** The dataset's versions, newest first, a diff between two of them, a
 * note per version, and the actions on a version: view the items as of
 * it, run an experiment on it. */
export function DatasetVersionsPanel({
  datasetID,
  canManage,
  busy,
  run,
  send,
  viewing,
  onView,
  onRunVersion,
  onClose,
}: {
  datasetID: string;
  canManage: boolean;
  busy: boolean;
  run: Runner;
  send: Sender;
  viewing?: string;
  onView: (at: string | undefined) => void;
  onRunVersion?: (at: string) => void;
  onClose: () => void;
}) {
  const [versions, setVersions] = useState<DatasetVersion[] | null>(null);
  const [error, setError] = useState("");
  const [diff, setDiff] = useState<{
    from: string;
    to: string;
    changes: Change[];
  } | null>(null);
  const [noteFor, setNoteFor] = useState<{ at: string; note: string } | null>(
    null,
  );
  const [reload, setReload] = useState(0);
  useEffect(() => {
    const abort = new AbortController();
    api<{ versions: DatasetVersion[] }>(
      `/evals/datasets/${encodeURIComponent(datasetID)}/versions`,
      { signal: abort.signal },
    )
      .then((r) => setVersions(r.versions || []))
      .catch((e) => {
        if (!abort.signal.aborted) setError((e as Error).message);
      });
    return () => abort.abort();
  }, [datasetID, reload]);
  async function compare(index: number) {
    if (!versions) return;
    const to = versions[index];
    const from = versions[index + 1];
    if (!from) return;
    setError("");
    try {
      const r = await api<{ changes: Change[] }>(
        `/evals/datasets/${encodeURIComponent(datasetID)}/diff?from=${encodeURIComponent(from.at)}&to=${encodeURIComponent(to.at)}`,
      );
      setDiff({ from: from.at, to: to.at, changes: r.changes || [] });
    } catch (e) {
      setError((e as Error).message);
    }
  }
  return (
    <section
      className="panel identity-form dataset-history"
      aria-label="Version history"
    >
      <div className="panel-head">
        <div className="heading-with-help">
          <h3>
            Version history
            {versions ? ` · ${versions.length} versions` : ""}
          </h3>
          <Help>
            Every write of the dataset is a version: an edit, a CSV import,
            items added from captures or spans, a restore. Compare a version
            with the one before it, view the items as they were, or run an
            experiment on that version.
          </Help>
        </div>
        <button
          className="icon-button"
          aria-label="Close version history"
          onClick={onClose}
        >
          <X size={16} />
        </button>
      </div>

      {error && <p role="alert">{error}</p>}
      {!versions && !error && <p>Loading versions…</p>}
      {versions && (
        <ol className="dataset-versions">
          {versions.map((v, i) => (
            <li key={v.at} aria-label={`Version ${v.version}`}>
              <div className="dataset-version-head">
                <strong>v{v.version}</strong>
                {i === 0 && <span className="evals-chip latest">latest</span>}
                {viewing === v.at && (
                  <span className="evals-chip baseline">viewing</span>
                )}
                <span
                  className="dataset-change"
                  title="added, changed, removed"
                >
                  {changeSummary(v)}
                </span>
                <small title={v.at}>{time(v.at)}</small>
              </div>
              <small className="dataset-version-meta">
                {v.items} items
                {v.source ? ` · ${v.source}` : ""}
                {v.actor ? ` · by ${v.actor}` : ""}
                {v.note ? ` · ${v.note}` : ""}
              </small>
              <div className="dataset-version-actions">
                {i + 1 < versions.length && (
                  <button
                    className="identity-link"
                    onClick={() => void compare(i)}
                    aria-label={`Compare version ${v.version} with version ${versions[i + 1].version}`}
                  >
                    Diff with v{versions[i + 1].version}
                  </button>
                )}
                <button
                  className="identity-link"
                  onClick={() => onView(i === 0 ? undefined : v.at)}
                >
                  {i === 0 ? "View latest" : "View items"}
                </button>
                {onRunVersion && canManage && (
                  <button
                    className="identity-link"
                    onClick={() => onRunVersion(v.at)}
                  >
                    Run experiment
                  </button>
                )}
                {canManage && (
                  <button
                    className="identity-link"
                    onClick={() => setNoteFor({ at: v.at, note: v.note || "" })}
                  >
                    {v.note ? "Edit note" : "Add note"}
                  </button>
                )}
              </div>
              {noteFor?.at === v.at && (
                <div className="dataset-note-form">
                  <input
                    aria-label="Version note"
                    maxLength={500}
                    value={noteFor.note}
                    placeholder="golden-2026-11, or what changed"
                    onChange={(e) =>
                      setNoteFor({ ...noteFor, note: e.target.value })
                    }
                  />
                  <button
                    className="identity-button"
                    disabled={busy}
                    onClick={async () => {
                      const ok = await run(
                        () =>
                          send(
                            `/evals/datasets/${encodeURIComponent(datasetID)}/version-notes`,
                            "POST",
                            noteFor,
                          ),
                        () => `Note of v${v.version} saved`,
                      );
                      if (ok !== undefined) {
                        setNoteFor(null);
                        setReload((n) => n + 1);
                      }
                    }}
                  >
                    Save note
                  </button>
                </div>
              )}
            </li>
          ))}
        </ol>
      )}
      {diff && (
        <div className="dataset-diff" aria-label="Version diff">
          <h4>
            Changes from {time(diff.from)} to {time(diff.to)}
          </h4>
          {!diff.changes.length && <p>No item changed.</p>}
          {diff.changes.map((c) => (
            <div key={c.item_id} className={`dataset-diff-item ${c.change}`}>
              <strong>
                {c.item_id} · {c.change}
                {c.fields?.length ? ` (${c.fields.join(", ")})` : ""}
              </strong>
              {(c.fields?.length ? c.fields : ["input", "expected_output"]).map(
                (f) => {
                  const pick = (it?: VersionedItem) =>
                    it
                      ? show(
                          f === "input"
                            ? it.input
                            : f === "expected_output"
                              ? it.expected_output
                              : it.metadata,
                        )
                      : "";
                  return (
                    <div className="dataset-diff-field" key={f}>
                      <small>{f}</small>
                      {c.before && <del>{pick(c.before)}</del>}
                      {c.after && <ins>{pick(c.after)}</ins>}
                    </div>
                  );
                },
              )}
            </div>
          ))}
        </div>
      )}
    </section>
  );
}

type ItemRun = {
  run_id: string;
  run_name: string;
  status: string;
  item_status: string;
  trace_id?: string;
  request_id?: string;
  item_version?: string;
  created_at: string;
};

/** One item: its versions with source and author, restore, and the runs
 * that ran it with their traces. */
export function DatasetItemHistory({
  datasetID,
  itemID,
  canManage,
  busy,
  run,
  send,
  onChanged,
  onClose,
}: {
  datasetID: string;
  itemID: string;
  canManage: boolean;
  busy: boolean;
  run: Runner;
  send: Sender;
  onChanged: () => void;
  onClose: () => void;
}) {
  const [data, setData] = useState<{
    versions: VersionedItem[];
    runs: ItemRun[];
  } | null>(null);
  const [error, setError] = useState("");
  const [reload, setReload] = useState(0);
  useEffect(() => {
    const abort = new AbortController();
    setError("");
    api<{ versions: VersionedItem[]; runs: ItemRun[] }>(
      `/evals/datasets/${encodeURIComponent(datasetID)}/items/${encodeURIComponent(itemID)}/history`,
      { signal: abort.signal },
    )
      .then(setData)
      .catch((e) => {
        if (!abort.signal.aborted) setError((e as Error).message);
      });
    return () => abort.abort();
  }, [datasetID, itemID, reload]);
  return (
    <section
      className="panel identity-form dataset-item-page"
      aria-label={`Item ${itemID}`}
    >
      <div className="panel-head">
        <h3>Item {itemID}</h3>
        <button
          className="icon-button"
          aria-label="Close item"
          onClick={onClose}
        >
          <X size={16} />
        </button>
      </div>
      {error && <p role="alert">{error}</p>}
      {!data && !error && <p>Loading item…</p>}
      {data && (
        <>
          <h4>Versions</h4>
          <ol className="dataset-versions">
            {data.versions.map((v, i) => (
              <li key={v.valid_from}>
                <div className="dataset-version-head">
                  <strong title={v.valid_from}>{time(v.valid_from)}</strong>
                  {!v.valid_to && (
                    <span className="evals-chip latest">current</span>
                  )}
                  {v.source && <small>{v.source}</small>}
                  {v.created_by && <small>by {v.created_by}</small>}
                </div>
                <p>
                  <b>Input</b> {show(v.input)}
                </p>
                <p>
                  <b>Expected</b> {show(v.expected_output)}
                </p>
                {v.metadata !== undefined && v.metadata !== null && (
                  <p>
                    <b>Metadata</b> {show(v.metadata)}
                  </p>
                )}
                {v.source_trace_id && (
                  <a
                    className="identity-link"
                    href={traceHref(v.source_trace_id, v.source_span_id)}
                  >
                    Source span
                  </a>
                )}
                {canManage && i > 0 && v.valid_to && (
                  <button
                    className="identity-link"
                    disabled={busy}
                    onClick={async () => {
                      const ok = await run(
                        () =>
                          send(
                            `/evals/datasets/${encodeURIComponent(datasetID)}/items/${encodeURIComponent(itemID)}/restore`,
                            "POST",
                            { valid_from: v.valid_from },
                          ),
                        () => `${itemID} restored as a new version`,
                      );
                      if (ok !== undefined) {
                        setReload((n) => n + 1);
                        onChanged();
                      }
                    }}
                  >
                    Restore this version
                  </button>
                )}
              </li>
            ))}
          </ol>
          <h4>Runs that used it</h4>
          {!data.runs.length && (
            <p className="list-empty">No experiment ran this item yet.</p>
          )}
          <ul className="settings-list">
            {data.runs.map((r) => (
              <li className="setting-row" key={r.run_id + r.created_at}>
                <div>
                  <strong>{r.run_name}</strong>
                  <small>
                    {" "}
                    {r.status} · item {r.item_status} · {time(r.created_at)}
                    {r.item_version ? ` · item of ${time(r.item_version)}` : ""}
                  </small>
                </div>
                {r.trace_id && (
                  <a className="identity-link" href={traceHref(r.trace_id)}>
                    Trace
                  </a>
                )}
              </li>
            ))}
          </ul>
        </>
      )}
    </section>
  );
}

type Estimate = {
  items: number;
  judge_calls: number;
  code_checks: number;
  estimated_usd?: string;
  state: "known" | "partial" | "unknown";
  evaluators: {
    id: string;
    name: string;
    version: number;
    type: string;
    average_usd?: string;
    history_requests: number;
  }[];
};

/** Judge one or more finished runs again with evaluators of their team:
 * the estimate first, then the evaluation. */
export function RunEvaluationDialog({
  runs,
  evaluators,
  costVisible,
  busy,
  run,
  send,
  onClose,
  itemIDs,
}: {
  // Only these items of the (single) run.
  itemIDs?: string[];
  runs: { id: string; name: string; team_id: string; status: string }[];
  evaluators: { id: string; name: string; team_id: string }[];
  costVisible: boolean;
  busy: boolean;
  run: Runner;
  send: Sender;
  onClose: () => void;
}) {
  const team = runs[0]?.team_id;
  const mixed = runs.some((r) => r.team_id !== team);
  const finished = runs.filter((r) =>
    ["completed", "failed", "canceled"].includes(r.status),
  );
  const own = evaluators.filter((e) => e.team_id === team);
  const [picked, setPicked] = useState<string[]>([]);
  const [estimates, setEstimates] = useState<Record<string, Estimate> | null>(
    null,
  );
  const [error, setError] = useState("");
  const estimate = async () => {
    setError("");
    try {
      const out: Record<string, Estimate> = {};
      for (const r of finished) {
        // A dry run writes nothing; it is sent as every write is, with
        // the session's CSRF token.
        const e = (await send(
          `/evals/runs/${encodeURIComponent(r.id)}/evaluations`,
          "POST",
          {
            evaluator_ids: picked,
            dry_run: true,
            ...(itemIDs?.length ? { item_ids: itemIDs } : {}),
          },
        )) as { estimate: Estimate };
        out[r.id] = e.estimate;
      }
      setEstimates(out);
    } catch (e) {
      setError((e as Error).message);
    }
  };
  const total = estimates
    ? Object.values(estimates).reduce(
        (acc, e) => ({
          items: acc.items + e.items,
          calls: acc.calls + e.judge_calls,
          usd: acc.usd + (e.estimated_usd ? Number(e.estimated_usd) || 0 : 0),
          unknown: acc.unknown || e.state !== "known",
        }),
        { items: 0, calls: 0, usd: 0, unknown: false },
      )
    : null;
  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div
        className="traces-dialog"
        role="dialog"
        aria-label="Run evaluator"
        onClick={(e) => e.stopPropagation()}
      >
        <h3>
          Evaluate items from {finished.length} experiment
          {finished.length === 1 ? "" : "s"}
        </h3>
        {mixed && (
          <p role="alert">
            Pick runs of one team: an evaluator judges only its own team's runs.
          </p>
        )}
        {finished.length < runs.length && (
          <p className="drawer-intro">
            {runs.length - finished.length} run(s) still running are left out.
          </p>
        )}
        <fieldset className="mcp-review-tool">
          <legend>Evaluators</legend>
          {!own.length && <p>The team has no evaluator.</p>}
          <div className="identity-checks">
            {own.map((ev) => (
              <label key={ev.id}>
                <input
                  type="checkbox"
                  aria-label={`Evaluate with ${ev.name}`}
                  checked={picked.includes(ev.id)}
                  onChange={(e) => {
                    setEstimates(null);
                    setPicked(
                      e.target.checked
                        ? [...picked, ev.id]
                        : picked.filter((x) => x !== ev.id),
                    );
                  }}
                />
                {ev.name}
              </label>
            ))}
          </div>
        </fieldset>
        {error && <p role="alert">{error}</p>}
        {total && (
          <p className="run-evaluation-estimate" aria-label="Cost estimate">
            {total.items} items, {total.calls} judge calls
            {costVisible
              ? total.unknown && total.usd === 0
                ? " · cost estimate unavailable (no priced judge history in 7 days)"
                : ` · about $${total.usd.toFixed(6)}${total.unknown ? " (partial: some evaluators have no priced history)" : ""}`
              : ""}
            . Each item keeps one result per evaluator: an earlier result of the
            same evaluator is replaced.
          </p>
        )}
        <div className="traces-dialog-foot">
          <button className="identity-button" onClick={onClose}>
            Cancel
          </button>
          <button
            className="identity-button"
            disabled={busy || mixed || !picked.length || !finished.length}
            onClick={() => void estimate()}
          >
            Estimate
          </button>
          <button
            className="identity-button primary"
            disabled={busy || mixed || !picked.length || !estimates}
            onClick={async () => {
              const ok = await run(
                async () => {
                  for (const r of finished)
                    await send(
                      `/evals/runs/${encodeURIComponent(r.id)}/evaluations`,
                      "POST",
                      {
                        evaluator_ids: picked,
                        ...(itemIDs?.length ? { item_ids: itemIDs } : {}),
                      },
                    );
                  return finished.length;
                },
                (n) =>
                  `Evaluation started on ${n} run${n === 1 ? "" : "s"} with ${picked.length} evaluator(s)`,
              );
              if (ok !== undefined) onClose();
            }}
          >
            Run evaluation with {picked.length} evaluator
            {picked.length === 1 ? "" : "s"}
          </button>
        </div>
      </div>
    </div>
  );
}

export type Suite = {
  id: string;
  team_id: string;
  name: string;
  description?: string;
  dataset_id: string;
  model: string;
  prompt_id?: string;
  prompt_revision?: number;
  judge_model?: string;
  assertions: { name: string; evaluator_id?: string; text?: string }[];
  runs_per_item: number;
  pass_threshold: number;
  min_pass_rate: number;
  version: number;
  updated_at: string;
};

type Verdict = {
  run_id: string;
  verdict: "running" | "passed" | "failed" | "error";
  exit_code?: number;
  items: number;
  passed_items: number;
  pass_rate?: number;
  min_pass_rate: number;
  assertions: {
    name: string;
    passed: number;
    judged: number;
    pass_rate?: number;
  }[];
  failed_items: {
    item_id: string;
    trials: number;
    passed_trials: number;
    pass_threshold: number;
    failing: string[];
  }[];
};

type SuiteDraft = {
  id?: string;
  team_id: string;
  name: string;
  dataset_id: string;
  model: string;
  judge_model: string;
  runs_per_item: number;
  pass_threshold: number;
  min_pass_rate: number;
  assertions: { name: string; evaluator_id?: string; text?: string }[];
};

// Floored to a tenth of a percent: 999 of 1,000 items is 99.9%, never a
// rounded 100% beside a failed verdict.
const pct = (v?: number) =>
  v === undefined ? "—" : `${Math.floor(v * 1000) / 10}%`;

/** Regression suites: assertions over a dataset with trials, a pass
 * threshold and a minimum pass rate; each run's verdict and its CI exit. */
export function SuitesPanel({
  datasets,
  evaluators,
  chatModels,
  canManage,
  busy,
  run,
  send,
}: {
  datasets: { id: string; name: string; team_id: string; item_count: number }[];
  evaluators: { id: string; name: string; team_id: string }[];
  chatModels: { id: string }[];
  canManage: boolean;
  busy: boolean;
  run: Runner;
  send: Sender;
}) {
  const [suites, setSuites] = useState<Suite[] | null>(null);
  const [error, setError] = useState("");
  const [draft, setDraft] = useState<SuiteDraft | null>(null);
  const [open, setOpen] = useState<{
    suite: Suite;
    runs: {
      id: string;
      name: string;
      status: string;
      created_at: string;
      verdict?: Verdict;
    }[];
  } | null>(null);
  const [reload, setReload] = useState(0);
  useEffect(() => {
    api<{ data: Suite[] }>("/evals/suites")
      .then((r) => setSuites(r.data || []))
      .catch((e) => setError((e as Error).message));
  }, [reload]);
  const openSuite = async (s: Suite) =>
    setOpen(
      await api<{ suite: Suite; runs: NonNullable<typeof open>["runs"] }>(
        `/evals/suites/${encodeURIComponent(s.id)}`,
      ),
    );
  useEffect(() => {
    if (!open?.runs.some((r) => r.verdict?.verdict === "running")) return;
    const timer = window.setTimeout(() => void openSuite(open.suite), 2000);
    return () => window.clearTimeout(timer);
  }, [open]);
  const datasetName = (id: string) =>
    datasets.find((d) => d.id === id)?.name || id;
  const team = datasets.find((d) => d.id === draft?.dataset_id)?.team_id;
  return (
    <>
      <Help label="Suites API">
        A suite fails a CI job below its pass rate:{" "}
        <code>{"POST /v1/eval-suites/{id}/runs"}</code> with a key holding{" "}
        <code>evals:write</code>, then poll{" "}
        <code>{"GET /v1/eval-suites/runs/{run}"}</code> until{" "}
        <code>exit_code</code> is set: 0 passed, 1 failed, 2 error.
      </Help>
      {canManage && (
        <div className="identity-actions">
          <EvalsAction>
            <button
              className="identity-button primary"
              disabled={!datasets.length || !chatModels.length}
              onClick={() =>
                setDraft({
                  team_id: datasets[0]?.team_id || "",
                  name: "",
                  dataset_id: datasets[0]?.id || "",
                  model: chatModels[0]?.id || "",
                  judge_model: chatModels[0]?.id || "",
                  runs_per_item: 1,
                  pass_threshold: 1,
                  min_pass_rate: 1,
                  assertions: [],
                })
              }
            >
              New suite
            </button>
          </EvalsAction>
        </div>
      )}
      {error && <p role="alert">{error}</p>}
      {draft && (
        <Modal
          title={draft.id ? "Edit suite" : "New suite"}
          onClose={() => setDraft(null)}
          busy={busy}
        >
          {error && (
            <p role="alert" className="identity-message">
              {error}
            </p>
          )}
          <div className="identity-form">
            <div className="identity-grid">
              <label>
                Name
                <input
                  value={draft.name}
                  maxLength={120}
                  onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                />
              </label>
              <label>
                Dataset
                <select
                  value={draft.dataset_id}
                  disabled={!!draft.id}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      dataset_id: e.target.value,
                      team_id:
                        datasets.find((d) => d.id === e.target.value)
                          ?.team_id || "",
                      assertions: [],
                    })
                  }
                >
                  {datasets.map((d) => (
                    <option key={d.id} value={d.id}>
                      {d.name} ({d.item_count} items)
                    </option>
                  ))}
                </select>
              </label>
              <label>
                Model
                <select
                  value={draft.model}
                  onChange={(e) =>
                    setDraft({ ...draft, model: e.target.value })
                  }
                >
                  {chatModels.map((m) => (
                    <option key={m.id}>{m.id}</option>
                  ))}
                </select>
              </label>
              <label>
                Judge for sentences
                <select
                  value={draft.judge_model}
                  onChange={(e) =>
                    setDraft({ ...draft, judge_model: e.target.value })
                  }
                >
                  {chatModels.map((m) => (
                    <option key={m.id}>{m.id}</option>
                  ))}
                </select>
              </label>
              <label>
                Trials per item
                <input
                  type="number"
                  min={1}
                  max={5}
                  value={draft.runs_per_item}
                  onChange={(e) => {
                    const n = Math.max(
                      1,
                      Math.min(5, Number(e.target.value) || 1),
                    );
                    setDraft({
                      ...draft,
                      runs_per_item: n,
                      pass_threshold: Math.min(draft.pass_threshold, n),
                    });
                  }}
                />
              </label>
              <label>
                Passing trials needed
                <input
                  type="number"
                  min={1}
                  max={draft.runs_per_item}
                  value={draft.pass_threshold}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      pass_threshold: Math.max(
                        1,
                        Math.min(
                          draft.runs_per_item,
                          Number(e.target.value) || 1,
                        ),
                      ),
                    })
                  }
                />
              </label>
              <label>
                Minimum pass rate (%)
                <input
                  type="number"
                  min={0}
                  max={100}
                  value={Math.round(draft.min_pass_rate * 100)}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      min_pass_rate:
                        Math.max(
                          0,
                          Math.min(100, Number(e.target.value) || 0),
                        ) / 100,
                    })
                  }
                />
              </label>
            </div>
            <fieldset className="mcp-review-tool">
              <legend>Assertions</legend>
              {draft.assertions.map((a, i) => (
                <div className="suite-assertion" key={i}>
                  <input
                    aria-label={`Assertion ${i + 1} name`}
                    placeholder="name"
                    maxLength={80}
                    value={a.name}
                    onChange={(e) => {
                      const next = [...draft.assertions];
                      next[i] = { ...a, name: e.target.value };
                      setDraft({ ...draft, assertions: next });
                    }}
                  />
                  {a.evaluator_id !== undefined ? (
                    <select
                      aria-label={`Assertion ${i + 1} evaluator`}
                      value={a.evaluator_id}
                      onChange={(e) => {
                        const next = [...draft.assertions];
                        next[i] = { ...a, evaluator_id: e.target.value };
                        setDraft({ ...draft, assertions: next });
                      }}
                    >
                      {evaluators
                        .filter((ev) => ev.team_id === team)
                        .map((ev) => (
                          <option key={ev.id} value={ev.id}>
                            {ev.name}
                          </option>
                        ))}
                    </select>
                  ) : (
                    <input
                      aria-label={`Assertion ${i + 1} sentence`}
                      placeholder="The answer names the refund window"
                      maxLength={1000}
                      value={a.text || ""}
                      onChange={(e) => {
                        const next = [...draft.assertions];
                        next[i] = { ...a, text: e.target.value };
                        setDraft({ ...draft, assertions: next });
                      }}
                    />
                  )}
                  <button
                    className="icon-button"
                    aria-label={`Remove assertion ${i + 1}`}
                    onClick={() =>
                      setDraft({
                        ...draft,
                        assertions: draft.assertions.filter((_, j) => j !== i),
                      })
                    }
                  >
                    <X size={14} />
                  </button>
                </div>
              ))}
              <div className="identity-actions">
                <button
                  className="identity-button"
                  disabled={!evaluators.some((ev) => ev.team_id === team)}
                  onClick={() =>
                    setDraft({
                      ...draft,
                      assertions: [
                        ...draft.assertions,
                        {
                          name: "",
                          evaluator_id:
                            evaluators.find((ev) => ev.team_id === team)?.id ||
                            "",
                        },
                      ],
                    })
                  }
                >
                  Add evaluator assertion
                </button>
                <button
                  className="identity-button"
                  onClick={() =>
                    setDraft({
                      ...draft,
                      assertions: [...draft.assertions, { name: "", text: "" }],
                    })
                  }
                >
                  Add sentence assertion
                </button>
              </div>
            </fieldset>
            <div className="identity-form-foot">
              <span>
                An item passes with {draft.pass_threshold} of{" "}
                {draft.runs_per_item} trials passing every assertion; the suite
                passes at {Math.round(draft.min_pass_rate * 100)}% of items.
                Items add their own assertions in their metadata.
              </span>
              <button
                className="identity-button primary"
                disabled={
                  busy || !draft.name.trim() || !draft.assertions.length
                }
                onClick={async () => {
                  const body = { ...draft, name: draft.name.trim() };
                  const ok = await run(
                    () =>
                      (draft.id
                        ? send(
                            `/evals/suites/${encodeURIComponent(draft.id)}`,
                            "PUT",
                            body,
                          )
                        : send(
                            "/evals/suites",
                            "POST",
                            body,
                          )) as Promise<Suite>,
                    (s) => `${s.name} saved (version ${s.version})`,
                  );
                  if (ok) {
                    setDraft(null);
                    setReload((n) => n + 1);
                  }
                }}
              >
                Save suite
              </button>
            </div>
          </div>
        </Modal>
      )}
      {open && (
        <div className="panel identity-form" aria-label="Suite runs">
          <div className="panel-head">
            <h3>
              {open.suite.name} · v{open.suite.version}
            </h3>
            <button
              className="icon-button"
              aria-label="Close suite"
              onClick={() => setOpen(null)}
            >
              <X size={16} />
            </button>
          </div>
          <p className="drawer-intro">
            {datasetName(open.suite.dataset_id)} on {open.suite.model} ·{" "}
            {open.suite.assertions.length} assertions ·{" "}
            {open.suite.pass_threshold}/{open.suite.runs_per_item} trials · pass
            at {pct(open.suite.min_pass_rate)} · ID{" "}
            <Identifier value={open.suite.id} max={28} />
          </p>
          {canManage && (
            <div className="identity-actions">
              <button
                className="identity-button primary"
                disabled={busy}
                onClick={async () => {
                  await run(
                    () =>
                      send(
                        `/evals/suites/${encodeURIComponent(open.suite.id)}/runs`,
                        "POST",
                      ) as Promise<{ name: string }>,
                    (r) => `${r.name} started`,
                  );
                  await openSuite(open.suite);
                }}
              >
                Run suite
              </button>
              <button
                className="identity-button"
                onClick={() =>
                  setDraft({
                    id: open.suite.id,
                    team_id: open.suite.team_id,
                    name: open.suite.name,
                    dataset_id: open.suite.dataset_id,
                    model: open.suite.model,
                    judge_model: open.suite.judge_model || "",
                    runs_per_item: open.suite.runs_per_item,
                    pass_threshold: open.suite.pass_threshold,
                    min_pass_rate: open.suite.min_pass_rate,
                    assertions: open.suite.assertions,
                  })
                }
              >
                Edit
              </button>
            </div>
          )}
          {!open.runs.length && <p className="list-empty">No run yet.</p>}
          {open.runs.map((r) => (
            <div
              key={r.id}
              className={`suite-run ${r.verdict?.verdict || ""}`}
              aria-label={`Suite run ${r.name}`}
            >
              <div className="dataset-version-head">
                <strong>{r.name}</strong>
                <span
                  className={
                    r.verdict?.verdict === "passed"
                      ? "status-on"
                      : r.verdict?.verdict === "running"
                        ? ""
                        : "status-off"
                  }
                >
                  {r.verdict?.verdict ?? r.status}
                  {r.verdict?.exit_code !== undefined
                    ? ` · exit ${r.verdict.exit_code}`
                    : ""}
                </span>
                <small>{time(r.created_at)}</small>
              </div>
              {r.verdict && (
                <>
                  <small>
                    {r.verdict.passed_items}/{r.verdict.items} items passed (
                    {pct(r.verdict.pass_rate)}, needs{" "}
                    {pct(r.verdict.min_pass_rate)}) ·{" "}
                    {r.verdict.assertions
                      .map((a) => `${a.name} ${a.passed}/${a.judged}`)
                      .join(" · ")}
                  </small>
                  {r.verdict.failed_items.length > 0 && (
                    <ul className="suite-failed">
                      {r.verdict.failed_items.slice(0, 20).map((f) => (
                        <li key={f.item_id}>
                          {f.item_id}: {f.passed_trials}/{f.trials} trials
                          (needs {f.pass_threshold}) · failing{" "}
                          {f.failing.join(", ")}
                        </li>
                      ))}
                    </ul>
                  )}
                </>
              )}
            </div>
          ))}
        </div>
      )}
      <div className="settings-list suites-list" aria-label="Suites">
        {suites && !suites.length && (
          <p className="list-empty">
            No suite yet. A suite asserts what a dataset must keep passing, with
            a threshold a CI job can fail on.
          </p>
        )}
        {(suites || []).map((s) => (
          <div className="setting-row" key={s.id}>
            <div>
              <strong>{s.name}</strong>
              <small>
                {" "}
                {datasetName(s.dataset_id)} · {s.model} · {s.assertions.length}{" "}
                assertions · {s.pass_threshold}/{s.runs_per_item} trials · pass
                at {pct(s.min_pass_rate)}
              </small>
            </div>
            <RowMenu label={`Manage ${s.name}`}>
              <button
                className="identity-link"
                aria-label={`Open suite ${s.name}`}
                onClick={() => void openSuite(s)}
              >
                Open
              </button>
            </RowMenu>
          </div>
        ))}
      </div>
    </>
  );
}

type AliasExperiment = {
  id: string;
  name: string;
  team_id: string;
  dataset_id: string;
  status: string;
  uses: string[];
  created_at: string;
};

/** The experiments whose target or judge is this alias (the
 * rest of the alias page's Used by). */
export function AliasExperimentsPanel({ modelID }: { modelID: string }) {
  const [answer, setAnswer] = useState<{
    experiments: AliasExperiment[];
    truncated: boolean;
  } | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    const abort = new AbortController();
    api<{ experiments: AliasExperiment[]; truncated: boolean }>(
      "/models/" + encodeURIComponent(modelID) + "/experiments",
      { signal: abort.signal },
    )
      .then((a) =>
        setAnswer({
          experiments: a.experiments || [],
          truncated: !!a.truncated,
        }),
      )
      .catch((e) => {
        if (!abort.signal.aborted)
          setError((e as Error).message || "Experiments unavailable");
      });
    return () => abort.abort();
  }, [modelID]);
  return (
    <section
      className="routing-versions"
      aria-label="Experiments using this alias"
    >
      <h3 aria-label="Used by experiments">
        Used by experiments
        <Help>
          Experiment runs whose target or one of whose judges is this alias, in
          the teams you read evaluations of.
        </Help>
      </h3>

      {error && <p role="alert">{error}</p>}
      {!error && answer === null && <p>Loading experiments…</p>}
      {answer && !answer.experiments.length && (
        <p className="list-empty">No experiment uses this alias.</p>
      )}
      {answer && answer.experiments.length > 0 && (
        <ul className="settings-list">
          {answer.experiments.map((e) => (
            <li className="setting-row" key={e.id}>
              <div>
                <strong>
                  <a
                    href={`#/evals?tab=experiments&run=${encodeURIComponent(e.id)}`}
                  >
                    {e.name}
                  </a>
                </strong>
                <small>
                  {" "}
                  team {e.team_id} · {e.uses.join(" and ")} · {e.status} ·{" "}
                  {time(e.created_at)}
                </small>
              </div>
            </li>
          ))}
          {answer.truncated && (
            <li className="setting-row">
              <small>
                More experiments use this alias than the list shows.
              </small>
            </li>
          )}
        </ul>
      )}
    </section>
  );
}

type TrendRun = {
  id: string;
  name: string;
  created_at: string;
  average_latency_ms?: number;
  cost?: { known_usd?: string; state?: string };
  score_aggregates?: Record<
    string,
    {
      avg: number | null;
      count: number;
      labels?: Record<string, number>;
      passed?: number;
      assessed?: number;
    }
  >;
};

const TREND_COLORS = [
  "var(--color-chart-eval-runs-1)",
  "var(--color-chart-eval-runs-2)",
  "var(--color-chart-eval-runs-3)",
  "var(--color-chart-eval-runs-4)",
  "var(--color-chart-eval-runs-5)",
];

/** A chart across runs: an evaluator's pass rate or
 * mean, the cost or the latency of each run, oldest first, as a line or
 * bars; a categorical evaluator as stacked bars with a legend. */
export function ExperimentsTrend({
  runs,
  costVisible,
}: {
  runs: TrendRun[];
  costVisible: boolean;
}) {
  const names = [
    ...new Set(runs.flatMap((r) => Object.keys(r.score_aggregates || {}))),
  ].sort();
  const metrics = [...names, "latency", ...(costVisible ? ["cost"] : [])];
  const [metric, setMetric] = useState(metrics[0] || "latency");
  const [kind, setKind] = useState<"line" | "bar">("line");
  const shown = [...runs]
    .sort((a, b) => a.created_at.localeCompare(b.created_at))
    .slice(-20);
  if (!shown.length) return null;
  const categorical = shown.some(
    (r) =>
      r.score_aggregates?.[metric]?.labels &&
      !r.score_aggregates?.[metric]?.assessed,
  );
  const labels = categorical
    ? [
        ...new Set(
          shown.flatMap((r) =>
            Object.keys(r.score_aggregates?.[metric]?.labels || {}),
          ),
        ),
      ].sort()
    : [];
  const value = (r: TrendRun): number | undefined => {
    if (metric === "latency") return r.average_latency_ms;
    if (metric === "cost")
      return r.cost?.known_usd ? Number(r.cost.known_usd) : undefined;
    const a = r.score_aggregates?.[metric];
    if (!a) return undefined;
    if (a.assessed) return (a.passed ?? 0) / a.assessed;
    return a.avg ?? undefined;
  };
  const values = shown.map(value);
  const top = Math.max(
    ...(categorical
      ? shown.map((r) =>
          Object.values(r.score_aggregates?.[metric]?.labels || {}).reduce(
            (n, c) => n + c,
            0,
          ),
        )
      : values.map((v) => v ?? 0)),
    1e-9,
  );
  const W = 600,
    H = 160,
    pad = 24;
  const step = (W - 2 * pad) / shown.length;
  const y = (v: number) => H - pad - (v / top) * (H - 2 * pad);
  const unit =
    metric === "latency"
      ? " ms"
      : metric === "cost"
        ? " USD"
        : shown.some((r) => r.score_aggregates?.[metric]?.assessed)
          ? " pass rate"
          : "";
  return (
    <section
      className="experiments-trend"
      aria-label="Chart across experiments"
    >
      <div className="experiments-trend-head">
        <label>
          Metric
          <select
            aria-label="Chart metric"
            value={metric}
            onChange={(e) => setMetric(e.target.value)}
          >
            {metrics.map((m) => (
              <option key={m} value={m}>
                {m === "latency" ? "Latency" : m === "cost" ? "Cost" : m}
              </option>
            ))}
          </select>
        </label>
        {!categorical && (
          <label>
            Chart
            <select
              aria-label="Chart type"
              value={kind}
              onChange={(e) => setKind(e.target.value as "line" | "bar")}
            >
              <option value="line">Line</option>
              <option value="bar">Bars</option>
            </select>
          </label>
        )}
        <small>
          {shown.length} most recent runs, oldest first{unit ? ` ·${unit}` : ""}
        </small>
      </div>
      <svg
        viewBox={`0 0 ${W} ${H}`}
        role="img"
        aria-label={`${metric} across ${shown.length} runs`}
        preserveAspectRatio="none"
      >
        <line
          x1={pad}
          x2={W - pad}
          y1={H - pad}
          y2={H - pad}
          stroke="var(--color-line-strong)"
        />
        {categorical &&
          shown.map((r, i) => {
            let acc = 0;
            const dist = r.score_aggregates?.[metric]?.labels || {};
            return labels.map((l, j) => {
              const c = dist[l] || 0;
              const y0 = y(acc);
              acc += c;
              return (
                <rect
                  key={r.id + l}
                  x={pad + i * step + step * 0.15}
                  width={step * 0.7}
                  y={y(acc)}
                  height={Math.max(0, y0 - y(acc))}
                  fill={TREND_COLORS[j % TREND_COLORS.length]}
                >
                  <title>{`${r.name}: ${l} ${c}`}</title>
                </rect>
              );
            });
          })}
        {!categorical &&
          kind === "bar" &&
          shown.map((r, i) =>
            values[i] === undefined ? null : (
              <rect
                key={r.id}
                x={pad + i * step + step * 0.15}
                width={step * 0.7}
                y={y(values[i]!)}
                height={H - pad - y(values[i]!)}
                fill={TREND_COLORS[0]}
              >
                <title>{`${r.name}: ${values[i]}`}</title>
              </rect>
            ),
          )}
        {!categorical && kind === "line" && (
          <polyline
            fill="none"
            stroke={TREND_COLORS[0]}
            strokeWidth={2}
            vectorEffect="non-scaling-stroke"
            points={shown
              .map((_, i) =>
                values[i] === undefined
                  ? ""
                  : `${pad + i * step + step / 2},${y(values[i]!)}`,
              )
              .filter(Boolean)
              .join(" ")}
          />
        )}
      </svg>
      {categorical && (
        <ul className="experiments-trend-legend" aria-label="Legend">
          {labels.map((l, j) => (
            <li key={l}>
              <span
                className="experiments-trend-swatch"
                style={{ background: TREND_COLORS[j % TREND_COLORS.length] }}
              />
              {l}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

// ---------------------------------------------------------------------
// Remote endpoints, trials, sessions, two traces side by side
// and comparison summaries.

export type RemoteEndpoint = {
  id: string;
  team_id: string;
  name: string;
  url: string;
  mode: "sync" | "callback";
  batch_size: number;
  timeout_ms: number;
  max_retries: number;
  concurrency: number;
  version: number;
};

/** A team's remote endpoints (remote_experiments): create one (its signing
 * secret is shown once), rotate its secret, remove it. */
export function RemoteEndpointsPanel({
  teams,
  canManage,
  busy,
  run,
  send,
  onClose,
  onChanged,
  formError,
}: {
  teams: { id: string; name: string }[];
  canManage: boolean;
  busy: boolean;
  run: Runner;
  send: Sender;
  onClose: () => void;
  onChanged?: (list: RemoteEndpoint[]) => void;
  formError: string;
}) {
  const [creating, setCreating] = useState(false);
  const [list, setList] = useState<RemoteEndpoint[] | null>(null);
  const [bounds, setBounds] = useState<Record<string, unknown>>({});
  const [error, setError] = useState("");
  const [secret, setSecret] = useState("");
  const [draft, setDraft] = useState({
    team_id: teams[0]?.id || "",
    name: "",
    url: "",
    mode: "sync",
    batch_size: 1,
    timeout_ms: 30000,
    concurrency: 4,
  });
  const [reload, setReload] = useState(0);
  useEffect(() => {
    api<{ data: RemoteEndpoint[]; bounds: Record<string, unknown> }>(
      "/evals/remote-endpoints",
    )
      .then((r) => {
        setList(r.data || []);
        setBounds(r.bounds || {});
        onChanged?.(r.data || []);
      })
      .catch((e) => setError((e as Error).message));
  }, [reload]);
  return (
    <section className="panel identity-form" aria-label="Remote endpoints">
      <div className="panel-head">
        <h3 aria-label="Remote endpoints">
          Remote endpoints
          <Help>
            A remote experiment sends each item (or a batch) to your own
            service, signed with X-Gateway-Signature
            (t=&lt;unix&gt;,v1=&lt;HMAC-SHA256 of "t.body"&gt;). A sync endpoint
            answers <code>{'{"outputs":[{"item_id","output"}]}'}</code>; a
            callback endpoint answers 202 and posts the outputs to the callback
            path with the run's token. Limits: up to{" "}
            {String(bounds.max_batch_items ?? "")} items per call,{" "}
            {String(bounds.max_concurrency ?? "")} calls at a time,{" "}
            {String(bounds.max_retries ?? "")} retries,{" "}
            {String(bounds.max_timeout_ms ?? "")} ms.
          </Help>
        </h3>
        <button
          className="icon-button"
          aria-label="Close remote endpoints"
          onClick={onClose}
        >
          <X size={16} />
        </button>
      </div>

      <EvaluationSettings part="remote" />
      {error && <p role="alert">{error}</p>}
      {secret && (
        <p className="success-banner" role="status" aria-label="Signing secret">
          Signing secret, shown once:{" "}
          <code className="secret-once">{secret}</code>
        </p>
      )}
      <ul className="settings-list">
        {(list || []).map((e) => (
          <li className="setting-row" key={e.id}>
            <div>
              <strong>{e.name}</strong>
              <small>
                {" "}
                {e.mode} · {e.url} · batch {e.batch_size} · {e.timeout_ms} ms ·{" "}
                {e.concurrency} at a time
              </small>
            </div>
            {canManage && (
              <span>
                <button
                  className="identity-link"
                  disabled={busy}
                  onClick={async () => {
                    const r = (await run(
                      () =>
                        send(
                          `/evals/remote-endpoints/${encodeURIComponent(e.id)}/rotate-secret`,
                          "POST",
                        ) as Promise<{ signing_secret: string }>,
                      () => `${e.name}: new signing secret`,
                    )) as { signing_secret: string } | undefined;
                    if (r) setSecret(r.signing_secret);
                  }}
                >
                  Rotate secret
                </button>
                <button
                  className="identity-link"
                  disabled={busy}
                  onClick={async () => {
                    await run(
                      () =>
                        send(
                          `/evals/remote-endpoints/${encodeURIComponent(e.id)}`,
                          "DELETE",
                        ),
                      () => `${e.name} removed`,
                    );
                    setReload((n) => n + 1);
                  }}
                >
                  Remove
                </button>
              </span>
            )}
          </li>
        ))}
        {list && !list.length && (
          <li className="list-empty">No remote endpoint yet.</li>
        )}
      </ul>
      {canManage && (
        <button className="identity-button" onClick={() => setCreating(true)}>
          New endpoint
        </button>
      )}
      {canManage && creating && (
        <Modal
          title="New remote endpoint"
          onClose={() => setCreating(false)}
          busy={busy}
        >
          {formError && <p role="alert">{formError}</p>}
          <div className="identity-grid">
            <label>
              Team
              <select
                value={draft.team_id}
                onChange={(e) =>
                  setDraft({ ...draft, team_id: e.target.value })
                }
              >
                {teams.map((t) => (
                  <option key={t.id} value={t.id}>
                    {t.name}
                  </option>
                ))}
              </select>
            </label>
            <label>
              Name
              <input
                value={draft.name}
                maxLength={80}
                onChange={(e) => setDraft({ ...draft, name: e.target.value })}
              />
            </label>
            <label className="identity-wide">
              URL (https)
              <input
                value={draft.url}
                placeholder="https://app.example.com/eval"
                onChange={(e) => setDraft({ ...draft, url: e.target.value })}
              />
            </label>
            <label>
              Mode
              <select
                value={draft.mode}
                onChange={(e) => setDraft({ ...draft, mode: e.target.value })}
              >
                <option value="sync">Sync (answers the outputs)</option>
                <option value="callback">Callback (posts them back)</option>
              </select>
            </label>
            <label>
              Items per call
              <input
                type="number"
                min={1}
                value={draft.batch_size}
                onChange={(e) =>
                  setDraft({
                    ...draft,
                    batch_size: Number(e.target.value) || 1,
                  })
                }
              />
            </label>
            <label>
              Timeout (ms)
              <input
                type="number"
                min={1000}
                value={draft.timeout_ms}
                onChange={(e) =>
                  setDraft({
                    ...draft,
                    timeout_ms: Number(e.target.value) || 30000,
                  })
                }
              />
            </label>
            <label>
              Calls at a time
              <input
                type="number"
                min={1}
                value={draft.concurrency}
                onChange={(e) =>
                  setDraft({
                    ...draft,
                    concurrency: Number(e.target.value) || 1,
                  })
                }
              />
            </label>
            <button
              className="identity-button primary evals-grid-button"
              disabled={busy || !draft.name.trim() || !draft.url.trim()}
              onClick={async () => {
                const r = (await run(
                  () =>
                    send("/evals/remote-endpoints", "POST", draft) as Promise<{
                      signing_secret: string;
                    }>,
                  () => `${draft.name} created`,
                )) as { signing_secret: string } | undefined;
                if (r) {
                  setSecret(r.signing_secret);
                  setCreating(false);
                  setReload((n) => n + 1);
                }
              }}
            >
              Create endpoint
            </button>
          </div>
        </Modal>
      )}
    </section>
  );
}

type TrialStat = {
  mean?: number;
  stddev?: number;
  passed: number;
  assessed: number;
  pass_at_k?: boolean;
  pass_all_k?: boolean;
};

/** Per item, its trials' mean and spread per evaluator and pass@k /
 * pass^k; per evaluator, the share of items passing at least once and
 * every time. */
export function RunTrialsPanel({ runID }: { runID: string }) {
  const [data, setData] = useState<{
    trials: number;
    items: {
      item_id: string;
      trials: number;
      evaluators: Record<string, TrialStat>;
    }[];
    evaluators: Record<
      string,
      { items: number; pass_at_k?: number; pass_all_k?: number }
    >;
  } | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    api<NonNullable<typeof data>>(
      `/evals/runs/${encodeURIComponent(runID)}/trials`,
    )
      .then(setData)
      .catch((e) => setError((e as Error).message));
  }, [runID]);
  if (error) return <p role="alert">{error}</p>;
  if (!data) return <p>Loading trials…</p>;
  const names = Object.keys(data.evaluators).sort();
  const fmt = (v?: number) => (v === undefined ? "—" : v.toFixed(2));
  return (
    <section className="run-trials" aria-label="Trials">
      <h4>{data.trials} trials per item</h4>
      <p>
        {names.map((n) => (
          <span key={n} className="run-trials-total">
            <b>{n}</b> pass@{data.trials} {pct(data.evaluators[n].pass_at_k)} ·
            pass^{data.trials} {pct(data.evaluators[n].pass_all_k)}
          </span>
        ))}
      </p>
      <ul className="settings-list">
        {data.items.map((it) => (
          <li className="setting-row" key={it.item_id}>
            <div>
              <strong>{it.item_id}</strong>
              <small>
                {" "}
                {Object.entries(it.evaluators)
                  .map(
                    ([n, s]) =>
                      `${n} mean ${fmt(s.mean)} ± ${fmt(s.stddev)}` +
                      (s.assessed
                        ? ` · ${s.passed}/${s.assessed} pass${s.pass_at_k ? " · pass@k" : ""}${s.pass_all_k ? " · pass^k" : ""}`
                        : ""),
                  )
                  .join(" · ") || "no results"}
              </small>
            </div>
          </li>
        ))}
      </ul>
    </section>
  );
}

/** The run's sessions: their items in order and their session results. */
export function RunSessionsPanel({ runID }: { runID: string }) {
  const [data, setData] = useState<{
    sessions: {
      session_id: string;
      items: string[];
      completed: number;
      results: {
        id: string;
        name: string;
        value?: number;
        string_value?: string;
        assessment?: string;
        status?: string;
      }[];
    }[];
  } | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    api<NonNullable<typeof data>>(
      `/evals/runs/${encodeURIComponent(runID)}/sessions`,
    )
      .then(setData)
      .catch((e) => setError((e as Error).message));
  }, [runID]);
  if (error) return <p role="alert">{error}</p>;
  if (!data) return <p>Loading sessions…</p>;
  return (
    <section className="run-sessions" aria-label="Sessions">
      <h4>{data.sessions.length} sessions</h4>
      <ul className="settings-list">
        {data.sessions.map((s) => (
          <li className="setting-row" key={s.session_id}>
            <div>
              <strong>{s.session_id}</strong>
              <small>
                {" "}
                {s.items.join(" → ")} · {s.completed}/{s.items.length} completed
                {s.results.length
                  ? " · " +
                    s.results
                      .map(
                        (r) =>
                          `${r.name}: ${r.string_value ?? r.value ?? r.status}${r.assessment && r.assessment !== "none" ? ` (${r.assessment})` : ""}`,
                      )
                      .join(" · ")
                  : ""}
              </small>
            </div>
          </li>
        ))}
      </ul>
    </section>
  );
}

type SideSpan = {
  span_id: string;
  parent_span_id?: string;
  kind: string;
  name: string;
  status: string;
  duration_us: number;
  model?: string;
  input_tokens?: number;
  output_tokens?: number;
  cost_usd?: string;
};
type SideTrace = {
  trace_id: string;
  spans: SideSpan[];
  evaluations?: {
    id: string;
    name: string;
    value?: number;
    string_value?: string;
    assessment?: string;
    span_id?: string;
  }[];
};

/** Aligns two traces span by span: the same kind and name in the order
 * they appear; a span only one trace has stays on its side. */
export function alignSpans(a: SideSpan[], b: SideSpan[]) {
  // Longest common subsequence of kind+name, so spans pair in order and an
  // extra span on one side leaves the rest aligned.
  const key = (s: SideSpan) => s.kind + "\u0000" + s.name;
  const n = a.length;
  const m = b.length;
  const len: number[][] = Array.from({ length: n + 1 }, () =>
    new Array<number>(m + 1).fill(0),
  );
  for (let i = n - 1; i >= 0; i--)
    for (let j = m - 1; j >= 0; j--)
      len[i][j] =
        key(a[i]) === key(b[j])
          ? len[i + 1][j + 1] + 1
          : Math.max(len[i + 1][j], len[i][j + 1]);
  const rows: { left?: SideSpan; right?: SideSpan }[] = [];
  let i = 0;
  let j = 0;
  while (i < n && j < m) {
    if (key(a[i]) === key(b[j])) rows.push({ left: a[i++], right: b[j++] });
    else if (len[i + 1][j] >= len[i][j + 1]) rows.push({ left: a[i++] });
    else rows.push({ right: b[j++] });
  }
  while (i < n) rows.push({ left: a[i++] });
  while (j < m) rows.push({ right: b[j++] });
  return rows;
}

/** Two item traces side by side: spans aligned, durations and
 * tokens, and each side's results. */
export function TraceSideBySide({
  left,
  right,
  leftLabel,
  rightLabel,
  onClose,
}: {
  left: string;
  right: string;
  leftLabel: string;
  rightLabel: string;
  onClose: () => void;
}) {
  const [traces, setTraces] = useState<[SideTrace, SideTrace] | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    Promise.all([
      api<SideTrace>(`/traces/${encodeURIComponent(left)}`),
      api<SideTrace>(`/traces/${encodeURIComponent(right)}`),
    ])
      .then(([a, b]) => setTraces([a, b]))
      .catch((e) => setError((e as Error).message));
  }, [left, right]);
  const cell = (s?: SideSpan) =>
    s ? (
      <span className={s.status === "error" ? "status-off" : ""}>
        {(s.duration_us / 1000).toFixed(0)} ms
        {s.input_tokens || s.output_tokens
          ? ` · ${s.input_tokens ?? 0}/${s.output_tokens ?? 0} tok`
          : ""}
        {s.status === "error" ? " · error" : ""}
      </span>
    ) : (
      "—"
    );
  const results = (t: SideTrace) =>
    (t.evaluations || [])
      .map(
        (e) =>
          `${e.name}: ${e.string_value ?? e.value ?? "—"}${e.assessment && e.assessment !== "none" ? ` (${e.assessment})` : ""}`,
      )
      .join(" · ") || "no results";
  return (
    <section
      className="panel identity-form trace-side-by-side"
      aria-label="Traces side by side"
    >
      <div className="panel-head">
        <h3>Traces side by side</h3>
        <button
          className="icon-button"
          aria-label="Close traces side by side"
          onClick={onClose}
        >
          <X size={16} />
        </button>
      </div>
      {error && <p role="alert">{error}</p>}
      {!traces && !error && <p>Loading traces…</p>}
      {traces && (
        <div className="trace-side-scroll">
          <table className="evals-cmp-table" aria-label="Aligned spans">
            <thead>
              <tr>
                <th>Span</th>
                <th>
                  <a href={traceHref(left)}>{leftLabel}</a>
                </th>
                <th>
                  <a href={traceHref(right)}>{rightLabel}</a>
                </th>
              </tr>
            </thead>
            <tbody>
              {alignSpans(traces[0].spans, traces[1].spans).map((row, i) => (
                <tr key={i}>
                  <td data-label="Span">
                    <strong>{(row.left ?? row.right)!.name}</strong>
                    <small> {(row.left ?? row.right)!.kind}</small>
                  </td>
                  <td data-label={leftLabel}>{cell(row.left)}</td>
                  <td data-label={rightLabel}>{cell(row.right)}</td>
                </tr>
              ))}
              <tr>
                <td data-label="Span">
                  <strong>Results</strong>
                </td>
                <td data-label={leftLabel}>{results(traces[0])}</td>
                <td data-label={rightLabel}>{results(traces[1])}</td>
              </tr>
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

/** A generated summary of compared runs: the team's chosen
 * alias, the estimate first, then the summary; never stored. */
export function CompareSummary({
  runs,
  baseline,
  team,
  chatModels,
  canManage,
  csrf,
}: {
  runs: string[];
  baseline: string;
  team: string;
  chatModels: { id: string }[];
  canManage: boolean;
  csrf?: string;
}) {
  const [state, setState] = useState<
    | { kind: "idle" }
    | { kind: "estimate"; model: string; max_usd?: string; tokens: number }
    | { kind: "summary"; model: string; text: string }
    | { kind: "setup" }
  >({ kind: "idle" });
  const [error, setError] = useState("");
  const [alias, setAlias] = useState(chatModels[0]?.id || "");
  const post = (path: string, body: unknown, method = "POST") =>
    api<Record<string, unknown>>(
      path,
      { method, body: JSON.stringify(body) },
      csrf,
    );
  const estimate = async () => {
    setError("");
    try {
      const r = await post("/evals/compare-summary", {
        runs,
        baseline,
        dry_run: true,
      });
      const e = r.estimate as { input_tokens: number; max_usd?: string };
      setState({
        kind: "estimate",
        model: String(r.model),
        max_usd: e.max_usd,
        tokens: e.input_tokens,
      });
    } catch (e) {
      const m = (e as Error).message;
      if (/summary alias|no default/i.test(m)) setState({ kind: "setup" });
      else setError(m);
    }
  };
  return (
    <section className="compare-summary" aria-label="Comparison summary">
      {state.kind === "idle" && (
        <button className="identity-button" onClick={() => void estimate()}>
          Summarize the comparison
        </button>
      )}
      {state.kind === "setup" && (
        <p>
          The team has no summary alias (there is no default).{" "}
          {canManage ? (
            <>
              <select
                aria-label="Summary alias"
                value={alias}
                onChange={(e) => setAlias(e.target.value)}
              >
                {chatModels.map((m) => (
                  <option key={m.id}>{m.id}</option>
                ))}
              </select>{" "}
              <button
                className="identity-button"
                onClick={async () => {
                  try {
                    await post(
                      `/evals/summary-settings/${encodeURIComponent(team)}`,
                      { model: alias },
                      "PUT",
                    );
                    await estimate();
                  } catch (e) {
                    setError((e as Error).message);
                  }
                }}
              >
                Use for this team
              </button>
            </>
          ) : (
            "An administrator of the team chooses one."
          )}
        </p>
      )}
      {state.kind === "estimate" && (
        <p>
          Through <b>{state.model}</b>: about {state.tokens} input tokens
          {state.max_usd
            ? `, at most $${Number(state.max_usd).toFixed(6)}`
            : ""}
          . Only the runs' figures are sent, never item content.{" "}
          <button
            className="identity-button primary"
            onClick={async () => {
              setError("");
              try {
                const r = await post("/evals/compare-summary", {
                  runs,
                  baseline,
                });
                setState({
                  kind: "summary",
                  model: String(r.model),
                  text: String(r.summary),
                });
              } catch (e) {
                setError((e as Error).message);
              }
            }}
          >
            Generate summary
          </button>
        </p>
      )}
      {state.kind === "summary" && (
        <blockquote aria-label="Summary">
          {state.text}
          <footer>
            <small>Generated through {state.model}; not stored.</small>
          </footer>
        </blockquote>
      )}
      {error && <p role="alert">{error}</p>}
    </section>
  );
}
