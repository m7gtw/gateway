import { useAccessColumns } from "./AccessListTools";
import { useTeamNames } from "./teamNames";
import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import { useEffect, useRef, useState } from "react";
import { GitBranch, RefreshCw, TriangleAlert } from "lucide-react";
import { api, can, number, type Config } from "./api";
import { Empty } from "./components";
import { localTime, utcTitle } from "./format";
import { Identifier } from "./Identifier";
import { AgentRunThreadView } from "./AgentRunThread";
import { BasisChip, TaskText } from "./AgentRunParts";
import {
  defaultRunFilters,
  parseRunHash,
  readRunFilters,
  recognitionRules,
  runFiltersHref,
  runHref,
  runListQuery,
  settingRows,
  sourceWording,
  yesNo,
  type AgentRecognitionSettings,
  type AgentRun,
  type AgentRunList,
  type RunFilters,
  type RunScope,
} from "./agentRunModel.ts";
import { presetRange, rangePresets } from "./traceModel.ts";
import { tabKeys } from "./tabKeys";
import "./traces.css";
import "./agentRuns.css";

// The Agent runs screen (agent_recognition): the coding-agent
// runs the gateway recognized from the traffic, by agent, task and owner,
// and one run as a thread. The server scopes every row to the reader's
// teams and decides what of a task the reader sees; this screen only asks
// and draws. A listing is an audited read of each task it shows, so the
// list never refreshes on a timer.

function toLocalInput(iso: string) {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return new Date(d.getTime() - d.getTimezoneOffset() * 60000)
    .toISOString()
    .slice(0, 16);
}

export function AgentRunsPage({
  config,
  tracesOn,
}: {
  config: Config;
  // The Traces screen is available: a model call links to its trace.
  tracesOn: boolean;
}) {
  const columns = useAccessColumns(config.admin_user_id || "", "agent-runs", [
    "Task",
    "Owner",
    "Activity",
    "Started",
    "Last activity",
  ]);
  const teamNames = useTeamNames();
  const [filters, setFilters] = useState<RunFilters>(() =>
    readRunFilters(window.location.hash),
  );
  const [draft, setDraft] = useState({
    team: filters.team,
    key: filters.key,
    run: filters.run,
  });
  const [detail, setDetail] = useState(() =>
    parseRunHash(window.location.hash),
  );
  const [runs, setRuns] = useState<AgentRun[]>([]);
  const [page, setPage] = useState<AgentRunList | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  // The server answered feature_disabled: the flag, or one it needs.
  const [disabled, setDisabled] = useState(false);
  const [tick, setTick] = useState(0);
  const rangeRef = useRef({ from: "", to: "" });
  // A page that is no longer the current question's is dropped.
  const generation = useRef(0);

  useEffect(() => {
    const onHash = () => {
      const hash = window.location.hash;
      setDetail(parseRunHash(hash));
      if (hash === "#/agent_runs" || hash.startsWith("#/agent_runs?")) {
        const next = readRunFilters(hash);
        setFilters(next);
        setDraft({ team: next.team, key: next.key, run: next.run });
      }
    };
    window.addEventListener("hashchange", onHash);
    window.addEventListener("popstate", onHash);
    return () => {
      window.removeEventListener("hashchange", onHash);
      window.removeEventListener("popstate", onHash);
    };
  }, []);
  useEffect(() => {
    if (detail) return;
    const next = runFiltersHref(filters);
    if (window.location.hash !== next)
      window.history.replaceState(null, "", next);
  }, [filters, detail]);

  useEffect(() => {
    if (detail) return;
    const controller = new AbortController();
    const range =
      filters.range === "custom" && filters.from && filters.to
        ? { from: filters.from, to: filters.to }
        : presetRange(filters.range);
    rangeRef.current = range;
    generation.current++;
    setLoading(true);
    setError("");
    api<AgentRunList>(`/agent-runs?${runListQuery(filters, range)}`, {
      signal: controller.signal,
    })
      .then((r) => {
        setPage(r);
        setRuns(r.runs ?? []);
        setDisabled(false);
      })
      .catch(
        (
          e: Error & { status?: number; body?: { error?: { code?: string } } },
        ) => {
          if (controller.signal.aborted) return;
          setRuns([]);
          setPage(null);
          if (e.status === 404 && e.body?.error?.code === "feature_disabled")
            setDisabled(true);
          else setError(e.message);
        },
      )
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
  }, [filters, tick, detail]);

  const loadMore = async () => {
    if (!page?.next_cursor || loading) return;
    const asked = generation.current;
    setLoading(true);
    try {
      const r = await api<AgentRunList>(
        `/agent-runs?${runListQuery(filters, rangeRef.current, page.next_cursor)}`,
      );
      if (asked !== generation.current) return;
      setRuns((prev) => [...prev, ...(r.runs ?? [])]);
      setPage(r);
    } catch (e) {
      if (asked === generation.current) setError((e as Error).message);
    } finally {
      if (asked === generation.current) setLoading(false);
    }
  };

  if (detail)
    return (
      <AgentRunThreadView
        key={`${detail.team}:${detail.runID}`}
        address={detail}
        tracesOn={tracesOn}
        onClose={() => {
          window.location.hash = runFiltersHref(filters);
        }}
      />
    );

  if (disabled)
    return (
      <Empty label="Agent runs are turned off. An administrator can turn on the agent_recognition feature (it needs agent_sessions, request_logs and usage_analytics) under Settings, Features." />
    );

  const filtered =
    !!filters.agent || !!filters.team || !!filters.key || !!filters.run;
  const open = (run: AgentRun) => {
    window.location.hash = runHref(run);
  };

  return (
    <div className="traces-page agent-runs-page">
      <div className="page-heading compact">
        <div>
          <PageTitle title="Agent runs">
            Each run an agent made through the gateway, with its subagents, tool
            calls, tokens and cost.
          </PageTitle>
        </div>
        <button
          type="button"
          className="identity-button primary"
          aria-label="Refresh"
          title="Refresh"
          onClick={() => setTick((n) => n + 1)}
        >
          <RefreshCw size={15} className={loading ? "spinning" : undefined} />{" "}
          Refresh
        </button>
      </div>
      <form
        className="agent-runs-filters"
        data-records-filter
        aria-label="Filters"
        onSubmit={(e) => {
          e.preventDefault();
          setFilters((f) => ({
            ...f,
            team: draft.team.trim(),
            key: draft.key.trim(),
            run: draft.run.trim(),
          }));
        }}
      >
        <div
          className="span-toggle"
          role="tablist"
          aria-label="Runs listed"
          onKeyDown={tabKeys}
        >
          {(["roots", "all"] as RunScope[]).map((s) => (
            <button
              key={s}
              type="button"
              role="tab"
              aria-selected={filters.scope === s}
              title={
                s === "roots"
                  ? "Runs a user started; their subagents are counted as branches"
                  : "Every run, subagents included"
              }
              onClick={() => setFilters((f) => ({ ...f, scope: s }))}
            >
              {s === "roots" ? "Top-level runs" : "All runs"}
            </button>
          ))}
        </div>
        <div className="traces-range">
          <select
            aria-label="Time range"
            value={filters.range}
            onChange={(e) => {
              const range = e.target.value;
              setFilters((f) =>
                range === "custom"
                  ? {
                      ...f,
                      range,
                      from: f.from || rangeRef.current.from,
                      to: f.to || rangeRef.current.to,
                    }
                  : { ...f, range, from: "", to: "" },
              );
            }}
          >
            {rangePresets.map((p) => (
              <option key={p.id} value={p.id}>
                {p.label}
              </option>
            ))}
            <option value="custom">Custom range</option>
          </select>
          {filters.range === "custom" && (
            <>
              <input
                type="datetime-local"
                aria-label="From"
                value={toLocalInput(filters.from)}
                onChange={(e) => {
                  const d = new Date(e.target.value);
                  if (!Number.isNaN(d.getTime()))
                    setFilters((f) => ({ ...f, from: d.toISOString() }));
                }}
              />
              <input
                type="datetime-local"
                aria-label="To"
                value={toLocalInput(filters.to)}
                onChange={(e) => {
                  const d = new Date(e.target.value);
                  if (!Number.isNaN(d.getTime()))
                    setFilters((f) => ({ ...f, to: d.toISOString() }));
                }}
              />
            </>
          )}
        </div>
        <label>
          <span>Agent</span>
          <select
            aria-label="Agent"
            value={filters.agent}
            onChange={(e) =>
              setFilters((f) => ({ ...f, agent: e.target.value }))
            }
          >
            <option value="">Any agent</option>
            {[
              ...new Set([
                ...(page?.agents ?? []),
                ...(filters.agent ? [filters.agent] : []),
              ]),
            ].map((a) => (
              <option key={a} value={a}>
                {a}
              </option>
            ))}
          </select>
        </label>
        <label>
          <span>Team</span>
          <input
            type="text"
            aria-label="Team ID"
            placeholder="Team ID"
            maxLength={256}
            value={draft.team}
            onChange={(e) => setDraft((d) => ({ ...d, team: e.target.value }))}
          />
        </label>
        <label>
          <span>Key</span>
          <input
            type="text"
            aria-label="Key ID"
            placeholder="Key ID"
            maxLength={256}
            value={draft.key}
            onChange={(e) => setDraft((d) => ({ ...d, key: e.target.value }))}
          />
        </label>
        <label>
          <span>Run ID</span>
          <input
            type="text"
            aria-label="Run ID prefix"
            placeholder="Begins with"
            maxLength={128}
            value={draft.run}
            onChange={(e) => setDraft((d) => ({ ...d, run: e.target.value }))}
          />
        </label>
        {columns.menu}
        <div className="agent-runs-filter-actions">
          <button type="submit" className="identity-button primary">
            Apply
          </button>
          {filtered && (
            <button
              type="button"
              className="link-button"
              onClick={() => {
                setDraft({ team: "", key: "", run: "" });
                setFilters((f) => ({
                  ...defaultRunFilters,
                  range: f.range,
                  from: f.from,
                  to: f.to,
                  scope: f.scope,
                }));
              }}
            >
              Clear filters
            </button>
          )}
        </div>
      </form>

      {error && (
        <div className="journey-error" role="alert">
          {error}
        </div>
      )}

      <p className="agent-runs-count" role="status">
        {loading && !runs.length
          ? "Loading runs…"
          : `${number(runs.length)}${page?.next_cursor ? "+" : ""} ${runs.length === 1 ? "run" : "runs"}`}
        {page && (
          <span>
            {" "}
            · task text:{" "}
            {page.task_capture === "off"
              ? "not kept (task_capture off)"
              : `kept (${page.task_capture})`}
          </span>
        )}
      </p>

      <div className="traces-table-wrap agent-runs-table-wrap" data-records>
        <div
          className="traces-table is-compact"
          role="table"
          aria-label="Agent runs"
        >
          <div className="traces-tr traces-th" role="row">
            <span role="columnheader">Agent</span>
            <span role="columnheader" hidden={columns.hide(0)}>
              Task
            </span>
            <span role="columnheader" hidden={columns.hide(1)}>
              Owner
            </span>
            <span role="columnheader" hidden={columns.hide(2)}>
              Activity
            </span>
            <span role="columnheader" hidden={columns.hide(3)}>
              Started
            </span>
            <span role="columnheader" hidden={columns.hide(4)}>
              Last activity
            </span>
            <span role="columnheader" aria-label="Actions" />
          </div>
          {runs.map((run) => (
            <div
              key={`${run.team_id}:${run.run_id}`}
              className={`traces-tr agent-runs-row${run.errors > 0 ? " is-error" : ""}`}
              role="row"
              onClick={(e) => {
                // A click on a link or a copy button is its own action.
                if ((e.target as HTMLElement).closest("a, button")) return;
                open(run);
              }}
            >
              <span role="cell" className="agent-runs-td-agent">
                <a
                  className="agent-runs-open"
                  href={runHref(run)}
                  aria-label={`Open run ${run.run_id} of ${run.agent}`}
                >
                  {run.agent}
                </a>
                {run.agent_type && (
                  <span className="agent-runs-type">{run.agent_type}</span>
                )}
                <span className="agent-runs-badges">
                  <BasisChip basis={run.run_basis} />
                  {run.from_transcript && (
                    <span
                      className="trace-chip"
                      title="A client plugin uploaded a transcript of this run"
                    >
                      transcript uploaded
                    </span>
                  )}
                  {run.children > 0 && (
                    <span
                      className="trace-chip agent-run-chip-branch"
                      title="Subagent runs this run started"
                    >
                      <GitBranch size={11} aria-hidden="true" />
                      {number(run.children)}{" "}
                      {run.children === 1 ? "branch" : "branches"}
                    </span>
                  )}
                  {run.compactions > 0 && (
                    <span
                      className="trace-chip"
                      title="Times the client replaced its context with a summary"
                    >
                      {number(run.compactions)}{" "}
                      {run.compactions === 1 ? "compaction" : "compactions"}
                    </span>
                  )}
                  {run.errors > 0 && (
                    <span className="trace-chip agent-run-chip-error">
                      {number(run.errors)}{" "}
                      {run.errors === 1 ? "error" : "errors"}
                    </span>
                  )}
                </span>
              </span>
              <span
                role="cell"
                hidden={columns.hide(0)}
                className="agent-runs-td-task"
              >
                <TaskText task={run.task} />
              </span>
              <span
                role="cell"
                hidden={columns.hide(1)}
                className="agent-runs-td-owner"
              >
                <span className="agent-runs-owner-line">
                  <span className="agent-runs-owner-label">Key</span>
                  <Identifier value={run.key_id} max={22} />
                </span>
                {run.principal && (
                  <span className="agent-runs-owner-line">
                    <span className="agent-runs-owner-label">Principal</span>
                    <span title={run.principal}>{run.principal}</span>
                  </span>
                )}
                <span className="agent-runs-owner-line">
                  <span className="agent-runs-owner-label">Team</span>
                  <span title={run.team_id}>
                    {teamNames[run.team_id] || run.team_id}
                  </span>
                </span>
              </span>
              <span
                role="cell"
                hidden={columns.hide(2)}
                className="agent-runs-td-activity"
              >
                <span>
                  {number(run.model_calls)}{" "}
                  {run.model_calls === 1 ? "model call" : "model calls"}
                </span>
                <span>
                  {number(run.tool_steps)}{" "}
                  {run.tool_steps === 1 ? "tool step" : "tool steps"}
                </span>
                <span>
                  {number(run.turns)} {run.turns === 1 ? "turn" : "turns"}
                </span>
              </span>
              <span
                role="cell"
                className="agent-runs-td-time"
                hidden={columns.hide(3)}
                data-label="Started"
                title={utcTitle(run.first_at)}
              >
                {localTime(run.first_at)}
              </span>
              <span
                role="cell"
                className="agent-runs-td-time"
                hidden={columns.hide(4)}
                data-label="Last activity"
                title={utcTitle(run.last_at)}
              >
                {localTime(run.last_at)}
              </span>
              <span role="cell">
                <RowMenu label={`Manage ${run.run_id}`}>
                  <button className="identity-link" onClick={() => open(run)}>
                    Open run
                  </button>
                </RowMenu>
              </span>
            </div>
          ))}
        </div>
        {!loading && !error && runs.length === 0 && (
          <p className="table-note">
            {filtered
              ? "No runs match these filters."
              : "No agent runs in this time range."}
          </p>
        )}
      </div>
      {page?.next_cursor && (
        <button
          type="button"
          className="identity-button traces-more"
          disabled={loading}
          onClick={() => void loadMore()}
        >
          {loading ? "Loading…" : "Load more"}
        </button>
      )}

      {can(config, "config:read") && <AgentRunSettings />}
    </div>
  );
}

// AgentRunSettings shows the effective agent_recognition block: each value
// with where it comes from and the rules in the order they are tried. It
// is read-only: the block is set in the YAML.
function AgentRunSettings() {
  const [settings, setSettings] = useState<AgentRecognitionSettings | null>(
    null,
  );
  const [error, setError] = useState("");
  // A session the server refuses sees no panel at all.
  const [hidden, setHidden] = useState(false);

  useEffect(() => {
    const controller = new AbortController();
    api<AgentRecognitionSettings>("/agent-runs/settings", {
      signal: controller.signal,
    })
      .then(setSettings)
      .catch((e: Error & { status?: number }) => {
        if (controller.signal.aborted) return;
        if (e.status === 403 || e.status === 404) setHidden(true);
        else setError(e.message);
      });
    return () => controller.abort();
  }, []);

  if (hidden) return null;
  const s = settings;
  const sources = s?.sources ?? {};
  const rows = s ? settingRows(s) : [];

  return (
    <details className="feature-group agent-runs-settings">
      <summary>
        <span>Recognition settings</span>
        {s?.digest_key === "process" && (
          <span className="trace-chip agent-run-chip-warning">
            <TriangleAlert size={11} aria-hidden="true" /> run IDs not stable
          </span>
        )}
      </summary>
      {error && (
        <div className="journey-error" role="alert">
          Could not load the settings. {error}
        </div>
      )}
      {!s && !error && <p className="drawer-intro">Loading settings…</p>}
      {s && (
        <div className="agent-runs-settings-body">
          <p className="drawer-intro">
            This block is set in the YAML under <code>agent_recognition</code>{" "}
            and applies without a restart.
          </p>
          {s.digest_key === "process" && (
            <div className="agent-runs-warning" role="alert">
              <TriangleAlert size={15} aria-hidden="true" />
              <span>
                No stable secret keys the run digests (digest_key:{" "}
                <code>process</code>). Each replica and each restart derives
                other run IDs and task hashes, so one run is listed as several
                and subagents lose their link. Configure the provider encryption
                key or the session signing key to keep them stable.
              </span>
            </div>
          )}
          <dl className="agent-runs-states">
            <div>
              <dt>Recognition</dt>
              <dd>{yesNo(s.enabled)}</dd>
            </div>
            <div>
              <dt>Transcript ingest</dt>
              <dd>
                {s.transcript_ingest
                  ? "On: POST /v1/traces accepts a client's transcript"
                  : "Off (agent_transcript_ingest and span_store are needed)"}
              </dd>
            </div>
            <div>
              <dt>Digest key</dt>
              <dd>
                <code>{s.digest_key}</code>
              </dd>
            </div>
          </dl>
          <div className="traces-table-wrap agent-runs-settings-table">
            <table aria-label="Effective recognition settings">
              <thead>
                <tr>
                  <th scope="col">Setting</th>
                  <th scope="col">Effective value</th>
                  <th scope="col">Source</th>
                  <th scope="col">What it does</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => (
                  <tr key={row.name}>
                    <th scope="row">
                      <code>{row.name}</code>
                    </th>
                    <td>{row.value}</td>
                    <td>
                      <span className="trace-chip">
                        {sourceWording(row.source)}
                      </span>
                    </td>
                    <td>{row.note}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <h4>
            Rules, in the order they are tried{" "}
            <span className="trace-chip">
              clients: {sourceWording(sources.clients)}
            </span>
          </h4>
          {s.clients.length === 0 ? (
            <p className="drawer-intro">
              No rule: no client is recognized. Add rules under{" "}
              <code>agent_recognition.clients</code> or keep the built-in ones.
            </p>
          ) : (
            <ol className="agent-runs-rules" aria-label="Recognition rules">
              {recognitionRules(s).map(({ rule, fields }, i) => {
                return (
                  <li key={`${rule.origin}:${rule.name}:${i}`}>
                    <div className="agent-runs-rule-head">
                      <strong>{rule.name}</strong>
                      <span className="trace-chip">
                        {rule.origin === "yaml" ? "YAML" : "built in"}
                      </span>
                    </div>
                    {rule.source && (
                      <p className="agent-runs-rule-source">
                        Source: {rule.source}
                      </p>
                    )}
                    {fields.length > 0 && (
                      <details>
                        <summary>
                          What it reads ({fields.length}{" "}
                          {fields.length === 1 ? "field" : "fields"})
                        </summary>
                        <dl>
                          {fields.map((f) => (
                            <div key={f.label}>
                              <dt>{f.label}</dt>
                              <dd>
                                {f.values.map((v, j) => (
                                  <code key={j}>{v}</code>
                                ))}
                              </dd>
                            </div>
                          ))}
                        </dl>
                      </details>
                    )}
                  </li>
                );
              })}
            </ol>
          )}
        </div>
      )}
    </details>
  );
}
