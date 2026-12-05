import { test } from "node:test";
import assert from "node:assert/strict";
import {
  agentRunsHash,
  basisExplanation,
  basisLabel,
  buildThread,
  classLabel,
  defaultRunFilters,
  formatBytes,
  formatDurationMS,
  openableTrace,
  parseRunHash,
  quietClass,
  recognitionRules,
  readRunFilters,
  ruleFields,
  runFiltersHref,
  runHref,
  runListQuery,
  settingRows,
  sourceWording,
  stepFailed,
  taskCaptureStateWording,
  taskWording,
} from "../src/agentRunModel.ts";

// The Agent runs screen's model, without a browser.

const start = Date.parse("2026-11-25T10:00:00Z");
const at = (ms) => new Date(start + ms).toISOString();
let seq = 0;
const step = (kind, offset, extra = {}) => ({
  kind,
  run_id: "run-main",
  at: at(offset),
  source: "traffic",
  duration_ms: 100,
  status: "ok",
  trace_id: "a".repeat(32),
  span_id: (++seq).toString(16).padStart(16, "0"),
  basis: kind === "tool" ? "reported" : "observed",
  ...extra,
});
const run = (id, extra = {}) => ({
  team_id: "team-a",
  run_id: id,
  key_id: "key-1",
  principal: "dev",
  agent: "coder",
  run_basis: "client",
  first_at: at(0),
  last_at: at(9000),
  model_calls: 1,
  tool_steps: 0,
  turns: 1,
  compactions: 0,
  errors: 0,
  from_traffic: true,
  from_transcript: false,
  children: 0,
  task: { state: "none" },
  ...extra,
});

test("each task state has its own wording, and only a shown task is content", () => {
  assert.deepEqual(
    taskWording({ state: "shown", text: "<b>fix</b> the bug" }),
    {
      text: "<b>fix</b> the bug",
      content: true,
    },
  );
  assert.equal(
    taskWording({ state: "withheld" }).text,
    "Kept; needs content_sent:read",
  );
  assert.equal(
    taskWording({ state: "hash_only" }).text,
    "Not captured (task_capture off or no capture policy)",
  );
  const texts = ["expired", "unreadable", "none"].map(
    (state) => taskWording({ state }).text,
  );
  assert.equal(new Set(texts).size, 3);
  for (const state of [
    "withheld",
    "hash_only",
    "expired",
    "unreadable",
    "none",
  ])
    assert.equal(taskWording({ state }).content, false);
  // A state this build does not know, or no task at all, reads as none.
  assert.equal(
    taskWording(undefined).text,
    taskWording({ state: "none" }).text,
  );
  assert.equal(taskWording({ state: "later" }).content, false);
  // A shown task with no text is empty content, not the word "undefined".
  assert.equal(taskWording({ state: "shown" }).text, "");
});

test("the basis wording prefers the server's sentence", () => {
  assert.equal(basisLabel("derived"), "derived");
  assert.equal(basisLabel("new_basis"), "new_basis");
  assert.equal(basisLabel(undefined), "unknown");
  assert.equal(
    basisExplanation("client", { client: "Server says." }),
    "Server says.",
  );
  // A transcript basis is explained by the sentence of an uploaded step.
  assert.equal(
    basisExplanation("transcript", { uploaded: "From an upload." }),
    "From an upload.",
  );
  // The list has no server sentences: it carries its own.
  for (const b of ["client", "derived", "declared", "transcript", "inferred"])
    assert.ok(basisExplanation(b).length > 10, b);
  assert.equal(basisExplanation("new_basis"), "");
  assert.equal(basisExplanation(undefined), "");
});

test("classes, sources, durations and failures", () => {
  assert.equal(classLabel("compaction"), "Compaction call");
  assert.equal(classLabel("auxiliary"), "Helper call");
  assert.equal(classLabel("main"), "");
  assert.equal(quietClass("compaction"), true);
  assert.equal(quietClass("auxiliary"), true);
  assert.equal(quietClass("subagent"), false);
  assert.equal(quietClass(undefined), false);
  assert.equal(formatDurationMS(0), "0 ms");
  assert.equal(formatDurationMS(950), "950 ms");
  assert.equal(formatDurationMS(1500), "1.50 s");
  assert.equal(formatDurationMS(12345), "12.3 s");
  assert.equal(formatDurationMS(125000), "2 min 5 s");
  assert.equal(formatDurationMS(undefined), "");
  assert.equal(stepFailed(step("model_call", 0)), false);
  assert.equal(stepFailed(step("model_call", 0, { http_status: 502 })), true);
  assert.equal(stepFailed(step("model_call", 0, { status: "error" })), true);
  assert.equal(stepFailed(step("tool", 0, { tool_failed: true })), true);
  assert.equal(sourceWording("yaml"), "YAML");
  assert.equal(sourceWording("default"), "default");
  assert.equal(sourceWording(undefined), "default");
  assert.equal(formatBytes(4194304), "4 MiB");
  assert.equal(formatBytes(2048), "2 KiB");
  assert.equal(formatBytes(1500), "1500 bytes");
  for (const s of [
    "off",
    "ready",
    "content_capture_off",
    "content_key_missing",
  ])
    assert.notEqual(taskCaptureStateWording(s), s);
  assert.equal(taskCaptureStateWording("later"), "later");
});

test("steps group into turns, with tools under the call before them", () => {
  const steps = [
    step("model_call", 0, { turn: 1, turn_start: true, class: "main" }),
    step("tool", 900, { tool: "read_file" }),
    step("tool", 901, { tool: "grep", tool_failed: true }),
    step("model_call", 1000, { turn: 1, class: "main" }),
    step("model_call", 1500, { class: "auxiliary" }),
    step("model_call", 5000, { turn: 2, turn_start: true, class: "main" }),
    step("tool", 5900),
  ];
  const m = buildThread({ run: run("run-main"), branches: [], steps });
  assert.deepEqual(
    m.blocks.map((b) => [b.type, b.number, b.entries.length]),
    [
      ["turn", 1, 3],
      ["turn", 2, 1],
    ],
  );
  const first = m.blocks[0].entries;
  assert.deepEqual(
    first.map((e) => [e.type, e.tools.length]),
    [
      ["call", 2],
      ["call", 0],
      ["call", 0],
    ],
  );
  assert.deepEqual(
    first[0].tools.map((t) => t.tool),
    ["read_file", "grep"],
  );
  // The tool step reported with the second turn's call nests under it.
  assert.equal(m.blocks[1].entries[0].tools.length, 1);
  assert.deepEqual(m.counts, { turns: 2, calls: 4, tools: 3, compactions: 0 });
  assert.deepEqual(m.idleBranches, []);
});

test("steps before the first listed turn stay in an unnumbered block", () => {
  const m = buildThread({
    run: run("run-main"),
    branches: [],
    steps: [
      step("tool", 0),
      step("model_call", 100, { turn: 7 }),
      step("model_call", 900, { turn: 8, turn_start: true }),
    ],
  });
  assert.deepEqual(
    m.blocks.map((b) => b.number),
    [0, 8],
  );
  // A tool with no call before it stands for itself.
  assert.deepEqual(
    m.blocks[0].entries.map((e) => e.type),
    ["tool", "call"],
  );
  assert.equal(m.counts.turns, 1);
  // Without a turn number from the server, turns count from the last one.
  const n = buildThread({
    run: run("run-main"),
    branches: [],
    steps: [
      step("model_call", 0, { turn: 4, turn_start: true }),
      step("model_call", 900, { turn_start: true }),
    ],
  });
  assert.deepEqual(
    n.blocks.map((b) => b.number),
    [4, 5],
  );
});

test("a compaction is a divider: between turns when the next step opens one", () => {
  const steps = [
    step("model_call", 0, { turn: 1, turn_start: true }),
    step("model_call", 400, { class: "compaction" }),
    // The server lists the divider at the instant of the call it precedes.
    step("compaction", 1000),
    step("model_call", 1000, { turn: 2, turn_start: true }),
    step("compaction", 2000),
    step("model_call", 2000, { turn: 2 }),
    step("tool", 2500),
  ];
  const m = buildThread({ run: run("run-main"), branches: [], steps });
  assert.deepEqual(
    m.blocks.map((b) => b.type),
    ["turn", "compaction", "turn"],
  );
  assert.deepEqual(
    m.blocks[2].entries.map((e) => e.type),
    ["call", "compaction", "call"],
  );
  // The tool after the divider belongs to the call after it.
  assert.equal(m.blocks[2].entries[2].tools.length, 1);
  assert.equal(m.blocks[2].entries[0].tools.length, 0);
  assert.equal(m.counts.compactions, 2);
  // A tool that follows a divider with no call after it does not reach
  // back across the divider.
  const cut = buildThread({
    run: run("run-main"),
    branches: [],
    steps: [
      step("model_call", 0, { turn: 1, turn_start: true }),
      step("compaction", 100),
      step("tool", 200),
    ],
  });
  assert.deepEqual(
    cut.blocks[0].entries.map((e) => e.type),
    ["call", "compaction", "tool"],
  );
});

test("a subagent is one branch, placed where its first step happened", () => {
  const branch = run("run-sub", {
    agent_type: "explorer",
    parent_run_id: "run-main",
    parent_basis: "inferred",
    task: { state: "shown", text: "find the callers" },
  });
  const idle = run("run-idle", { parent_run_id: "run-main" });
  const steps = [
    step("model_call", 0, { turn: 1, turn_start: true }),
    step("model_call", 300, { run_id: "run-sub", class: "subagent" }),
    step("tool", 600, { run_id: "run-sub", tool: "grep" }),
    // The main run goes on while the subagent works.
    step("tool", 700, { tool: "spawn_agent" }),
    step("model_call", 800),
    step("model_call", 900, { run_id: "run-sub", class: "subagent" }),
    step("model_call", 2000, { turn: 2, turn_start: true }),
    // A run the answer does not list still shows its steps.
    step("model_call", 2100, { run_id: "run-unlisted" }),
  ];
  const m = buildThread({
    run: run("run-main"),
    branches: [branch, idle],
    steps,
  });
  assert.deepEqual(
    m.blocks[0].entries.map((e) => e.type),
    ["call", "branch", "call"],
  );
  const b = m.blocks[0].entries[1];
  assert.equal(b.runID, "run-sub");
  assert.equal(b.run.agent_type, "explorer");
  assert.equal(b.at, at(300));
  // The branch keeps all its steps, in order, with its own nesting.
  assert.deepEqual(
    b.entries.map((e) => [e.type, e.tools?.length]),
    [
      ["call", 1],
      ["call", 0],
    ],
  );
  // The main run's tool nests under the main call, across the branch.
  assert.deepEqual(
    m.blocks[0].entries[0].tools.map((t) => t.tool),
    ["spawn_agent"],
  );
  const unlisted = m.blocks[1].entries[1];
  assert.equal(unlisted.type, "branch");
  assert.equal(unlisted.run, undefined);
  assert.deepEqual(
    m.idleBranches.map((r) => r.run_id),
    ["run-idle"],
  );
  // A branch whose steps come before any step of the run still has a place.
  const early = buildThread({
    run: run("run-main"),
    branches: [branch],
    steps: [step("model_call", 0, { run_id: "run-sub" })],
  });
  assert.equal(early.blocks[0].number, 0);
  assert.equal(early.blocks[0].entries[0].type, "branch");
});

test("a transcript's turn step opens the turn its first served call starts", () => {
  const steps = [
    step("turn", 0, {
      source: "transcript",
      basis: "uploaded",
      duration_ms: 4000,
    }),
    step("model_call", 10, { turn: 1, turn_start: true }),
    step("transcript_call", 20, { source: "transcript", basis: "uploaded" }),
    step("tool", 30, { source: "transcript", basis: "uploaded", tool: "bash" }),
    step("turn", 5000, { source: "transcript", basis: "uploaded" }),
    step("transcript_call", 5010, { source: "transcript", basis: "uploaded" }),
    step("model_call", 5020, { turn: 2, turn_start: true }),
  ];
  const m = buildThread({ run: run("run-main"), branches: [], steps });
  assert.deepEqual(
    m.blocks.map((b) => [b.number, b.entries.length, b.step?.kind]),
    [
      [1, 2, "turn"],
      // The transcript named the call before the gateway's own record of
      // it: still one turn.
      [2, 2, "turn"],
    ],
  );
  assert.equal(m.blocks[0].entries[1].tools[0].tool, "bash");
  assert.equal(m.counts.turns, 2);
  // A second served call that starts a turn is a new turn.
  const again = buildThread({
    run: run("run-main"),
    branches: [],
    steps: [...steps, step("model_call", 6000, { turn: 3, turn_start: true })],
  });
  assert.deepEqual(
    again.blocks.map((b) => b.number),
    [1, 2, 3],
  );
});

test("steps arrive in time order whatever order the answer lists them in", () => {
  const a = step("model_call", 0, { turn: 1, turn_start: true });
  const b = step("tool", 500);
  const c = step("model_call", 1000);
  const m = buildThread({
    run: run("run-main"),
    branches: [],
    steps: [c, b, a],
  });
  assert.deepEqual(
    m.blocks[0].entries.map((e) => e.step.span_id),
    [a.span_id, c.span_id],
  );
  assert.equal(m.blocks[0].entries[0].tools[0].span_id, b.span_id);
  assert.deepEqual(
    buildThread({ run: run("run-main"), branches: [], steps: [] }),
    {
      blocks: [],
      idleBranches: [],
      counts: { turns: 0, calls: 0, tools: 0, compactions: 0 },
    },
  );
});

test("the list's address round-trips and leaves the defaults out", () => {
  assert.equal(runFiltersHref(defaultRunFilters), "#/agent_runs");
  assert.deepEqual(readRunFilters("#/agent_runs"), defaultRunFilters);
  const f = {
    ...defaultRunFilters,
    range: "7d",
    agent: "coder",
    team: "team a&b",
    key: "key-1",
    run: "sess_",
    scope: "all",
  };
  const href = runFiltersHref(f);
  assert.match(href, /^#\/agent_runs\?range=7d&agent=coder&team=team\+a%26b&/);
  assert.deepEqual(readRunFilters(href), f);
  const custom = {
    ...defaultRunFilters,
    range: "custom",
    from: at(0),
    to: at(1000),
  };
  assert.deepEqual(readRunFilters(runFiltersHref(custom)), custom);
  // A custom range missing one end is not a range.
  assert.equal(readRunFilters(`#/agent_runs?from=${at(0)}`).range, "24h");
  assert.equal(readRunFilters("#/agent_runs?scope=nope").scope, "roots");
  // Another screen's query is not this one's.
  assert.deepEqual(readRunFilters("#/traces?agent=x"), defaultRunFilters);
});

test("the list query carries the range, the filters and the cursor", () => {
  const range = { from: at(0), to: at(1000) };
  const base = new URLSearchParams(runListQuery(defaultRunFilters, range));
  assert.deepEqual(Object.fromEntries(base), {
    from: at(0),
    to: at(1000),
    scope: "roots",
    limit: "50",
  });
  const q = new URLSearchParams(
    runListQuery(
      {
        ...defaultRunFilters,
        agent: "coder",
        team: " team-a ",
        key: "k1",
        run: "ab",
        scope: "all",
      },
      range,
      "cursor-2",
    ),
  );
  assert.deepEqual(Object.fromEntries(q), {
    from: at(0),
    to: at(1000),
    scope: "all",
    limit: "50",
    agent: "coder",
    team: "team-a",
    key: "k1",
    run: "ab",
    cursor: "cursor-2",
  });
});

test("a run's address keeps its team and survives odd IDs", () => {
  assert.equal(
    runHref({ run_id: "sess 1/2?x", team_id: "team&a" }),
    "#/agent_runs/sess%201%2F2%3Fx?team=team%26a",
  );
  assert.deepEqual(
    parseRunHash("#/agent_runs/sess%201%2F2%3Fx?team=team%26a"),
    {
      runID: "sess 1/2?x",
      team: "team&a",
    },
  );
  assert.deepEqual(parseRunHash(runHref({ run_id: "r1" })), {
    runID: "r1",
    team: "",
  });
  assert.equal(parseRunHash("#/agent_runs"), null);
  assert.equal(parseRunHash("#/agent_runs?agent=x"), null);
  assert.equal(parseRunHash("#/agent_runs/%E0%A4%A"), null);
  assert.equal(parseRunHash("#/traces/abc"), null);
  assert.ok(agentRunsHash.test("#/agent_runs"));
  assert.ok(agentRunsHash.test("#/agent_runs?scope=all"));
  assert.ok(agentRunsHash.test("#/agent_runs/r1"));
  assert.ok(!agentRunsHash.test("#/agent_runs_more"));
  assert.ok(!agentRunsHash.test("#/agents"));
});

test("only a 32-hex trace ID links to the Traces screen", () => {
  assert.equal(openableTrace("a".repeat(32)), true);
  assert.equal(openableTrace("A".repeat(32)), false);
  assert.equal(openableTrace("abc"), false);
  assert.equal(openableTrace(undefined), false);
});

test("a rule lists only what it sets, in the order it is applied", () => {
  const fields = ruleFields({
    name: "coder",
    origin: "builtin",
    source: "Client documentation, v1.2",
    user_agent_prefixes: ["coder-cli/"],
    identity_headers: [],
    run_headers: ["x-coder-session"],
    class_header: "x-coder-kind",
    class_values: { sub: "subagent", title: "auxiliary" },
    spawn_tools: ["spawn_agent"],
  });
  assert.deepEqual(
    fields.map((f) => f.label),
    [
      "User-Agent begins with",
      "Run ID headers",
      "Class header",
      "Class values",
      "Tools that start a subagent",
    ],
  );
  assert.deepEqual(fields[3].values, ["sub → subagent", "title → auxiliary"]);
  assert.deepEqual(ruleFields({ name: "bare", origin: "yaml" }), []);
});

test("the settings rows name every YAML key with its value and source", () => {
  const settings = {
    enabled: true,
    transcript_ingest: true,
    builtin_clients: false,
    unknown_client: "user_agent_product",
    derive_run: true,
    task_capture: "full",
    task_capture_chars: 2000,
    task_capture_state: "ready",
    link_window_minutes: 45,
    max_tool_steps: 64,
    retention_days: 90,
    transcript_ingest_limits: { max_request_bytes: 1048576, max_spans: 2500 },
    clients: [
      { name: "house", origin: "yaml", run_headers: ["x-house-session"] },
      { name: "bare", origin: "builtin" },
    ],
    digest_key: "provider_encryption_key",
    sources: { task_capture: "yaml", retention_days: "yaml" },
    restart_required: false,
  };
  const rows = settingRows(settings);
  assert.deepEqual(
    rows.map((r) => [r.name, r.value, r.source]),
    [
      ["builtin_clients", "Off", undefined],
      ["unknown_client", "user_agent_product", undefined],
      ["derive_run", "On", undefined],
      ["task_capture", "full (first 2,000 characters)", "yaml"],
      ["link_window_minutes", "45 min", undefined],
      ["max_tool_steps", "64", undefined],
      ["retention_days", "90 days", "yaml"],
      ["transcript_ingest.max_request_bytes", "1 MiB", undefined],
      ["transcript_ingest.max_spans", "2,500", undefined],
    ],
  );
  assert.ok(rows.every((r) => r.note.length > 10));
  // With task capture off there is no character count to show.
  assert.equal(
    settingRows({ ...settings, task_capture: "off", task_capture_chars: 0 })[3]
      .value,
    "off",
  );
  assert.deepEqual(
    recognitionRules(settings).map((r) => [r.rule.name, r.fields.length]),
    [
      ["house", 1],
      ["bare", 0],
    ],
  );
  assert.deepEqual(recognitionRules({ ...settings, clients: undefined }), []);
});
