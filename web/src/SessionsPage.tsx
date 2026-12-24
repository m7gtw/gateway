import { PageTitle } from "./PageTitle";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ChevronLeft, ChevronRight } from "lucide-react";
import { api, can, type Config } from "./api";
import { featureAvailable } from "./featureAccess";
import { formatTokens, formatUSD, localTime, utcTitle } from "./format";
import { Identifier } from "./Identifier";
import {
  detailHref,
  formatMicros,
  presetRange,
  quoteValue,
  rangePresets,
} from "./traceModel.ts";
import { QueryBar } from "./QueryBar";
import { catalogueOf, type QueryCatalogue } from "./queryLanguage.ts";
import { BulkDialog } from "./TraceBulkDialog";
import { EvaluateDialog } from "./EvaluatorGallery";
import {
  TurnFeedback,
  TurnFeedbackState,
  turnFeedbackName,
  type TurnVote,
} from "./SessionFeedback";
import { tabKeys } from "./tabKeys";
import "./traces.css";
import "./sessions.css";

// Sessions and end users (session_explorer and end_user_pages):
// two more scopes of the Traces screen. A list over the query bar and a
// time range, and a page for one session (header, child sessions, results,
// transcript) or one end user (totals, traces, sessions, evaluations). The
// server filters by the reader's teams and decides every field and every
// content read; this screen only asks and draws.

export type ExplorerScope = "traces" | "spans" | "sessions" | "users";

type Badge = {
  failed: number;
  passed: number;
  neutral: number;
  pending: number;
  errors: number;
  // Results that could not judge; absent from older gateways.
  skipped?: number;
  results: {
    id: string;
    name: string;
    assessment?: string;
    status?: string;
    value?: number;
    string_value?: string;
    scope?: string;
  }[];
  more?: number;
};

type Content = { state: string; input?: string; output?: string };

type SessionRow = {
  team_id: string;
  session_id: string;
  first_at: string;
  last_at: string;
  duration_us: number;
  traces: number;
  requests: number;
  cost_state?: string;
  cost_usd?: string;
  tokens?: number;
  end_user?: string;
  parent_session_id?: string;
  first_trace_id?: string;
  organization_id?: string;
  agents: string[];
  evaluations?: Badge;
  scores?: { name: string; count: number; failed: number; mean?: number }[];
  content?: Content;
};

type UserRow = {
  team_id: string;
  end_user: string;
  declared: boolean;
  first_at: string;
  last_at: string;
  traces: number;
  sessions: number;
  requests: number;
  errors: number;
  cost_state?: string;
  cost_usd?: string;
  tokens?: number;
  evaluations?: Badge;
};

type Totals = {
  rows: number;
  traces: number;
  cost_state?: string;
  cost_usd?: string;
  tokens?: number;
};

type ListPage<T> = {
  data: T[];
  has_more: boolean;
  next_cursor?: string;
  valuation_shown: boolean;
  evaluations_shown: boolean;
  content_shown?: boolean;
  session_evaluators?: string[];
  totals?: Totals;
  engine?: string;
};

type SessionKey = { id: string; team: string; org: string };

type Address = {
  scope: "sessions" | "users";
  q: string;
  range: string;
  open: string;
  team: string;
  // The organization of the session's part: a team that moved
  // has one row per organization.
  org: string;
};

export function readExplorerScope(): ExplorerScope {
  const hash = window.location.hash;
  const i = hash.indexOf("?");
  if (!hash.startsWith("#/traces?") || i < 0) return "traces";
  const s = new URLSearchParams(hash.slice(i + 1)).get("scope");
  return s === "spans" || s === "sessions" || s === "users" ? s : "traces";
}

// useExplorerScope follows the scope of the Traces screen's address, so
// the screen switches between the trace explorer and these lists.
export function useExplorerScope(): ExplorerScope {
  const [scope, setScope] = useState<ExplorerScope>(readExplorerScope);
  useEffect(() => {
    const on = () => setScope(readExplorerScope());
    window.addEventListener("hashchange", on);
    window.addEventListener("popstate", on);
    return () => {
      window.removeEventListener("hashchange", on);
      window.removeEventListener("popstate", on);
    };
  }, []);
  return scope;
}

function readAddress(): Address {
  const hash = window.location.hash;
  const i = hash.indexOf("?");
  const p = new URLSearchParams(i >= 0 ? hash.slice(i + 1) : "");
  return {
    scope: p.get("scope") === "users" ? "users" : "sessions",
    q: p.get("q") ?? "",
    range: p.get("range") ?? "24h",
    open: p.get("open") ?? "",
    team: p.get("team") ?? "",
    org: p.get("org") ?? "",
  };
}

export function scopeHref(
  scope: ExplorerScope,
  extra: Record<string, string> = {},
): string {
  const p = new URLSearchParams();
  if (scope !== "traces") p.set("scope", scope);
  for (const [k, v] of Object.entries(extra)) if (v) p.set(k, v);
  const q = p.toString();
  return `#/traces${q ? `?${q}` : ""}`;
}

function go(href: string) {
  if (window.location.hash !== href) window.location.hash = href;
}

// The cost of a row: exact, partial named, unknown never zero.
function cost(state?: string, usd?: string): string {
  if (!state) return "—";
  if (state === "none") return "—";
  if (state === "unknown" || usd === undefined) return "Unknown";
  return state === "partial" ? `≥ ${formatUSD(usd)}` : formatUSD(usd);
}

function costTitle(state?: string): string {
  return state === "partial"
    ? "Some requests of this row could not be valued: the amount is what is known"
    : state === "unknown"
      ? "No request of this row could be valued"
      : "";
}

// The page heading both halves of the Traces screen show, in its compact
// form: the explorer's controls and results stay in the first screen.
export function TracesHeading() {
  return (
    <div className="page-heading compact">
      <div>
        <div className="eyebrow violet">OBSERVABILITY / EXPLORER</div>
        <PageTitle title="Traces">
          Every request and agent step as a tree of spans, to search, chart and
          open.
        </PageTitle>
      </div>
    </div>
  );
}

// ScopeTabs is the scope strip both halves of the Traces screen show.
export function ScopeTabs({
  config,
  scope,
  onScope,
}: {
  config: Config;
  scope: ExplorerScope;
  onScope?: (s: "traces" | "spans") => void;
}) {
  const scopes: ExplorerScope[] = ["traces", "spans"];
  if (featureAvailable(config, "session_explorer")) scopes.push("sessions");
  if (featureAvailable(config, "end_user_pages")) scopes.push("users");
  const label: Record<ExplorerScope, string> = {
    traces: "Traces",
    spans: "Spans",
    sessions: "Sessions",
    users: "Users",
  };
  return (
    <div
      className="span-toggle"
      role="tablist"
      aria-label="Scope"
      onKeyDown={tabKeys}
    >
      {scopes.map((s) => (
        <button
          key={s}
          type="button"
          role="tab"
          aria-selected={scope === s}
          onClick={() => {
            if ((s === "traces" || s === "spans") && onScope) onScope(s);
            else go(scopeHref(s));
          }}
        >
          {label[s]}
        </button>
      ))}
    </div>
  );
}

function BadgeChip({ badge }: { badge?: Badge }) {
  if (!badge) return null;
  const failed = badge.failed + badge.errors;
  const names = badge.results
    .map(
      (r) =>
        `${r.name}: ${r.status && r.status !== "ok" ? r.status : r.assessment || (r.value ?? r.string_value ?? "")}`,
    )
    .join("\n");
  // A badge never reads "0 passed": results that judged nothing (neutral,
  // skipped for lack of captured content) say what they are.
  const skipped =
    badge.skipped ?? badge.results.filter((r) => r.status === "skipped").length;
  const [label, tone] =
    failed > 0
      ? [`${failed} failed`, "is-fail"]
      : badge.passed > 0
        ? [`${badge.passed} passed`, "is-pass"]
        : badge.neutral > 0
          ? [`${badge.neutral} neutral`, "is-none"]
          : skipped > 0
            ? [`${skipped} skipped`, "is-none"]
            : ["", "is-none"];
  if (!label && badge.pending === 0) return null;
  return (
    <span className={`session-badge ${tone}`} title={names}>
      {label}
      {badge.pending > 0 ? `${label ? " · " : ""}${badge.pending} pending` : ""}
    </span>
  );
}

export function SessionsPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [address, setAddress] = useState<Address>(readAddress);
  useEffect(() => {
    const on = () => setAddress(readAddress());
    window.addEventListener("hashchange", on);
    return () => window.removeEventListener("hashchange", on);
  }, []);
  const update = useCallback((next: Partial<Address>) => {
    const a = { ...readAddress(), ...next };
    const extra: Record<string, string> = {};
    if (a.q) extra.q = a.q;
    if (a.range !== "24h") extra.range = a.range;
    if (a.open) extra.open = a.open;
    if (a.open && a.team) extra.team = a.team;
    if (a.open && a.org) extra.org = a.org;
    go(scopeHref(a.scope, extra));
  }, []);
  const [order, setOrder] = useState<SessionKey[]>([]);
  if (address.open && address.scope === "sessions")
    return (
      <SessionDetail
        config={config}
        csrf={csrf}
        id={address.open}
        team={address.team}
        org={address.org}
        order={order}
        onBack={() => update({ open: "", team: "", org: "" })}
        onOpen={(id, team, org = "") => update({ open: id, team, org })}
      />
    );
  if (address.open && address.scope === "users")
    return (
      <UserDetail
        config={config}
        csrf={csrf}
        id={address.open}
        team={address.team}
        range={address.range}
        onBack={() => update({ open: "", team: "", org: "" })}
      />
    );
  return (
    <ScopeList
      key={address.scope}
      config={config}
      csrf={csrf}
      address={address}
      update={update}
      onOrder={setOrder}
    />
  );
}

function ScopeList({
  config,
  csrf,
  address,
  update,
  onOrder,
}: {
  config: Config;
  csrf: string;
  address: Address;
  update: (a: Partial<Address>) => void;
  onOrder: (o: SessionKey[]) => void;
}) {
  const sessions = address.scope === "sessions";
  const full = featureAvailable(config, "trace_query");
  const [catalogue, setCatalogue] = useState<QueryCatalogue | null>(null);
  const [rows, setRows] = useState<(SessionRow | UserRow)[]>([]);
  const [page, setPage] = useState<ListPage<SessionRow | UserRow> | null>(null);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [content, setContent] = useState(false);
  const asked = useRef(0);
  useEffect(() => {
    if (!full) return;
    const c = new AbortController();
    api<unknown>(`/query/fields?scope=${address.scope}`, { signal: c.signal })
      .then((r) => setCatalogue(catalogueOf(r as never)))
      .catch(() => undefined);
    return () => c.abort();
  }, [full, address.scope]);
  const load = useCallback(
    (cursor?: string) => {
      const n = ++asked.current;
      const { from, to } = presetRange(address.range);
      const p = new URLSearchParams({ from, to, limit: "50" });
      if (address.q) p.set("q", address.q);
      if (cursor) p.set("cursor", cursor);
      else p.set("totals", "true");
      if (content && sessions) p.set("content", "true");
      setLoading(true);
      setError("");
      api<ListPage<SessionRow | UserRow>>(
        `/${sessions ? "sessions" : "end-users"}?${p}`,
      )
        .then((r) => {
          if (n !== asked.current) return;
          setRows((old) => (cursor ? [...old, ...r.data] : r.data));
          setPage((old) => (cursor && old ? { ...r, totals: old.totals } : r));
        })
        .catch((e: Error) => n === asked.current && setError(e.message))
        .finally(() => n === asked.current && setLoading(false));
    },
    [address.q, address.range, sessions, content],
  );
  useEffect(() => load(), [load]);
  useEffect(() => {
    if (sessions)
      onOrder(
        (rows as SessionRow[]).map((r) => ({
          id: r.session_id,
          team: r.team_id,
          org: r.organization_id ?? "",
        })),
      );
  }, [rows, sessions, onOrder]);
  const evaluators = page?.session_evaluators ?? [];
  const valuation = page?.valuation_shown ?? false;
  const open = (id: string, team: string, org = "") =>
    update({ open: id, team, org });
  return (
    <div className="traces-page sessions-page">
      <TracesHeading />
      <div className="traces-head" data-records-filter>
        <ScopeTabs config={config} scope={address.scope} />
        <div className="traces-range">
          <select
            aria-label="Time range"
            value={address.range}
            onChange={(e) => update({ range: e.target.value })}
          >
            {rangePresets.map((p) => (
              <option key={p.id} value={p.id}>
                {p.label}
              </option>
            ))}
          </select>
          {sessions && can(config, "content_sent:read") && (
            <label className="sessions-content-toggle">
              <input
                type="checkbox"
                checked={content}
                onChange={(e) => setContent(e.target.checked)}
              />{" "}
              First input
            </label>
          )}
        </div>
      </div>
      <QueryBar
        scope={address.scope}
        value={address.q}
        onRun={(q) => update({ q })}
        catalogue={catalogue}
        full={full}
        csrf={csrf}
        placeholder={
          sessions
            ? "session.traces>=3 session.failed_evaluations>=1"
            : "user.sessions>=2 cost>0.01"
        }
      />
      {error && (
        <p className="error-banner" role="alert">
          {error}
        </p>
      )}
      <div className="traces-table-wrap">
        <div
          className="traces-table sessions-table"
          data-records
          role="table"
          aria-label={sessions ? "Sessions" : "Users"}
        >
          {sessions ? (
            <div className="traces-tr traces-th" role="row">
              <span role="columnheader">Last active</span>
              <span role="columnheader">Session</span>
              {page?.content_shown && (
                <span role="columnheader">First input</span>
              )}
              <span role="columnheader">Traces</span>
              <span role="columnheader">Duration</span>
              {valuation && <span role="columnheader">Cost</span>}
              <span role="columnheader">Tokens</span>
              <span role="columnheader">End user</span>
              <span role="columnheader">Agents</span>
              <span role="columnheader">Evaluations</span>
              {evaluators.map((n) => (
                <span key={n} role="columnheader">
                  {n}
                </span>
              ))}
            </div>
          ) : (
            <div className="traces-tr traces-th" role="row">
              <span role="columnheader">Last seen</span>
              <span role="columnheader">End user</span>
              <span role="columnheader">Team</span>
              <span role="columnheader">Sessions</span>
              <span role="columnheader">Traces</span>
              <span role="columnheader">Errors</span>
              {valuation && <span role="columnheader">Cost</span>}
              <span role="columnheader">Tokens</span>
              <span role="columnheader">Evaluations</span>
              <span role="columnheader">First seen</span>
            </div>
          )}
          {sessions
            ? (rows as SessionRow[]).map((r) => (
                <div
                  key={`${r.team_id}:${r.organization_id ?? ""}:${r.session_id}`}
                  className={`traces-tr${r.evaluations && r.evaluations.failed > 0 ? " is-error" : ""}`}
                  role="row"
                  tabIndex={0}
                  onClick={() =>
                    open(r.session_id, r.team_id, r.organization_id)
                  }
                  onKeyDown={(e) =>
                    e.key === "Enter" &&
                    open(r.session_id, r.team_id, r.organization_id)
                  }
                >
                  <span
                    className="traces-td-time"
                    role="cell"
                    title={utcTitle(r.last_at)}
                  >
                    {localTime(r.last_at)}
                  </span>
                  <span className="sessions-td-id" role="cell">
                    <Identifier value={r.session_id} max={24} />
                    {r.parent_session_id && (
                      <span className="traces-sub">
                        child of {r.parent_session_id}
                      </span>
                    )}
                  </span>
                  {page?.content_shown && (
                    <span className="sessions-td-content" role="cell">
                      {r.content?.state === "shown"
                        ? r.content.input || "—"
                        : r.content?.state === "withheld"
                          ? "Withheld"
                          : "Not captured"}
                    </span>
                  )}
                  <span role="cell" data-label="Traces">
                    {r.traces} traces · {r.requests} requests
                  </span>
                  <span role="cell" data-label="Duration">
                    {formatMicros(r.duration_us)}
                  </span>
                  {valuation && (
                    <span role="cell" title={costTitle(r.cost_state)}>
                      {cost(r.cost_state, r.cost_usd)}
                    </span>
                  )}
                  <span role="cell">{formatTokens(r.tokens)} tokens</span>
                  <span role="cell">{r.end_user || "—"}</span>
                  <span role="cell">{r.agents.join(", ") || "—"}</span>
                  <span role="cell">
                    <BadgeChip badge={r.evaluations} />
                  </span>
                  {evaluators.map((n) => {
                    const sc = r.scores?.find((x) => x.name === n);
                    return (
                      <span key={n} role="cell" data-label={n}>
                        {sc
                          ? sc.mean !== undefined
                            ? `${n} Ø ${sc.mean.toFixed(2)}`
                            : `${n} ${sc.count - sc.failed}/${sc.count}`
                          : ""}
                      </span>
                    );
                  })}
                </div>
              ))
            : (rows as UserRow[]).map((r) => (
                <div
                  key={r.team_id + ":" + r.end_user}
                  className="traces-tr"
                  role="row"
                  tabIndex={0}
                  onClick={() => open(r.end_user, r.team_id)}
                  onKeyDown={(e) =>
                    e.key === "Enter" && open(r.end_user, r.team_id)
                  }
                >
                  <span
                    className="traces-td-time"
                    role="cell"
                    title={utcTitle(r.last_at)}
                  >
                    {localTime(r.last_at)}
                  </span>
                  <span className="sessions-td-id" role="cell">
                    <Identifier value={r.end_user} max={24} />
                    <span className="traces-sub">client-declared</span>
                  </span>
                  <span role="cell">{r.team_id}</span>
                  <span role="cell">{r.sessions} sessions</span>
                  <span role="cell">{r.traces} traces</span>
                  <span role="cell">{r.errors} in error</span>
                  {valuation && (
                    <span role="cell" title={costTitle(r.cost_state)}>
                      {cost(r.cost_state, r.cost_usd)}
                    </span>
                  )}
                  <span role="cell">{formatTokens(r.tokens)} tokens</span>
                  <span role="cell">
                    <BadgeChip badge={r.evaluations} />
                  </span>
                  <span role="cell" title={utcTitle(r.first_at)}>
                    since {localTime(r.first_at)}
                  </span>
                </div>
              ))}
        </div>
      </div>
      {!loading && rows.length === 0 && !error && (
        <p className="sessions-empty">
          No {sessions ? "session" : "end user"} in this time range
          {address.q ? " matches the query" : ""}.
        </p>
      )}
      <div className="sessions-foot">
        {page?.totals && (
          <span>
            {rows.length} of {page.totals.rows}{" "}
            {sessions ? "sessions" : "end users"} · {page.totals.traces} traces
            {valuation && page.totals.cost_state
              ? ` · ${cost(page.totals.cost_state, page.totals.cost_usd)}`
              : ""}
          </span>
        )}
        {page?.has_more && (
          <button
            type="button"
            className="identity-button"
            disabled={loading}
            onClick={() => load(page.next_cursor)}
          >
            Load more
          </button>
        )}
      </div>
      <details className="feature-group">
        <summary>About these records</summary>
        {sessions && (
          <p className="sessions-note">
            A session is the traces that carried the same{" "}
            <code>X-Gateway-Session-Id</code> in one team. Evaluation and
            experiment calls never carry it, so they are not in these sessions.
          </p>
        )}
        {!sessions && (
          <p className="sessions-note">
            End users are what the client declared in{" "}
            <code>X-Gateway-End-User</code>; the gateway does not authenticate
            them.
          </p>
        )}
      </details>
    </div>
  );
}

type Overview = {
  session_id: string;
  sessions: SessionRow[];
  children: SessionRow[];
  valuation_shown: boolean;
  evaluations_shown: boolean;
  evaluations: {
    id: string;
    name: string;
    assessment?: string;
    status?: string;
    value?: number;
    string_value?: string;
    data_type?: string;
    source: string;
    reasoning?: string;
    reasoning_state?: string;
    judge_trace_id?: string;
    created_at: string;
  }[];
  trace_evaluations: Badge;
};

type Turn = {
  trace_id: string;
  team_id: string;
  root_request_id?: string;
  root_name?: string;
  first_at: string;
  duration_us: number;
  llm_calls: number;
  tool_calls: number;
  errors: number;
  models: string[];
  cost_state?: string;
  cost_usd?: string;
  input_tokens?: number;
  output_tokens?: number;
  evaluations?: Badge;
  content?: Content;
  // The server says whether this session may record a result on the
  // turn's team (thumbs); without it the turn shows its state only.
  can_annotate?: boolean;
};

type MyThumb = {
  id: string;
  trace_id?: string;
  assessment?: string;
  comment?: string;
};

type TranscriptPage = {
  turns: Turn[];
  traces: number;
  has_more: boolean;
  next_cursor?: string;
  content_shown: boolean;
  valuation_shown: boolean;
};

function SessionDetail({
  config,
  csrf,
  id,
  team,
  org,
  order,
  onBack,
  onOpen,
}: {
  config: Config;
  csrf: string;
  id: string;
  team: string;
  org: string;
  order: SessionKey[];
  onBack: () => void;
  onOpen: (id: string, team: string, org?: string) => void;
}) {
  const [view, setView] = useState<Overview | null>(null);
  const [turns, setTurns] = useState<Turn[]>([]);
  const [transcript, setTranscript] = useState<TranscriptPage | null>(null);
  const [error, setError] = useState("");
  const [dialog, setDialog] = useState<"queue" | "evaluate" | "">("");
  const [notice, setNotice] = useState("");
  const teamQ = (() => {
    const p = new URLSearchParams();
    if (team) p.set("team", team);
    if (org) p.set("organization", org);
    const q = p.toString();
    return q ? `?${q}` : "";
  })();
  useEffect(() => {
    let live = true;
    setView(null);
    setTurns([]);
    setTranscript(null);
    setError("");
    api<Overview>(`/sessions/${encodeURIComponent(id)}/overview${teamQ}`)
      .then((r) => live && setView(r))
      .catch((e: Error) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [id, teamQ]);
  const row = view?.sessions[0];
  // The session on screen: a transcript that answers after Previous or
  // Next moved on is dropped.
  const shown = useRef("");
  shown.current = `${id}\u0000${row?.team_id ?? ""}`;
  const loadTurns = useCallback(
    (cursor?: string) => {
      if (!row) return;
      const asked = `${id}\u0000${row.team_id}`;
      const p = new URLSearchParams({
        team: row.team_id,
        organization: row.organization_id ?? "",
        limit: "20",
      });
      if (cursor) p.set("cursor", cursor);
      api<TranscriptPage>(`/sessions/${encodeURIComponent(id)}/transcript?${p}`)
        .then((r) => {
          if (shown.current !== asked) return;
          setTranscript(r);
          setTurns((old) => (cursor ? [...r.turns, ...old] : r.turns));
        })
        .catch((e: Error) => shown.current === asked && setError(e.message));
    },
    [id, row],
  );
  useEffect(() => {
    if (row) loadTurns();
  }, [row, loadTurns]);
  // This reviewer's thumbs on the session's turns, so a vote shows after a
  // reload and the other thumb changes it instead of adding a second one.
  const [mine, setMine] = useState<Record<string, TurnVote>>({});
  const loadMine = useCallback(() => {
    if (
      !row ||
      !featureAvailable(config, "evaluation_results") ||
      !can(config, "evals:read")
    )
      return;
    const p = new URLSearchParams({
      session_id: id,
      team_id: row.team_id,
      source: "human",
      name: turnFeedbackName,
      mine: "true",
      limit: "200",
    });
    api<{ data: MyThumb[] }>(`/evaluations?${p}`)
      .then((r) => {
        const out: Record<string, TurnVote> = {};
        // Newest first: the first one of a trace is the current vote.
        for (const v of r.data ?? [])
          if (v.trace_id && !out[v.trace_id])
            out[v.trace_id] = {
              id: v.id,
              up: v.assessment === "pass",
              comment: v.comment ?? "",
            };
        setMine(out);
      })
      .catch(() => setMine({}));
  }, [id, row, config]);
  useEffect(() => loadMine(), [loadMine]);
  const at = order.findIndex(
    (o) => o.id === id && (!team || o.team === team) && (!org || o.org === org),
  );
  const prev = at > 0 ? order[at - 1] : undefined;
  const next = at >= 0 && at < order.length - 1 ? order[at + 1] : undefined;
  // j and k step through the listed sessions from anywhere on the page, as
  // the trace list and the references' thread views do; never while typing
  // or while a dialog is open.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement | null;
      if (
        t &&
        (["INPUT", "TEXTAREA", "SELECT"].includes(t.tagName) ||
          t.isContentEditable)
      )
        return;
      if (e.metaKey || e.ctrlKey || e.altKey || e.defaultPrevented) return;
      // A held key steps once, not once per auto-repeat.
      if (e.repeat) return;
      if (document.querySelector("dialog[open], [role=dialog]")) return;
      const to = e.key === "j" ? next : e.key === "k" ? prev : undefined;
      if (!to) return;
      // One step per key press, however many listeners see it.
      e.preventDefault();
      onOpen(to.id, to.team, to.org);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [prev, next, onOpen]);
  const reviewV2 = featureAvailable(config, "review_multi_annotator");
  const canEvaluate =
    featureAvailable(config, "evaluators") && can(config, "evals:manage");
  const canQueue = reviewV2 && can(config, "evals:read");
  // Thumbs on a turn are a reviewer's results (evaluation_results,
  // evals:manage), like any other result recorded from the console.
  const resultsOn =
    featureAvailable(config, "evaluation_results") && can(config, "evals:read");
  const usersOn = featureAvailable(config, "end_user_pages");
  return (
    <div className="traces-page sessions-page session-detail">
      <div className="session-detail-head">
        <button type="button" className="identity-button" onClick={onBack}>
          ← Sessions
        </button>
        <h2 className="session-title">
          Session <Identifier value={id} max={40} />
        </h2>
        <span className="session-nav">
          <button
            type="button"
            className="identity-button"
            aria-label="Previous session"
            title="Previous session in the list (k)"
            disabled={!prev}
            onClick={() => prev && onOpen(prev.id, prev.team, prev.org)}
          >
            <ChevronLeft size={14} />
          </button>
          <button
            type="button"
            className="identity-button"
            aria-label="Next session"
            title="Next session in the list (j)"
            disabled={!next}
            onClick={() => next && onOpen(next.id, next.team, next.org)}
          >
            <ChevronRight size={14} />
          </button>
        </span>
      </div>
      {error && (
        <p className="error-banner" role="alert">
          {error}
        </p>
      )}
      {notice && <p className="sessions-note">{notice}</p>}
      {view && view.sessions.length > 1 && (
        <p className="sessions-note">
          This session ID is held {view.sessions.length} times (by several
          teams, or by a team under several organizations):{" "}
          {view.sessions.map((s) => (
            <button
              key={`${s.team_id}:${s.organization_id ?? ""}`}
              type="button"
              className="trace-chip-link"
              onClick={() => onOpen(id, s.team_id, s.organization_id)}
            >
              {s.team_id}
              {s.organization_id ? ` (${s.organization_id})` : ""}
            </button>
          ))}
        </p>
      )}
      {row && (
        <>
          <dl className="session-counters">
            <div>
              <dt>Team</dt>
              <dd>{row.team_id}</dd>
            </div>
            <div>
              <dt>Traces</dt>
              <dd>
                {row.traces} ({row.requests} requests)
              </dd>
            </div>
            <div>
              <dt>Duration</dt>
              <dd
                title={`${utcTitle(row.first_at)} → ${utcTitle(row.last_at)}`}
              >
                {formatMicros(row.duration_us)}
              </dd>
            </div>
            {view?.valuation_shown && (
              <div>
                <dt>Cost</dt>
                <dd title={costTitle(row.cost_state)}>
                  {cost(row.cost_state, row.cost_usd)}
                </dd>
              </div>
            )}
            <div>
              <dt>Tokens</dt>
              <dd>{formatTokens(row.tokens)}</dd>
            </div>
            <div>
              <dt>End user</dt>
              <dd>
                {row.end_user ? (
                  usersOn ? (
                    <a
                      className="trace-chip-link"
                      href={scopeHref("users", {
                        open: row.end_user,
                        team: row.team_id,
                      })}
                    >
                      {row.end_user}
                    </a>
                  ) : (
                    row.end_user
                  )
                ) : (
                  "—"
                )}
              </dd>
            </div>
            <div>
              <dt>Agents</dt>
              <dd>{row.agents.join(", ") || "—"}</dd>
            </div>
            {row.parent_session_id && (
              <div>
                <dt>Started from</dt>
                <dd>
                  <button
                    type="button"
                    className="trace-chip-link"
                    onClick={() => onOpen(row.parent_session_id!, row.team_id)}
                  >
                    {row.parent_session_id}
                  </button>
                </dd>
              </div>
            )}
            <div>
              <dt>Evaluations of its traces</dt>
              <dd>
                {view?.trace_evaluations
                  ? `${view.trace_evaluations.failed + view.trace_evaluations.errors} failed · ${view.trace_evaluations.passed} passed`
                  : "—"}
              </dd>
            </div>
          </dl>
          <div className="session-actions">
            <a
              className="identity-button"
              href={`#/traces?q=${encodeURIComponent(`session:${quoteValue(id)} team:${quoteValue(row.team_id)}`)}&range=30d`}
            >
              Open its traces
            </a>
            {canQueue && (
              <button
                type="button"
                className="identity-button"
                onClick={() => setDialog("queue")}
              >
                Add to review queue
              </button>
            )}
            {canEvaluate && (
              <button
                type="button"
                className="identity-button"
                onClick={() => setDialog("evaluate")}
              >
                Evaluate
              </button>
            )}
          </div>
          <section className="session-section" aria-label="Session results">
            <h3>Session results</h3>
            {view?.evaluations_shown === false ? (
              <p className="sessions-note">
                Results need evaluation results and evals:read.
              </p>
            ) : view?.evaluations.length ? (
              <ul className="session-results">
                {view.evaluations.map((e) => (
                  <li key={e.id}>
                    <span
                      className={`session-badge ${e.assessment === "fail" || e.status === "error" ? "is-fail" : e.assessment === "pass" ? "is-pass" : ""}`}
                    >
                      {e.name}:{" "}
                      {e.status && e.status !== "ok"
                        ? e.status.toUpperCase()
                        : e.data_type === "boolean" && e.value != null
                          ? // A boolean reads true or false, not 1 or 0.
                            String(e.value !== 0)
                          : (e.value ?? e.string_value ?? e.assessment)}
                    </span>{" "}
                    <span className="traces-sub">
                      {e.source} · {localTime(e.created_at)}
                    </span>
                    {e.reasoning && (
                      <p className="session-reasoning">{e.reasoning}</p>
                    )}
                    {e.judge_trace_id && (
                      <a
                        className="trace-chip-link"
                        href={detailHref({ traceID: e.judge_trace_id })}
                      >
                        Judge trace
                      </a>
                    )}
                  </li>
                ))}
              </ul>
            ) : (
              <p className="sessions-note">
                No result on the session yet. A session evaluator judges it
                after it has been idle for evaluation.session_idle.
              </p>
            )}
          </section>
          {view && view.children.length > 0 && (
            <section className="session-section" aria-label="Child sessions">
              <h3>Child sessions</h3>
              <ul className="session-children">
                {view.children.map((c) => (
                  <li key={c.team_id + c.session_id}>
                    <button
                      type="button"
                      className="trace-chip-link"
                      onClick={() => onOpen(c.session_id, c.team_id)}
                    >
                      {c.session_id}
                    </button>{" "}
                    <span className="traces-sub">
                      {c.traces} traces · {formatMicros(c.duration_us)}
                      {c.agents.length ? ` · ${c.agents.join(", ")}` : ""}
                    </span>
                  </li>
                ))}
              </ul>
            </section>
          )}
          <section className="session-section" aria-label="Transcript">
            <h3>Transcript</h3>
            {transcript?.has_more && (
              <button
                type="button"
                className="identity-button"
                onClick={() => loadTurns(transcript.next_cursor)}
              >
                Load earlier turns
              </button>
            )}
            {transcript && !transcript.content_shown && (
              <p className="sessions-note">
                {transcript.traces} turns, content not shown: reading the
                conversation needs the sent view of this team's captured
                records.
              </p>
            )}
            <ol className="session-turns">
              {turns.map((t, i) => (
                <li key={t.trace_id} className="session-turn">
                  <div className="session-turn-head">
                    <span className="session-turn-n">
                      Turn {i + 1}
                      {transcript ? ` of ${transcript.traces}` : ""}
                    </span>
                    <span className="traces-sub" title={utcTitle(t.first_at)}>
                      {localTime(t.first_at)} · {formatMicros(t.duration_us)} ·{" "}
                      {t.models.join(", ") || "—"} · {t.llm_calls} model calls ·{" "}
                      {t.tool_calls} tool calls
                      {transcript?.valuation_shown
                        ? ` · ${cost(t.cost_state, t.cost_usd)}`
                        : ""}
                      {" · "}
                      {formatTokens(
                        (t.input_tokens ?? 0) + (t.output_tokens ?? 0),
                      )}{" "}
                      tokens
                    </span>
                    <BadgeChip badge={t.evaluations} />
                    {t.errors > 0 && (
                      <span className="session-badge is-fail">
                        {t.errors} errors
                      </span>
                    )}
                    <a
                      className="trace-chip-link"
                      href={detailHref({ traceID: t.trace_id })}
                    >
                      Open trace
                    </a>
                    {t.can_annotate ? (
                      <TurnFeedback
                        key={mine[t.trace_id]?.id ?? "none"}
                        team={t.team_id}
                        traceID={t.trace_id}
                        csrf={csrf}
                        initial={mine[t.trace_id]}
                        onRecorded={() => {
                          loadMine();
                          loadTurns();
                        }}
                      />
                    ) : (
                      resultsOn && <TurnFeedbackState vote={mine[t.trace_id]} />
                    )}
                  </div>
                  {t.content?.state === "shown" ? (
                    <ul className="span-chat session-chat">
                      <li className="span-chat-message span-chat-user session-user">
                        <span className="span-chat-role">User</span>
                        <div className="span-chat-body">
                          <p>{t.content.input || "—"}</p>
                        </div>
                      </li>
                      <li className="span-chat-message span-chat-assistant">
                        <span className="span-chat-role">Assistant</span>
                        <div className="span-chat-body">
                          <p>{t.content.output || "—"}</p>
                        </div>
                      </li>
                    </ul>
                  ) : t.content ? (
                    <p className="span-chat-withheld">
                      {t.content.state === "withheld"
                        ? "Captured; your permissions show its metadata only."
                        : "Content not captured."}
                    </p>
                  ) : null}
                </li>
              ))}
            </ol>
          </section>
          {dialog === "queue" && (
            <BulkDialog
              kind="queue"
              csrf={csrf}
              reviewV2
              rows={[{ team_id: row.team_id, session_id: id }]}
              onClose={(m) => {
                setDialog("");
                if (m) setNotice(m);
              }}
            />
          )}
          {dialog === "evaluate" && (
            <EvaluateDialog
              team={row.team_id}
              csrf={csrf}
              targets={[{ session_id: id }]}
              onClose={() => setDialog("")}
            />
          )}
        </>
      )}
    </div>
  );
}

type UserTab = "traces" | "sessions" | "evaluations";

function UserDetail({
  config,
  id,
  team,
  range,
  onBack,
}: {
  config: Config;
  csrf: string;
  id: string;
  team: string;
  range: string;
  onBack: () => void;
}) {
  const [page, setPage] = useState<ListPage<UserRow> | null>(null);
  const [error, setError] = useState("");
  const [tab, setTab] = useState<UserTab>("traces");
  const [items, setItems] = useState<Record<string, unknown>[] | null>(null);
  const { from, to } = useMemo(() => presetRange(range), [range]);
  const term = `end_user:${quoteValue(id)}${team ? ` team:${quoteValue(team)}` : ""}`;
  useEffect(() => {
    let live = true;
    const p = new URLSearchParams({ from, to });
    if (team) p.set("team", team);
    api<ListPage<UserRow>>(`/end-users/${encodeURIComponent(id)}?${p}`)
      .then((r) => live && setPage(r))
      .catch((e: Error) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [id, team, from, to]);
  useEffect(() => {
    let live = true;
    setItems(null);
    const p = new URLSearchParams({ from, to, limit: "20" });
    let path = "";
    if (tab === "traces") {
      p.set("q", term);
      p.set("fields", "core,cost,evaluations");
      path = `/traces?${p}`;
    } else if (tab === "sessions") {
      p.set("q", term);
      path = `/sessions?${p}`;
    } else {
      const e = new URLSearchParams({ end_user: id, limit: "20" });
      if (team) e.set("team_id", team);
      path = `/evaluations?${e}`;
    }
    api<{ data: Record<string, unknown>[] }>(path)
      .then((r) => live && setItems(r.data))
      .catch((e: Error) => live && (setItems([]), setError(e.message)));
    return () => {
      live = false;
    };
  }, [tab, id, team, from, to, term]);
  const total = page?.totals;
  const rows = page?.data ?? [];
  const failed = rows.reduce(
    (n, r) =>
      n + (r.evaluations ? r.evaluations.failed + r.evaluations.errors : 0),
    0,
  );
  const sessionsOn = featureAvailable(config, "session_explorer");
  const tabs: UserTab[] = ["traces"];
  if (sessionsOn) tabs.push("sessions");
  if (
    featureAvailable(config, "evaluation_results") &&
    can(config, "evals:read")
  )
    tabs.push("evaluations");
  return (
    <div className="traces-page sessions-page session-detail">
      <div className="session-detail-head">
        <button type="button" className="identity-button" onClick={onBack}>
          ← Users
        </button>
        <h2 className="session-title">
          End user <Identifier value={id} max={40} />
        </h2>
        <span className="traces-sub">client-declared</span>
      </div>
      {error && (
        <p className="error-banner" role="alert">
          {error}
        </p>
      )}
      {page && (
        <dl className="session-counters">
          <div>
            <dt>Teams</dt>
            <dd>{rows.map((r) => r.team_id).join(", ") || "—"}</dd>
          </div>
          <div>
            <dt>Sessions</dt>
            <dd>{rows.reduce((n, r) => n + r.sessions, 0)}</dd>
          </div>
          <div>
            <dt>Traces</dt>
            <dd>{total?.traces ?? 0}</dd>
          </div>
          <div>
            <dt>Requests</dt>
            <dd>{rows.reduce((n, r) => n + r.requests, 0)}</dd>
          </div>
          {page.valuation_shown && (
            <div>
              <dt>Cost</dt>
              <dd title={costTitle(total?.cost_state)}>
                {cost(total?.cost_state, total?.cost_usd)}
              </dd>
            </div>
          )}
          <div>
            <dt>Tokens</dt>
            <dd>{formatTokens(total?.tokens)}</dd>
          </div>
          <div>
            <dt>Failed evaluations</dt>
            <dd>{page.evaluations_shown ? failed : "—"}</dd>
          </div>
          <div>
            <dt>Active</dt>
            <dd>
              {rows.length
                ? `${localTime(rows[rows.length - 1].first_at)} → ${localTime(rows[0].last_at)}`
                : "No trace in this range"}
            </dd>
          </div>
        </dl>
      )}
      <div
        className="traces-lenses"
        role="tablist"
        aria-label="End user tabs"
        onKeyDown={tabKeys}
      >
        {tabs.map((t) => (
          <button
            key={t}
            type="button"
            role="tab"
            aria-selected={tab === t}
            onClick={() => setTab(t)}
          >
            {t[0].toUpperCase() + t.slice(1)}
          </button>
        ))}
        <a
          className="trace-chip-link session-open-all"
          href={
            tab === "sessions"
              ? scopeHref("sessions", { q: term, range })
              : `#/traces?q=${encodeURIComponent(term)}&range=${range}`
          }
        >
          Open in {tab === "sessions" ? "Sessions" : "Traces"}
        </a>
      </div>
      <ul className="session-tab-list" role="tabpanel">
        {items === null && <li className="sessions-note">Loading…</li>}
        {items?.length === 0 && (
          <li className="sessions-note">Nothing here.</li>
        )}
        {items?.map((it, i) => {
          if (tab === "traces") {
            const t = it as unknown as Turn & { root_name?: string };
            return (
              <li key={t.trace_id + i}>
                <a
                  className="trace-chip-link"
                  href={detailHref({ traceID: t.trace_id })}
                >
                  {t.root_name || t.trace_id}
                </a>{" "}
                <span className="traces-sub">
                  {localTime(t.first_at)} · {(t.models || []).join(", ")}
                </span>{" "}
                <BadgeChip badge={t.evaluations} />
              </li>
            );
          }
          if (tab === "sessions") {
            const s = it as unknown as SessionRow;
            return (
              <li key={s.team_id + s.session_id}>
                <a
                  className="trace-chip-link"
                  href={scopeHref("sessions", {
                    open: s.session_id,
                    team: s.team_id,
                  })}
                >
                  {s.session_id}
                </a>{" "}
                <span className="traces-sub">
                  {s.traces} traces · {formatMicros(s.duration_us)}
                </span>{" "}
                <BadgeChip badge={s.evaluations} />
              </li>
            );
          }
          const e = it as {
            id: string;
            name: string;
            assessment?: string;
            status?: string;
            value?: number;
            string_value?: string;
            scope?: string;
            trace_id?: string;
            session_id?: string;
            created_at: string;
          };
          return (
            <li key={e.id}>
              <span
                className={`session-badge ${e.assessment === "fail" || e.status === "error" ? "is-fail" : e.assessment === "pass" ? "is-pass" : ""}`}
              >
                {e.name}:{" "}
                {e.status && e.status !== "ok"
                  ? e.status.toUpperCase()
                  : (e.value ?? e.string_value ?? e.assessment)}
              </span>{" "}
              <span className="traces-sub">
                {e.scope} · {localTime(e.created_at)}
              </span>{" "}
              {e.trace_id && (
                <a
                  className="trace-chip-link"
                  href={detailHref({ traceID: e.trace_id })}
                >
                  Trace
                </a>
              )}
              {e.scope === "session" && e.session_id && (
                <a
                  className="trace-chip-link"
                  href={scopeHref("sessions", { open: e.session_id, team })}
                >
                  Session
                </a>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}
