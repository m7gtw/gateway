// The Agent runs screen's model (agent_recognition): what the
// API answers, the screen's address, and the pure steps from a run's flat
// step list to the thread the screen draws. No DOM and no fetch, so it is
// tested without a browser.

export type AgentRunTask = {
  state: string;
  text?: string;
  chars?: number;
};

export type AgentRun = {
  team_id: string;
  organization_id?: string;
  run_id: string;
  key_id: string;
  principal: string;
  agent: string;
  agent_type?: string;
  run_basis: string;
  parent_run_id?: string;
  parent_basis?: string;
  continues_run_id?: string;
  first_at: string;
  last_at: string;
  model_calls: number;
  tool_steps: number;
  turns: number;
  compactions: number;
  errors: number;
  from_traffic: boolean;
  from_transcript: boolean;
  first_request_id?: string;
  first_trace_id?: string;
  children: number;
  task: AgentRunTask;
};

export type AgentRunStep = {
  kind: string;
  run_id: string;
  at: string;
  source: string;
  duration_ms: number;
  status: string;
  http_status?: number;
  trace_id: string;
  span_id: string;
  parent_span_id?: string;
  request_id?: string;
  model?: string;
  provider?: string;
  input_tokens?: number;
  output_tokens?: number;
  cost_usd?: string;
  class?: string;
  turn?: number;
  turn_start?: boolean;
  window?: string;
  tool?: string;
  tool_failed?: boolean;
  basis: string;
};

export type AgentRunList = {
  runs: AgentRun[];
  next_cursor: string;
  agents: string[];
  from: string;
  to: string;
  task_capture: string;
  tool_names_shown: boolean;
};

export type AgentRunThread = {
  run: AgentRun;
  parent?: AgentRun;
  branches: AgentRun[];
  continuations: AgentRun[];
  steps: AgentRunStep[];
  steps_truncated: boolean;
  branches_truncated: boolean;
  source: string;
  tool_names_shown: boolean;
  valuation_shown: boolean;
  gaps: { code: string; message: string }[];
  basis: Record<string, string>;
};

// --- wording ---

// taskWording says what the Task cell shows. Only a shown task is the
// caller's content; every other state is the screen's own sentence.
export function taskWording(task: AgentRunTask | undefined): {
  text: string;
  content: boolean;
} {
  switch (task?.state) {
    case "shown":
      return { text: task.text ?? "", content: true };
    case "withheld":
      return { text: "Kept; needs content_sent:read", content: false };
    case "hash_only":
      return {
        text: "Not captured (task_capture off or no capture policy)",
        content: false,
      };
    case "expired":
      return { text: "Expired (past its retention)", content: false };
    case "unreadable":
      return {
        text: "Unreadable (its content key is not configured)",
        content: false,
      };
    default:
      return { text: "No task seen", content: false };
  }
}

const runBasisLabels: Record<string, string> = {
  client: "client",
  derived: "derived",
  declared: "declared",
  transcript: "transcript",
  inferred: "inferred",
};

// The server sends these sentences with a thread; the list has no thread,
// so it carries the same wording for its tooltips.
const basisFallback: Record<string, string> = {
  client: "The client's own ID, read from its request.",
  derived:
    "A keyed digest the gateway computed from what the run keeps sending unchanged.",
  declared: "Declared with X-Gateway-Session-Id.",
  transcript:
    "From a transcript a client plugin uploaded; not checked against the traffic.",
  inferred:
    "A tool call that started a subagent carried the same task as this run began with.",
};

export function basisLabel(basis: string | undefined): string {
  return basis ? (runBasisLabels[basis] ?? basis) : "unknown";
}

// basisExplanation prefers the server's sentence. A transcript basis is
// explained by the sentence of an uploaded step.
export function basisExplanation(
  basis: string | undefined,
  server?: Record<string, string>,
): string {
  if (!basis) return "";
  const key = basis === "transcript" ? "uploaded" : basis;
  return server?.[basis] ?? server?.[key] ?? basisFallback[basis] ?? "";
}

export function classLabel(cls: string | undefined): string {
  switch (cls) {
    case "compaction":
      return "Compaction call";
    case "auxiliary":
      return "Helper call";
    case "subagent":
      return "Subagent call";
    default:
      return "";
  }
}

// A quiet call is one the client made for itself, not for the user's turn.
export function quietClass(cls: string | undefined): boolean {
  return cls === "compaction" || cls === "auxiliary";
}

export function sourceLabel(source: string): string {
  return source === "transcript" ? "transcript" : "traffic";
}

export function formatDurationMS(ms: number | undefined): string {
  if (ms === undefined || ms === null || !Number.isFinite(ms) || ms < 0)
    return "";
  if (ms < 1000) return `${Math.round(ms)} ms`;
  if (ms < 60000) return `${(ms / 1000).toFixed(ms < 10000 ? 2 : 1)} s`;
  const minutes = Math.floor(ms / 60000);
  return `${minutes} min ${Math.round((ms % 60000) / 1000)} s`;
}

export function stepFailed(step: AgentRunStep): boolean {
  return (
    step.status === "error" ||
    (step.http_status ?? 0) >= 400 ||
    step.tool_failed === true
  );
}

// --- the thread ---

export type CallEntry = {
  type: "call";
  step: AgentRunStep;
  tools: AgentRunStep[];
};
export type ToolEntry = { type: "tool"; step: AgentRunStep };
export type CompactionEntry = { type: "compaction"; step: AgentRunStep };
export type FlatEntry = CallEntry | ToolEntry | CompactionEntry;
export type BranchEntry = {
  type: "branch";
  runID: string;
  // The branch's run; absent when a step names a run the answer does not
  // list.
  run?: AgentRun;
  at: string;
  entries: FlatEntry[];
};
export type TurnEntry = FlatEntry | BranchEntry;
export type TurnBlock = {
  type: "turn";
  // 0: steps before the first turn the answer shows (an older turn whose
  // start is not listed).
  number: number;
  // The transcript's own turn step, when one opened the turn.
  step?: AgentRunStep;
  at: string;
  entries: TurnEntry[];
};
export type ThreadBlock = TurnBlock | CompactionEntry;
export type ThreadModel = {
  blocks: ThreadBlock[];
  // Branches the answer lists with no step of their own.
  idleBranches: AgentRun[];
  counts: { turns: number; calls: number; tools: number; compactions: number };
};

const isCall = (s: AgentRunStep) =>
  s.kind === "model_call" || s.kind === "transcript_call";

// A turn opens at a transcript's turn step and at a served model call the
// gateway marked as the start of one.
const opensTurn = (s: AgentRunStep) =>
  s.kind === "turn" || (s.kind === "model_call" && s.turn_start === true);

// place appends one step of a run to a flat list: a tool goes under the
// call before it, anything else stands for itself.
function place(entries: FlatEntry[], step: AgentRunStep) {
  if (isCall(step)) {
    entries.push({ type: "call", step, tools: [] });
    return;
  }
  if (step.kind === "compaction") {
    entries.push({ type: "compaction", step });
    return;
  }
  if (step.kind === "tool") {
    for (let i = entries.length - 1; i >= 0; i--) {
      const e = entries[i];
      if (e.type === "compaction") break;
      if (e.type === "call") {
        e.tools.push(step);
        return;
      }
    }
    entries.push({ type: "tool", step });
  }
  // A turn step inside a branch only delimits; its calls carry the rest.
}

// buildThread turns the flat, time-ordered steps of a run and of its
// branches into turns: each turn holds its model calls with their tool
// steps, the compaction dividers, and each branch as one indented block at
// the moment its first step happened.
export function buildThread(
  thread: Pick<AgentRunThread, "run" | "branches" | "steps">,
): ThreadModel {
  const main = thread.run.run_id;
  const byID = new Map(thread.branches.map((b) => [b.run_id, b]));
  const steps = thread.steps
    .map((step, i) => ({ step, i }))
    .sort(
      (a, b) =>
        Date.parse(a.step.at) - Date.parse(b.step.at) ||
        // The server lists a compaction before the call it precedes.
        a.i - b.i,
    )
    .map((x) => x.step);
  const blocks: ThreadBlock[] = [];
  const branches = new Map<string, BranchEntry>();
  const counts = { turns: 0, calls: 0, tools: 0, compactions: 0 };
  let turn: TurnBlock | null = null;
  let lastNumber = 0;
  const current = (at: string): TurnBlock => {
    if (!turn) {
      turn = { type: "turn", number: 0, at, entries: [] };
      blocks.push(turn);
    }
    return turn;
  };
  // A turn's own entries, without its branches.
  const mainEntries = (t: TurnBlock): FlatEntry[] =>
    t.entries.filter((e): e is FlatEntry => e.type !== "branch");

  steps.forEach((step, index) => {
    if (isCall(step)) counts.calls++;
    else if (step.kind === "tool") counts.tools++;
    else if (step.kind === "compaction") counts.compactions++;

    if (step.run_id !== main) {
      let branch = branches.get(step.run_id);
      if (!branch) {
        branch = {
          type: "branch",
          runID: step.run_id,
          run: byID.get(step.run_id),
          at: step.at,
          entries: [],
        };
        branches.set(step.run_id, branch);
        current(step.at).entries.push(branch);
      }
      place(branch.entries, step);
      return;
    }

    if (opensTurn(step)) {
      // A transcript's turn step and the served call that starts the same
      // turn open one turn, not two.
      const open: TurnBlock | null = turn;
      const sameTurn =
        step.kind === "model_call" &&
        open !== null &&
        open.step !== undefined &&
        mainEntries(open).every(
          (e) => e.type !== "call" || e.step.kind !== "model_call",
        );
      if (sameTurn && open && step.turn && step.turn > 0) {
        // The gateway's turn number wins over the count.
        open.number = step.turn;
        lastNumber = step.turn;
      }
      if (!sameTurn) {
        const number: number =
          step.turn && step.turn > 0 ? step.turn : lastNumber + 1;
        lastNumber = number;
        counts.turns++;
        turn = {
          type: "turn",
          number,
          at: step.at,
          entries: [],
          ...(step.kind === "turn" ? { step } : {}),
        };
        blocks.push(turn);
      }
      if (step.kind === "turn") return;
    }

    if (step.kind === "compaction") {
      // A compaction just before the next turn is drawn between the two.
      const next = steps.slice(index + 1).find((s) => s.run_id === main);
      if (!turn || (next && opensTurn(next))) {
        blocks.push({ type: "compaction", step });
        return;
      }
    }

    const t = current(step.at);
    if (step.kind === "tool") {
      // Nest under the turn's latest call, unless a divider came after it.
      for (let i = t.entries.length - 1; i >= 0; i--) {
        const e = t.entries[i];
        if (e.type === "compaction") break;
        if (e.type === "call") {
          e.tools.push(step);
          return;
        }
      }
      t.entries.push({ type: "tool", step });
      return;
    }
    if (isCall(step)) t.entries.push({ type: "call", step, tools: [] });
    else if (step.kind === "compaction")
      t.entries.push({ type: "compaction", step });
  });

  return {
    blocks,
    idleBranches: thread.branches.filter((b) => !branches.has(b.run_id)),
    counts,
  };
}

// --- the screen's address ---

export type RunScope = "roots" | "all";
export type RunFilters = {
  range: string;
  from: string;
  to: string;
  agent: string;
  team: string;
  key: string;
  run: string;
  scope: RunScope;
};

export const defaultRunFilters: RunFilters = {
  range: "24h",
  from: "",
  to: "",
  agent: "",
  team: "",
  key: "",
  run: "",
  scope: "roots",
};

const listPrefix = "#/agent_runs";
const threadHash = /^#\/agent_runs\/([^?/]+)(?:\?(.*))?$/;

export const agentRunsHash = /^#\/agent_runs(?:[/?]|$)/;

// readRunFilters reads #/agent_runs?range=&agent=&team=&key=&run=&scope=.
export function readRunFilters(hash: string): RunFilters {
  const i = hash.indexOf("?");
  const p = new URLSearchParams(
    hash.startsWith(listPrefix + "?") && i >= 0 ? hash.slice(i + 1) : "",
  );
  const custom = !!p.get("from") && !!p.get("to");
  return {
    range: custom ? "custom" : (p.get("range") ?? "24h"),
    from: custom ? (p.get("from") ?? "") : "",
    to: custom ? (p.get("to") ?? "") : "",
    agent: p.get("agent") ?? "",
    team: p.get("team") ?? "",
    key: p.get("key") ?? "",
    run: p.get("run") ?? "",
    scope: p.get("scope") === "all" ? "all" : "roots",
  };
}

export function runFiltersHref(f: RunFilters): string {
  const p = new URLSearchParams();
  if (f.range === "custom" && f.from && f.to) {
    p.set("from", f.from);
    p.set("to", f.to);
  } else if (f.range !== "24h" && f.range !== "custom") p.set("range", f.range);
  if (f.agent) p.set("agent", f.agent);
  if (f.team) p.set("team", f.team);
  if (f.key) p.set("key", f.key);
  if (f.run) p.set("run", f.run);
  if (f.scope !== "roots") p.set("scope", f.scope);
  const q = p.toString();
  return `${listPrefix}${q ? `?${q}` : ""}`;
}

// runListQuery is the query of GET /agent-runs for the filters, a resolved
// time range and, for a further page, the cursor the last page returned.
export function runListQuery(
  f: RunFilters,
  range: { from: string; to: string },
  cursor = "",
  limit = 50,
): string {
  const p = new URLSearchParams({
    from: range.from,
    to: range.to,
    scope: f.scope,
    limit: String(limit),
  });
  if (f.agent) p.set("agent", f.agent);
  if (f.team.trim()) p.set("team", f.team.trim());
  if (f.key.trim()) p.set("key", f.key.trim());
  if (f.run.trim()) p.set("run", f.run.trim());
  if (cursor) p.set("cursor", cursor);
  return p.toString();
}

export type RunAddress = { runID: string; team: string };

// parseRunHash reads #/agent_runs/<run_id>?team=<team_id>.
export function parseRunHash(hash: string): RunAddress | null {
  const m = threadHash.exec(hash);
  if (!m) return null;
  let runID: string;
  try {
    runID = decodeURIComponent(m[1]);
  } catch {
    return null;
  }
  if (!runID) return null;
  return { runID, team: new URLSearchParams(m[2] ?? "").get("team") ?? "" };
}

export function runHref(run: { run_id: string; team_id?: string }): string {
  const team = run.team_id ? `?team=${encodeURIComponent(run.team_id)}` : "";
  return `${listPrefix}/${encodeURIComponent(run.run_id)}${team}`;
}

// A trace the Traces screen can open: 32 lowercase hex digits.
export function openableTrace(traceID: string | undefined): boolean {
  return /^[0-9a-f]{32}$/.test(traceID ?? "");
}

// --- settings ---

// AgentClientRule is one recognition rule as the settings answer lists it.
export type AgentClientRule = {
  name: string;
  origin: string;
  source?: string;
  user_agent_prefixes?: string[];
  identity_headers?: string[];
  system_prompt_contains?: string[];
  run_headers?: string[];
  run_body_fields?: string[];
  agent_headers?: string[];
  parent_agent_headers?: string[];
  agent_type_headers?: string[];
  parent_run_headers?: string[];
  class_header?: string;
  class_values?: Record<string, string>;
  subagent_system_contains?: string[];
  auxiliary_system_prefixes?: string[];
  context_prefixes?: string[];
  task_wrappers?: string[];
  spawn_tools?: string[];
  spawn_prompt_fields?: string[];
  compaction_request_prefixes?: string[];
  continuation_prefixes?: string[];
};

export type AgentRecognitionSettings = {
  enabled: boolean;
  transcript_ingest: boolean;
  builtin_clients: boolean;
  unknown_client: string;
  derive_run: boolean;
  task_capture: string;
  task_capture_chars: number;
  task_capture_state: string;
  link_window_minutes: number;
  max_tool_steps: number;
  retention_days: number;
  transcript_ingest_limits: { max_request_bytes: number; max_spans: number };
  clients: AgentClientRule[];
  digest_key: string;
  sources: Record<string, string>;
  restart_required: boolean;
};

export function sourceWording(source: string | undefined): string {
  return source === "yaml" ? "YAML" : "default";
}

export function taskCaptureStateWording(state: string): string {
  switch (state) {
    case "off":
      return "Off: a run keeps a keyed hash of its task, never the text.";
    case "ready":
      return "Ready: the text is kept, sealed with the content key, for teams whose content capture policy keeps requests.";
    case "content_capture_off":
      return "Not capturing: the content_capture feature is off.";
    case "content_key_missing":
      return "Not capturing: no content encryption key is configured.";
    default:
      return state;
  }
}

export function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n < 0) return "";
  if (n >= 1048576 && n % 1048576 === 0) return `${n / 1048576} MiB`;
  if (n >= 1024 && n % 1024 === 0) return `${n / 1024} KiB`;
  return `${n} bytes`;
}

// ruleFields lists what a rule reads, in the order the gateway applies it,
// leaving out what the rule does not set.
export function ruleFields(
  rule: AgentClientRule,
): { label: string; values: string[] }[] {
  const classValues = Object.entries(rule.class_values ?? {}).map(
    ([value, cls]) => `${value} → ${cls}`,
  );
  const rows: [string, string[] | undefined][] = [
    ["User-Agent begins with", rule.user_agent_prefixes],
    ["Identity headers", rule.identity_headers],
    ["System prompt contains", rule.system_prompt_contains],
    ["Run ID headers", rule.run_headers],
    ["Run ID body fields", rule.run_body_fields],
    ["Agent headers", rule.agent_headers],
    ["Parent agent headers", rule.parent_agent_headers],
    ["Agent type headers", rule.agent_type_headers],
    ["Parent run headers", rule.parent_run_headers],
    ["Class header", rule.class_header ? [rule.class_header] : undefined],
    ["Class values", classValues],
    ["Subagent system prompt contains", rule.subagent_system_contains],
    ["Helper system prompt begins with", rule.auxiliary_system_prefixes],
    ["Client-added context begins with", rule.context_prefixes],
    ["Task wrapper tags", rule.task_wrappers],
    ["Tools that start a subagent", rule.spawn_tools],
    ["Subagent prompt fields", rule.spawn_prompt_fields],
    ["Compaction request begins with", rule.compaction_request_prefixes],
    ["Continuation begins with", rule.continuation_prefixes],
  ];
  return rows
    .filter(([, values]) => Array.isArray(values) && values.length > 0)
    .map(([label, values]) => ({ label, values: values as string[] }));
}

export const yesNo = (v: boolean) => (v ? "On" : "Off");

export type SettingRow = {
  name: string;
  value: string;
  source?: string;
  note: string;
};

const count = (n: number) => new Intl.NumberFormat("en").format(n);

// settingRows lists the effective agent_recognition block: each YAML key
// with its value, where the value comes from and what it does.
export function settingRows(
  agent_recognition: AgentRecognitionSettings,
): SettingRow[] {
  const sources = agent_recognition.sources ?? {};
  const transcript_ingest = agent_recognition.transcript_ingest_limits;
  return [
    {
      name: "builtin_clients",
      value: yesNo(agent_recognition.builtin_clients),
      source: sources.builtin_clients,
      note: "The rules shipped with the gateway for the common clients.",
    },
    {
      name: "unknown_client",
      value: agent_recognition.unknown_client,
      source: sources.unknown_client,
      note: "What a request no rule matches is called.",
    },
    {
      name: "derive_run",
      value: yesNo(agent_recognition.derive_run),
      source: sources.derive_run,
      note: "Derives a run ID for a recognized client that sent none.",
    },
    {
      name: "task_capture",
      value:
        agent_recognition.task_capture_chars > 0
          ? `${agent_recognition.task_capture} (first ${count(agent_recognition.task_capture_chars)} characters)`
          : agent_recognition.task_capture,
      source: sources.task_capture,
      note: taskCaptureStateWording(agent_recognition.task_capture_state),
    },
    {
      name: "link_window_minutes",
      value: `${count(agent_recognition.link_window_minutes)} min`,
      source: sources.link_window_minutes,
      note: "How far back a subagent or a continued run is looked for.",
    },
    {
      name: "max_tool_steps",
      value: count(agent_recognition.max_tool_steps),
      source: sources.max_tool_steps,
      note: "Tool steps recorded from one request; the rest are counted.",
    },
    {
      name: "retention_days",
      value: `${count(agent_recognition.retention_days)} days`,
      source: sources.retention_days,
      note: "How long a run is listed after its last request.",
    },
    {
      name: "transcript_ingest.max_request_bytes",
      value: transcript_ingest
        ? formatBytes(transcript_ingest.max_request_bytes)
        : "",
      source: sources["transcript_ingest.max_request_bytes"],
      note: "The largest transcript upload accepted.",
    },
    {
      name: "transcript_ingest.max_spans",
      value: transcript_ingest ? count(transcript_ingest.max_spans) : "",
      source: sources["transcript_ingest.max_spans"],
      note: "The most spans one upload may carry.",
    },
  ];
}

// recognitionRules pairs each rule of agent_recognition.clients (and the
// built-in ones after them) with what it reads, in the order tried.
export function recognitionRules(agent_recognition: AgentRecognitionSettings) {
  const clients = agent_recognition.clients ?? [];
  return clients.map((rule) => ({ rule, fields: ruleFields(rule) }));
}
