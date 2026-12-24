import "./agents.css";
import { useAccessColumns } from "./AccessListTools";
import { useTeamNames } from "./teamNames";
import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import { useEffect, useMemo, useState } from "react";
import { api, type Config } from "./api";
import { formatTokens, formatUSD, localTime, utcTitle } from "./format";
import {
  formatMicros,
  presetRange,
  quoteValue,
  rangePresets,
} from "./traceModel.ts";
import { scopeHref } from "./SessionsPage";
import "./traces.css";
import "./sessions.css";

// The agents page (agent_insights): requests over time, the
// recent agents, the most expensive and the slowest, an agent's versions
// in a side panel and a comparison of two. The server filters by the
// reader's teams and decides every field; tool names and instructions show
// only to readers the content ladder allows.

type Figure = {
  team_id: string;
  agent: string;
  version?: string;
  requests: number;
  errors: number;
  spans: number;
  versions: number;
  p95_duration_us: number;
  tokens?: number;
  cost_state?: string;
  cost_usd?: string;
  first_at: string;
  last_at: string;
};

type Usage = {
  agents: Figure[];
  series: {
    agent: string;
    team_id?: string;
    folded?: boolean;
    points: { at: string; requests: number; errors: number }[];
  }[];
  most_expensive?: Figure[];
  highest_latency: Figure[];
  valuation_shown: boolean;
  step_seconds: number;
  from?: string;
  to?: string;
};

type Version = Figure & {
  declared: boolean;
  models: string[];
  instructions_hashes: string[];
  tools_hashes: string[];
  tools?: string[];
  tools_shown: boolean;
};

type Compare = {
  a: Version;
  b: Version;
  models_changed: boolean;
  instructions_changed: boolean;
  tools_changed: boolean;
  tools_shown: boolean;
  tools_added?: string[];
  tools_removed?: string[];
  instructions_shown: boolean;
  instructions_a?: string;
  instructions_b?: string;
};

// Series colors: the trace chart's validated classes (traces-series-0..4;
// the folded "other agents" takes traces-series-5).
const seriesClass = (i: number, folded?: boolean) =>
  `traces-series-${folded ? 5 : i % 5}`;

function cost(state?: string, usd?: string): string {
  if (!state || state === "none") return "—";
  if (state === "unknown" || usd === undefined) return "Unknown";
  return state === "partial" ? `≥ ${formatUSD(usd)}` : formatUSD(usd);
}

function errorRate(f: Figure): string {
  return f.requests ? `${((100 * f.errors) / f.requests).toFixed(1)}%` : "—";
}

export function AgentUsagePage({ config }: { config: Config }) {
  const columns = useAccessColumns(config.admin_user_id || "", "agent-usage", [
    "Last seen",
    "Versions",
    "p95 latency",
    "Tokens",
    "Cost",
    "Spans",
  ]);
  const teams = useTeamNames();
  const [range, setRange] = useState("24h");
  const [refresh, setRefresh] = useState(0);
  const [usage, setUsage] = useState<Usage | null>(null);
  const [error, setError] = useState("");
  const [open, setOpen] = useState<{ agent: string; team: string } | null>(
    null,
  );
  const { from, to } = useMemo(() => presetRange(range), [range]);
  useEffect(() => {
    let live = true;
    setError("");
    api<Usage>(`/agent-usage?${new URLSearchParams({ from, to })}`)
      .then((r) => live && setUsage(r))
      .catch((e: Error) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [from, to, refresh]);
  const valuation = usage?.valuation_shown ?? false;
  return (
    <div className="traces-page agents-page">
      <div className="page-heading">
        <div>
          <PageTitle title="Agent usage">
            Agents the client declared with <code>X-Gateway-Agent-Id</code> or a
            recognized agent run named. A version is the client&apos;s{" "}
            <code>X-Gateway-Agent-Version</code>, else a fingerprint of the
            instructions, tools and model it sent.
          </PageTitle>
        </div>
        <button
          className="identity-button primary"
          onClick={() => setRefresh((n) => n + 1)}
        >
          Refresh usage
        </button>
      </div>
      <div className="traces-range" data-records-filter>
        <select
          aria-label="Time range"
          value={range}
          onChange={(e) => setRange(e.target.value)}
        >
          {rangePresets.map((p) => (
            <option key={p.id} value={p.id}>
              {p.label}
            </option>
          ))}
        </select>
        {columns.menu}
      </div>
      {error && (
        <p className="error-banner" role="alert">
          {error}
        </p>
      )}
      <section
        className="session-section"
        aria-label="Recent agents"
        data-records
      >
        <h3>Recent agents</h3>
        <div className="traces-table-wrap">
          <div
            className="traces-table is-compact"
            role="table"
            aria-label="Agents"
          >
            <div className="traces-tr traces-th" role="row">
              <span role="columnheader">Agent</span>
              <span role="columnheader" hidden={columns.hide(0)}>
                Last seen
              </span>
              <span role="columnheader" hidden={columns.hide(1)}>
                Versions
              </span>
              <span role="columnheader" hidden={columns.hide(2)}>
                p95 latency
              </span>
              <span role="columnheader" hidden={columns.hide(3)}>
                Tokens
              </span>
              {valuation && (
                <span role="columnheader" hidden={columns.hide(4)}>
                  Cost
                </span>
              )}
              <span role="columnheader" hidden={columns.hide(5)}>
                Spans
              </span>
              <span role="columnheader">Error rate</span>
              <span role="columnheader" aria-label="Actions" />
            </div>
            {(usage?.agents ?? []).map((f) => (
              <div
                key={f.team_id + ":" + f.agent}
                className="traces-tr"
                role="row"
              >
                <span className="sessions-td-id" role="cell">
                  <button
                    className="identity-link"
                    onClick={() => setOpen({ agent: f.agent, team: f.team_id })}
                  >
                    {f.agent}
                  </button>
                  <span className="traces-sub" title={f.team_id}>
                    {teams[f.team_id] || f.team_id}
                  </span>
                </span>
                <span
                  role="cell"
                  hidden={columns.hide(0)}
                  title={utcTitle(f.last_at)}
                >
                  {localTime(f.last_at)}
                </span>
                <span role="cell" hidden={columns.hide(1)}>
                  {f.versions} {f.versions === 1 ? "version" : "versions"}
                </span>
                <span role="cell" hidden={columns.hide(2)}>
                  p95 {formatMicros(f.p95_duration_us)}
                </span>
                <span role="cell" hidden={columns.hide(3)}>
                  {formatTokens(f.tokens)} tokens
                </span>
                {valuation && (
                  <span role="cell" hidden={columns.hide(4)}>
                    {cost(f.cost_state, f.cost_usd)}
                  </span>
                )}
                <span role="cell" hidden={columns.hide(5)}>
                  {f.spans} spans
                </span>
                <span role="cell">
                  <span className={f.errors ? "status-off" : "status-on"}>
                    {errorRate(f)} errors
                  </span>
                </span>
                <span role="cell">
                  <RowMenu label={`Manage ${f.agent}`}>
                    <button
                      className="identity-link"
                      onClick={() =>
                        setOpen({ agent: f.agent, team: f.team_id })
                      }
                    >
                      Open usage
                    </button>
                  </RowMenu>
                </span>
              </div>
            ))}
          </div>
        </div>
        {usage && usage.agents.length === 0 && (
          <p className="sessions-empty">No agent in this time range.</p>
        )}
      </section>
      {usage && (
        <details className="feature-group">
          <summary>Usage trend and rankings</summary>
          <UsageChart usage={usage} />
          <div className="agents-rankings">
            {valuation && (
              <Ranking
                title="Most expensive agents"
                list={usage?.most_expensive ?? []}
                value={(f) => cost(f.cost_state, f.cost_usd)}
                onOpen={setOpen}
              />
            )}
            <Ranking
              title="Highest latency agents"
              list={usage?.highest_latency ?? []}
              value={(f) => `p95 ${formatMicros(f.p95_duration_us)}`}
              onOpen={setOpen}
            />
          </div>
        </details>
      )}
      {open && (
        <AgentPanel
          agent={open.agent}
          team={open.team}
          from={from}
          to={to}
          range={range}
          valuation={valuation}
          onClose={() => setOpen(null)}
        />
      )}
    </div>
  );
}

function Ranking({
  title,
  list,
  value,
  onOpen,
}: {
  title: string;
  list: Figure[];
  value: (f: Figure) => string;
  onOpen: (o: { agent: string; team: string }) => void;
}) {
  return (
    <section className="session-section" aria-label={title}>
      <h3>{title}</h3>
      <ol className="session-results">
        {list.map((f) => (
          <li key={f.team_id + f.agent}>
            <button
              type="button"
              className="trace-chip-link"
              onClick={() => onOpen({ agent: f.agent, team: f.team_id })}
            >
              {f.agent}
            </button>{" "}
            <span className="traces-sub">{value(f)}</span>
          </li>
        ))}
      </ol>
    </section>
  );
}

function UsageChart({ usage }: { usage: Usage }) {
  // Every step of the range is a column, so traffic in one hour of a day
  // reads as one column and not as a band across the chart.
  const step = Math.max(1, usage.step_seconds) * 1000;
  const from = Date.parse(usage.from ?? "");
  const to = Date.parse(usage.to ?? "");
  const seen = usage.series.flatMap((s) =>
    s.points.map((p) => Date.parse(p.at)),
  );
  const times: number[] = [];
  if (
    Number.isFinite(from) &&
    Number.isFinite(to) &&
    (to - from) / step <= 400
  ) {
    for (let t = from; t < to; t += step) times.push(t);
  }
  for (const t of seen) if (!times.includes(t)) times.push(t);
  times.sort((a, b) => a - b);
  const at = (s: Usage["series"][number], t: number) =>
    s.points.find((p) => Date.parse(p.at) === t)?.requests ?? 0;
  const max = Math.max(
    1,
    ...times.map((t) => usage.series.reduce((n, s) => n + at(s, t), 0)),
  );
  return (
    <section className="session-section" aria-label="Agent usage">
      <h3>Agent usage</h3>
      <div
        className="agents-chart"
        role="img"
        aria-label="Requests per agent over time"
      >
        {times.map((t) => {
          const total = usage.series.reduce((n, s) => n + at(s, t), 0);
          return (
            <div
              key={t}
              className="agents-bar"
              title={`${localTime(new Date(t).toISOString())}: ${total} requests`}
            >
              {usage.series.map((s, i) => {
                const n = at(s, t);
                return n ? (
                  <span
                    key={s.agent + (s.team_id ?? "")}
                    className={seriesClass(i, s.folded)}
                    style={{ height: `${(100 * n) / max}%` }}
                  />
                ) : null;
              })}
            </div>
          );
        })}
      </div>
      <ul className="agents-legend">
        {usage.series.map((s, i) => (
          <li key={s.agent + (s.team_id ?? "")}>
            <span className={`agents-swatch ${seriesClass(i, s.folded)}`} />
            {s.agent}
            {s.team_id ? (
              <span className="traces-sub"> {s.team_id}</span>
            ) : null}
          </li>
        ))}
      </ul>
    </section>
  );
}

function AgentPanel({
  agent,
  team,
  from,
  to,
  range,
  valuation,
  onClose,
}: {
  agent: string;
  team: string;
  from: string;
  to: string;
  range: string;
  valuation: boolean;
  onClose: () => void;
}) {
  const [versions, setVersions] = useState<Version[] | null>(null);
  const [error, setError] = useState("");
  const [a, setA] = useState("");
  const [b, setB] = useState("");
  const [cmp, setCmp] = useState<Compare | null>(null);
  useEffect(() => {
    let live = true;
    setVersions(null);
    setCmp(null);
    api<{ versions: Version[] }>(
      `/agent-usage/${encodeURIComponent(agent)}?${new URLSearchParams({ team, from, to })}`,
    )
      .then((r) => {
        if (!live) return;
        setVersions(r.versions);
        setA(r.versions[1]?.version ?? "");
        setB(r.versions[0]?.version ?? "");
      })
      .catch((e: Error) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [agent, team, from, to]);
  const compare = () => {
    setCmp(null);
    api<Compare>(
      `/agent-usage/${encodeURIComponent(agent)}/compare?${new URLSearchParams({ team, from, to, a, b })}`,
    )
      .then(setCmp)
      .catch((e: Error) => setError(e.message));
  };
  const term = `agent:${quoteValue(agent)} team:${quoteValue(team)}`;
  return (
    <aside className="agents-panel" aria-label={`Agent ${agent}`}>
      <div className="session-detail-head">
        <h3 className="session-title">{agent}</h3>
        <span className="traces-sub">{team}</span>
        <button
          type="button"
          className="identity-button session-nav"
          onClick={onClose}
        >
          Close
        </button>
      </div>
      <div className="session-actions">
        <a
          className="identity-button"
          href={`#/traces?scope=spans&q=${encodeURIComponent(term)}&range=${range}`}
        >
          View spans
        </a>
        <a
          className="identity-button"
          href={scopeHref("sessions", { q: term, range })}
        >
          View sessions
        </a>
      </div>
      {error && (
        <p className="error-banner" role="alert">
          {error}
        </p>
      )}
      <ul className="session-results" aria-label="Versions">
        {(versions ?? []).map((v) => (
          <li key={v.version} className="agents-version">
            <strong>{v.version}</strong>{" "}
            <span className="traces-sub">
              {v.declared ? "declared" : "fingerprint"} · {v.requests}{" "}
              {v.requests === 1 ? "request" : "requests"} · p95{" "}
              {formatMicros(v.p95_duration_us)} · {errorRate(v)} errors ·{" "}
              {formatTokens(v.tokens)} tokens
              {valuation ? ` · ${cost(v.cost_state, v.cost_usd)}` : ""} · last{" "}
              {localTime(v.last_at)}
            </span>
            <div className="traces-sub">
              Model {v.models.join(", ") || "—"} ·{" "}
              {v.tools_shown
                ? `Tools ${v.tools?.join(", ") || "none"}`
                : `${v.tools_hashes.length ? "Tools recorded" : "No tools"}`}
            </div>
          </li>
        ))}
      </ul>
      {versions && versions.length > 1 && (
        <section className="session-section" aria-label="Compare versions">
          <h3>Compare two versions</h3>
          <div className="session-actions">
            <select
              aria-label="First version"
              value={a}
              onChange={(e) => setA(e.target.value)}
            >
              {versions.map((v) => (
                <option key={v.version}>{v.version}</option>
              ))}
            </select>
            <select
              aria-label="Second version"
              value={b}
              onChange={(e) => setB(e.target.value)}
            >
              {versions.map((v) => (
                <option key={v.version}>{v.version}</option>
              ))}
            </select>
            <button
              type="button"
              className="identity-button"
              onClick={compare}
              disabled={!a || !b || a === b}
            >
              Compare
            </button>
          </div>
          {cmp && (
            <dl className="session-counters agents-diff">
              <div>
                <dt>Model</dt>
                <dd>
                  {cmp.models_changed
                    ? `${cmp.a.models.join(", ")} → ${cmp.b.models.join(", ")}`
                    : `Same (${cmp.a.models.join(", ")})`}
                </dd>
              </div>
              <div>
                <dt>Tools</dt>
                <dd>
                  {!cmp.tools_changed
                    ? "Same"
                    : cmp.tools_shown
                      ? `Added ${cmp.tools_added?.join(", ") || "none"}; removed ${cmp.tools_removed?.join(", ") || "none"}`
                      : "Changed (names need the records' structure)"}
                </dd>
              </div>
              <div className="agents-diff-wide">
                <dt>Instructions</dt>
                <dd>
                  {!cmp.instructions_changed ? (
                    "Same"
                  ) : cmp.instructions_shown ? (
                    <div className="agents-instructions">
                      <pre aria-label="First version's instructions">
                        {cmp.instructions_a || "Not captured"}
                      </pre>
                      <pre aria-label="Second version's instructions">
                        {cmp.instructions_b || "Not captured"}
                      </pre>
                    </div>
                  ) : (
                    "Changed (the text needs the sent view of captured records)"
                  )}
                </dd>
              </div>
            </dl>
          )}
        </section>
      )}
    </aside>
  );
}
