import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { scrollPageTop } from "./page-scroll.mjs";

// The Agent runs screen. The list of recognized coding-agent
// runs (agent, task by state, owner, counters, badges; filters and cursor
// pages), one run as a thread (turns, tool steps, the compaction divider,
// subagent branches, links to traces and related runs) and the read-only
// recognition settings. Geometry is checked at 1440 and 390 px with an
// overflow probe per container.

const team = fixtures.teams[0].id;
const key = fixtures.keys[0].id;
const start = Date.parse("2026-11-25T10:00:00Z");
const at = (ms) => new Date(start + ms).toISOString();
const TRACE = "c".repeat(32);

const run = (id, extra = {}) => ({
  team_id: team,
  run_id: id,
  key_id: key,
  principal: fixtures.keys[0].principal,
  agent: "coder-cli",
  run_basis: "client",
  first_at: at(0),
  last_at: at(60000),
  model_calls: 2,
  tool_steps: 3,
  turns: 1,
  compactions: 0,
  errors: 0,
  from_traffic: true,
  from_transcript: false,
  first_request_id: `req-${id}`,
  first_trace_id: TRACE,
  children: 0,
  task: { state: "none" },
  ...extra,
});

// The task is the caller's content: markup in it must stay text.
const taskText =
  'Fix the <b>flaky</b> checkout test <img src=x onerror="window.__xss=1"> and explain why it failed';
const mainRun = run("sess-main-0123456789abcdef0123456789abcdef", {
  run_basis: "derived",
  model_calls: 7,
  tool_steps: 4,
  turns: 2,
  compactions: 1,
  errors: 1,
  children: 1,
  from_transcript: true,
  task: { state: "shown", text: taskText, chars: taskText.length },
});
const subRun = run("sess-sub-1", {
  agent_type: "explorer",
  parent_run_id: mainRun.run_id,
  parent_basis: "inferred",
  model_calls: 2,
  tool_steps: 1,
  task: { state: "shown", text: "Find every caller of applyDiscount" },
});
const nextRun = run("sess-next-1", {
  continues_run_id: mainRun.run_id,
  first_at: at(120000),
});
const listRuns = [
  mainRun,
  run("sess-withheld", { agent: "editor-agent", task: { state: "withheld" } }),
  run("sess-hash", { run_basis: "declared", task: { state: "hash_only" } }),
  run("sess-expired", { task: { state: "expired" } }),
  run("sess-unreadable", {
    run_basis: "transcript",
    from_traffic: false,
    from_transcript: true,
    task: { state: "unreadable", chars: 120 },
  }),
  run("sess-none", { task: { state: "none" } }),
];
const moreRuns = [run("sess-older", { task: { state: "hash_only" } })];

let n = 0;
const step = (kind, offset, extra = {}) => ({
  kind,
  run_id: mainRun.run_id,
  at: at(offset),
  source: "traffic",
  duration_ms: kind === "tool" ? 0 : 1200,
  status: "ok",
  trace_id: TRACE,
  span_id: (++n).toString(16).padStart(16, "0"),
  basis: kind === "tool" ? "reported" : "observed",
  ...(kind === "model_call"
    ? {
        http_status: 200,
        request_id: `req-step-${n}`,
        model: "chat-default",
        provider: "openai",
        input_tokens: 1820,
        output_tokens: 240,
        cost_usd: "0.0000042",
        class: "main",
      }
    : {}),
  ...extra,
});
const steps = [
  step("model_call", 0, { turn: 1, turn_start: true }),
  step("tool", 900, { tool: "read_file" }),
  step("tool", 901, { tool: "run_tests", tool_failed: true }),
  step("model_call", 1000, { turn: 1 }),
  step("model_call", 1200, { run_id: subRun.run_id, class: "subagent" }),
  step("tool", 1500, { run_id: subRun.run_id, tool: "grep" }),
  step("model_call", 1600, { run_id: subRun.run_id, class: "subagent" }),
  step("model_call", 2000, { class: "auxiliary", turn: 0 }),
  step("model_call", 2500, { class: "compaction", turn: 0 }),
  step("compaction", 3000, { window: "w2", duration_ms: 0 }),
  step("model_call", 3000, {
    turn: 2,
    turn_start: true,
    window: "w2",
    status: "error",
    http_status: 502,
    model:
      "gpt-model-with-a-very-long-versioned-upstream-identifier-0123456789",
  }),
  step("tool", 3500, {
    source: "transcript",
    basis: "uploaded",
    tool: "bash",
    duration_ms: 800,
  }),
  step("transcript_call", 3600, {
    source: "transcript",
    basis: "uploaded",
    model: "chat-default",
    input_tokens: 900,
    output_tokens: 80,
  }),
];
const basis = {
  observed: "A request the gateway served.",
  reported:
    "A tool step the client's next request reported: the gateway did not see it run, so it has no duration.",
  uploaded:
    "From a transcript a client plugin uploaded; not checked against the traffic.",
  client: "The client's own ID, read from its request.",
  derived:
    "A keyed digest the gateway computed from what the run keeps sending unchanged.",
  declared: "Declared with X-Gateway-Session-Id.",
  inferred:
    "A tool call that started a subagent carried the same task as this run began with.",
};
const gaps = [
  {
    code: "content_not_recorded",
    message:
      "Prompts, answers, tool arguments and tool results are not part of a run; the trace of a model call shows its captured content to readers the capture policy and their role allow.",
  },
  {
    code: "tool_steps_reported",
    message:
      "A tool the client ran itself appears when the client's next request reports its result; a tool whose result was never sent back does not appear.",
  },
  {
    code: "run_derived",
    message:
      "The client sent no run ID: the run is the requests of one key that begin with the same messages, from one beginning request to the next. Two such runs going on at the same time are not told apart.",
  },
];
const withheldGap = {
  code: "tool_names_withheld",
  message:
    "Tool names are shown to readers with content_structure:read of the run's team.",
};

function thread({ toolNames = true } = {}) {
  return {
    run: mainRun,
    branches: [subRun],
    continuations: [nextRun],
    steps: toolNames ? steps : steps.map(({ tool: _tool, ...s }) => s),
    steps_truncated: true,
    branches_truncated: false,
    source: "analytics_store",
    tool_names_shown: toolNames,
    valuation_shown: true,
    gaps: toolNames ? gaps : [...gaps, withheldGap],
    basis,
  };
}
const subThread = {
  run: subRun,
  parent: mainRun,
  branches: [],
  continuations: [],
  steps: steps.filter((s) => s.run_id === subRun.run_id),
  steps_truncated: false,
  branches_truncated: false,
  source: "database",
  tool_names_shown: true,
  valuation_shown: false,
  gaps: gaps.slice(0, 2),
  basis,
};

const settings = {
  enabled: true,
  transcript_ingest: false,
  builtin_clients: true,
  unknown_client: "none",
  derive_run: true,
  task_capture: "preview",
  task_capture_chars: 200,
  task_capture_state: "content_key_missing",
  link_window_minutes: 30,
  max_tool_steps: 32,
  retention_days: 30,
  transcript_ingest_limits: { max_request_bytes: 4194304, max_spans: 1000 },
  clients: [
    {
      name: "house-agent",
      origin: "yaml",
      user_agent_prefixes: ["house-agent/"],
      run_headers: ["x-house-session"],
      source: "Internal client, release 4.2",
    },
    {
      name: "coder-cli",
      origin: "builtin",
      user_agent_prefixes: ["coder-cli/"],
      identity_headers: ["x-coder-app"],
      run_headers: ["x-coder-session-id"],
      run_body_fields: ["metadata.user_id>session_id"],
      class_header: "x-coder-kind",
      class_values: { sub: "subagent", title: "auxiliary" },
      spawn_tools: ["spawn_agent"],
      spawn_prompt_fields: ["prompt"],
      compaction_request_prefixes: [
        "Your task is to create a detailed summary of the conversation so far",
      ],
      source:
        "Client documentation and published source, version 2.1 (request headers and system prompt)",
    },
  ],
  digest_key: "process",
  sources: {
    clients: "yaml",
    builtin_clients: "default",
    unknown_client: "default",
    derive_run: "default",
    task_capture: "yaml",
    link_window_minutes: "default",
    max_tool_steps: "default",
    retention_days: "default",
    "transcript_ingest.max_request_bytes": "default",
    "transcript_ingest.max_spans": "default",
  },
  restart_required: false,
};

async function setup(
  page,
  {
    width,
    flag = true,
    toolNames = true,
    settingsStatus = 200,
    explorer = true,
  } = {},
) {
  await page.setViewportSize({ width, height: 900 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    agent_recognition: flag,
    agent_sessions: true,
    session_tracking: true,
    span_store: true,
    trace_explorer: explorer,
    request_logs: true,
    usage_analytics: true,
  });
  config.permissions = [
    ...new Set([...config.permissions, "logs:read", "config:read"]),
  ];
  const calls = { list: [], threads: [], settings: 0 };
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/agent-runs") {
      const q = url.searchParams;
      calls.list.push(Object.fromEntries(q));
      if (q.get("team") === "team-outside")
        return route.fulfill({
          status: 403,
          json: {
            error: {
              code: "team_forbidden",
              message: "This team is outside the session membership",
            },
          },
        });
      let runs = q.get("cursor") ? moreRuns : listRuns;
      if (q.get("scope") === "all" && !q.get("cursor"))
        runs = [...runs, subRun];
      if (q.get("agent")) runs = runs.filter((r) => r.agent === q.get("agent"));
      if (q.get("run"))
        runs = runs.filter((r) => r.run_id.startsWith(q.get("run")));
      return route.fulfill({
        json: {
          runs,
          next_cursor:
            !q.get("cursor") && !q.get("agent") && !q.get("run")
              ? "cursor-2"
              : "",
          agents: ["coder-cli", "editor-agent"],
          from: q.get("from"),
          to: q.get("to"),
          task_capture: "preview",
          tool_names_shown: toolNames,
        },
      });
    }
    if (path === "/agent-runs/settings") {
      calls.settings++;
      if (settingsStatus !== 200)
        return route.fulfill({
          status: settingsStatus,
          json: { error: { code: "forbidden", message: "Forbidden" } },
        });
      return route.fulfill({ json: settings });
    }
    const one = /^\/agent-runs\/([^/]+)$/.exec(path);
    if (one) {
      const id = decodeURIComponent(one[1]);
      calls.threads.push({ id, team: url.searchParams.get("team") });
      if (id === mainRun.run_id)
        return route.fulfill({ json: thread({ toolNames }) });
      if (id === subRun.run_id) return route.fulfill({ json: subThread });
      return route.fulfill({
        status: 404,
        json: {
          error: { code: "run_not_found", message: "Agent run not found" },
        },
      });
    }
    return route.fulfill({ json: { data: [], items: [] } });
  });
  return calls;
}

// overflow probes the page and each named container for horizontal
// overflow: scrollWidth alone on the document misses a clipped child.
async function overflow(page, selectors) {
  return page.evaluate((list) => {
    const out = {
      page: document.documentElement.scrollWidth - window.innerWidth,
    };
    for (const sel of list) {
      const el = document.querySelector(sel);
      if (!el) {
        out[sel] = "missing";
        continue;
      }
      const r = el.getBoundingClientRect();
      out[sel] = Math.max(
        0,
        Math.round(r.right - window.innerWidth),
        Math.round(-r.left),
      );
    }
    return out;
  }, selectors);
}
function expectNoOverflow(o) {
  for (const [name, value] of Object.entries(o))
    expect(value, `overflow of ${name}`).toBeLessThanOrEqual(1);
}

const menuEntry = (page) =>
  page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Agent runs", exact: true });

test.describe("agent runs: menu and gating", () => {
  test("the flag off hides the screen and names the flag", async ({ page }) => {
    const calls = await setup(page, { width: 1440, flag: false });
    await page.goto("/ui/#/analytics");
    await expect(
      page
        .locator(".sidebar nav")
        .getByRole("button", { name: "Usage", exact: true }),
    ).toBeVisible();
    await expect(menuEntry(page)).toHaveCount(0);
    await page.goto("/ui/#/agent_runs");
    // A flag-gated screen names its flag, never a blank page.
    await expect(
      page.getByText(/Agent runs are turned off.*agent_recognition/),
    ).toBeVisible();
    await expect(page.getByRole("table", { name: "Agent runs" })).toHaveCount(
      0,
    );
    expect(calls.list).toHaveLength(0);
  });

  test("the flag on shows the entry in Agents and opens the list", async ({
    page,
  }) => {
    const calls = await setup(page, { width: 1440 });
    await page.goto("/ui/#/analytics");
    await expect(menuEntry(page)).toBeVisible();
    const group = await menuEntry(page).evaluate((entry) => {
      let sibling = entry.previousElementSibling;
      while (sibling && !sibling.classList.contains("nav-section")) {
        sibling = sibling.previousElementSibling;
      }
      return sibling?.textContent;
    });
    expect(group).toBe("AGENTS");
    await menuEntry(page).click();
    await expect(page).toHaveURL(/#\/agent_runs$/);
    await expect(page.getByRole("table", { name: "Agent runs" })).toBeVisible();
    expect(calls.list).toHaveLength(1);
  });

  test("a session without logs:read does not get the screen", async ({
    page,
  }) => {
    await setup(page, { width: 1440 });
    await page.route("**/api/v1/admin/config*", async (route) => {
      const config = structuredClone(fixtures.config);
      Object.assign(config.features, {
        agent_recognition: true,
        agent_sessions: true,
        session_tracking: true,
        request_logs: true,
        usage_analytics: true,
      });
      config.permissions = config.permissions.filter((p) => p !== "logs:read");
      return route.fulfill({ json: config });
    });
    await page.goto("/ui/#/analytics");
    await expect(
      page
        .locator(".sidebar nav")
        .getByRole("button", { name: "Usage", exact: true }),
    ).toBeVisible();
    await expect(menuEntry(page)).toHaveCount(0);
  });
});

test.describe("agent runs: list", () => {
  for (const width of [1440, 390]) {
    test(`runs, task states, badges and pages at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, { width });
      await page.goto("/ui/#/agent_runs");
      const table = page.getByRole("table", { name: "Agent runs" });
      const rows = table.locator(".agent-runs-row");
      await expect(rows).toHaveCount(6);
      // The first call asks for the default range and the top-level runs.
      expect(calls.list[0].scope).toBe("roots");
      expect(calls.list[0].limit).toBe("50");
      expect(
        Date.parse(calls.list[0].to) - Date.parse(calls.list[0].from),
      ).toBe(86400000);
      expect(calls.list[0].cursor).toBeUndefined();

      // Each task state has its own cell.
      const task = (i) => rows.nth(i).locator(".agent-runs-td-task");
      await expect(task(0)).toHaveText(taskText);
      // The task is content: its markup is text, never elements.
      await expect(task(0).locator("b, img")).toHaveCount(0);
      expect(await page.evaluate(() => window.__xss)).toBeUndefined();
      await expect(task(1)).toHaveText("Kept; needs content_sent:read");
      await expect(task(2)).toHaveText(
        "Not captured (task_capture off or no capture policy)",
      );
      await expect(task(3)).toHaveText("Expired (past its retention)");
      await expect(task(4)).toHaveText(
        "Unreadable (its content key is not configured)",
      );
      await expect(task(5)).toHaveText("No task seen");

      // Badges: run basis, branches, compactions, errors.
      const first = rows.nth(0);
      await expect(first.locator(".agent-run-basis")).toHaveText("derived");
      await expect(first.getByText("1 branch", { exact: true })).toBeVisible();
      await expect(
        first.getByText("1 compaction", { exact: true }),
      ).toBeVisible();
      await expect(first.getByText("1 error", { exact: true })).toBeVisible();
      await expect(first.getByText("transcript uploaded")).toBeVisible();
      await expect(rows.nth(2).locator(".agent-run-basis")).toHaveText(
        "declared",
      );
      await expect(rows.nth(4).locator(".agent-run-basis")).toHaveText(
        "transcript",
      );
      await expect(rows.nth(5).locator(".agent-run-basis")).toHaveText(
        "client",
      );
      // Owner and counters.
      await expect(first.locator(".agent-runs-td-owner")).toContainText(
        fixtures.keys[0].principal,
      );
      await expect(first.locator(".agent-runs-td-activity")).toHaveText(
        /7 model calls\s*4 tool steps\s*2 turns/,
      );
      await expect(page.getByText(/6\+ runs/)).toBeVisible();

      expectNoOverflow(
        await overflow(page, [
          ".agent-runs-page",
          ".agent-runs-page .page-heading",
          ".agent-runs-filters",
          ".agent-runs-table-wrap",
        ]),
      );
      if (width === 390) {
        // Cards: every row fits the viewport, nothing scrolls sideways.
        const boxes = await rows.evaluateAll((els) =>
          els.map((el) => {
            const r = el.getBoundingClientRect();
            return [r.left, r.right, el.scrollWidth - el.clientWidth];
          }),
        );
        for (const [left, right, inner] of boxes) {
          expect(left).toBeGreaterThanOrEqual(0);
          expect(right).toBeLessThanOrEqual(391);
          expect(inner).toBeLessThanOrEqual(1);
        }
        // Touch targets: the filter controls and the open link.
        for (const sel of [
          ".agent-runs-filters select",
          ".agent-runs-filters input",
          ".agent-runs-filter-actions .identity-button",
        ]) {
          const h = await page
            .locator(sel)
            .first()
            .evaluate((el) => el.getBoundingClientRect().height);
          expect(h, sel).toBeGreaterThanOrEqual(40);
        }
      }
      await scrollPageTop(page);
      await page.screenshot({
        path: `test-results/agent-runs-list-${width}.png`,
        fullPage: true,
      });

      // The next page is asked with the cursor and the same question.
      await page.getByRole("button", { name: "Load more" }).click();
      await expect(rows).toHaveCount(7);
      const more = calls.list.at(-1);
      expect(more.cursor).toBe("cursor-2");
      expect(more.from).toBe(calls.list[0].from);
      expect(more.to).toBe(calls.list[0].to);
      expect(more.scope).toBe("roots");
      await expect(page.getByRole("button", { name: "Load more" })).toHaveCount(
        0,
      );
      await expect(page.getByText(/^7 runs/)).toBeVisible();
      expectNoOverflow(await overflow(page, [".agent-runs-table-wrap"]));
    });
  }

  test("filters send the right query and stay in the address", async ({
    page,
  }) => {
    const calls = await setup(page, { width: 1440 });
    await page.goto("/ui/#/agent_runs");
    const rows = page
      .getByRole("table", { name: "Agent runs" })
      .locator(".agent-runs-row");
    await expect(rows).toHaveCount(6);

    // The agents of the range fill the select; choosing one asks at once.
    const agent = page.getByRole("combobox", { name: "Agent" });
    await expect(agent.locator("option")).toHaveText([
      "Any agent",
      "coder-cli",
      "editor-agent",
    ]);
    await agent.selectOption("editor-agent");
    await expect(rows).toHaveCount(1);
    expect(calls.list.at(-1).agent).toBe("editor-agent");
    await expect(page).toHaveURL(/agent=editor-agent/);
    await agent.selectOption("");
    await expect(rows).toHaveCount(6);
    expect(calls.list.at(-1).agent).toBeUndefined();

    // Team, key and run ID prefix are sent on Apply, trimmed.
    const before = calls.list.length;
    await page.getByRole("textbox", { name: "Team ID" }).fill(` ${team} `);
    await page.getByRole("textbox", { name: "Key ID" }).fill(key);
    await page.getByRole("textbox", { name: "Run ID prefix" }).fill("sess-w");
    expect(calls.list.length).toBe(before);
    await page.getByRole("button", { name: "Apply" }).click();
    await expect(rows).toHaveCount(1);
    const q = calls.list.at(-1);
    expect(q.team).toBe(team);
    expect(q.key).toBe(key);
    expect(q.run).toBe("sess-w");
    expect(q.scope).toBe("roots");
    await expect(page).toHaveURL(/run=sess-w/);

    // Nothing matches: the filters are named as the reason.
    await page.getByRole("textbox", { name: "Run ID prefix" }).fill("zzz");
    await page.getByRole("textbox", { name: "Run ID prefix" }).press("Enter");
    await expect(page.getByText("No runs match these filters.")).toBeVisible();
    await page.getByRole("button", { name: "Clear filters" }).click();
    await expect(rows).toHaveCount(6);
    const cleared = calls.list.at(-1);
    expect(cleared.team).toBeUndefined();
    expect(cleared.key).toBeUndefined();
    expect(cleared.run).toBeUndefined();
    await expect(page.getByRole("textbox", { name: "Team ID" })).toHaveValue(
      "",
    );

    // Roots or all, by keyboard as a tablist.
    const all = page.getByRole("tab", { name: "All runs" });
    await page.getByRole("tab", { name: "Top-level runs" }).focus();
    await page.keyboard.press("ArrowRight");
    await expect(all).toHaveAttribute("aria-selected", "true");
    await expect(rows).toHaveCount(7);
    expect(calls.list.at(-1).scope).toBe("all");
    await expect(page).toHaveURL(/scope=all/);
    await expect(rows.nth(6).locator(".agent-runs-type")).toHaveText(
      "explorer",
    );

    // The time range.
    await page.getByRole("combobox", { name: "Time range" }).selectOption("7d");
    await expect
      .poll(() => {
        const last = calls.list.at(-1);
        return Date.parse(last.to) - Date.parse(last.from);
      })
      .toBe(7 * 86400000);
    await expect(page).toHaveURL(/range=7d/);

    // A filtered address opens filtered.
    await page.goto("/ui/#/analytics");
    await page.goto("/ui/#/agent_runs?agent=editor-agent&scope=all");
    await expect(rows).toHaveCount(1);
    expect(calls.list.at(-1).agent).toBe("editor-agent");
    expect(calls.list.at(-1).scope).toBe("all");
    await expect(agent).toHaveValue("editor-agent");

    // A team outside the membership: the server's sentence, no rows.
    await page.getByRole("textbox", { name: "Team ID" }).fill("team-outside");
    await page.getByRole("button", { name: "Apply" }).click();
    await expect(page.getByRole("alert")).toHaveText(
      "This team is outside the session membership",
    );
    await expect(rows).toHaveCount(0);
  });
});

test.describe("agent runs: one run", () => {
  for (const width of [1440, 390]) {
    test(`turns, tools, the compaction divider and a branch at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, { width });
      await page.goto("/ui/#/agent_runs");
      await page
        .getByRole("link", { name: `Open run ${mainRun.run_id} of coder-cli` })
        .click();
      const view = page.getByRole("region", { name: "Agent run" });
      await expect(view.getByRole("heading", { level: 2 })).toHaveText(
        "coder-cli",
      );
      expect(calls.threads[0]).toEqual({ id: mainRun.run_id, team });
      await expect(page).toHaveURL(
        new RegExp(`#/agent_runs/${mainRun.run_id}\\?team=${team}$`),
      );

      // Header: the run ID can be copied, the basis is explained, the
      // owner and counters are listed, the task is text.
      await expect(
        view.getByRole("button", { name: `Copy ${mainRun.run_id}` }),
      ).toBeVisible();
      await expect(view.locator(".agent-run-basis-line")).toContainText(
        "run ID: derived",
      );
      await expect(view.locator(".agent-run-basis-line")).toContainText(
        basis.derived,
      );
      const facts = view.getByRole("definition");
      await expect(facts.filter({ hasText: /^7$/ })).toHaveCount(1);
      await expect(view.locator(".agent-run-facts")).toContainText(
        fixtures.keys[0].principal,
      );
      await expect(view.locator(".agent-run-task-block")).toContainText(
        taskText,
      );
      await expect(view.locator(".agent-run-task-block b, img")).toHaveCount(0);

      // Two turns, with the divider between them.
      const blocks = view.locator(".agent-thread > li");
      await expect(blocks).toHaveCount(3);
      await expect(blocks.nth(0)).toHaveAttribute("aria-label", "Turn 1");
      await expect(blocks.nth(1)).toHaveAttribute("data-kind", "compaction");
      await expect(blocks.nth(1)).toContainText("Context compacted here");
      await expect(blocks.nth(2)).toHaveAttribute("aria-label", "Turn 2");
      await expect(view.locator(".agent-compaction")).toHaveCount(1);

      // Turn 1: a call with its two reported tool steps, a second call,
      // the branch, then the client's own helper and compaction calls.
      const turn1 = blocks.nth(0);
      const entries = turn1.locator(":scope > .agent-entries > li");
      await expect(entries).toHaveCount(5);
      const call = entries.nth(0);
      await expect(call).toContainText("Model call");
      await expect(call).toContainText("chat-default");
      await expect(call).toContainText("1,820 in · 240 out");
      await expect(call).toContainText("1.20 s");
      await expect(call).toContainText("HTTP 200");
      await expect(call.locator(".agent-step-source").first()).toHaveText(
        "traffic",
      );
      // Cost shows because the reader sees valuation.
      await expect(call).toContainText("$0.0000042");
      const tools = call.locator(".agent-tool");
      await expect(tools).toHaveCount(2);
      await expect(tools.nth(0).locator(".agent-tool-name")).toHaveText(
        "read_file",
      );
      await expect(tools.nth(0)).toContainText("reported by the client");
      await expect(tools.nth(1).locator(".agent-tool-name")).toHaveText(
        "run_tests",
      );
      await expect(tools.nth(1)).toContainText("failed");
      // The model call links to its trace in the Traces screen.
      await expect(
        call.getByRole("link", { name: "Open trace" }),
      ).toHaveAttribute("href", `#/traces/${TRACE}?span=${steps[0].span_id}`);

      // The branch: agent type, task, how it was linked, its own steps.
      const branch = entries.nth(2);
      await expect(branch).toHaveAttribute("data-kind", "branch");
      await expect(branch).toContainText("Subagent: explorer");
      await expect(branch).toContainText("Find every caller of applyDiscount");
      await expect(branch.locator(".agent-run-basis")).toHaveText(
        "link: inferred",
      );
      await expect(branch.locator(".agent-call")).toHaveCount(2);
      await expect(branch.locator(".agent-tool-name")).toHaveText("grep");
      // Indented under the thread.
      const indent = await branch.evaluate(
        (el) =>
          el.getBoundingClientRect().left -
          el.previousElementSibling.getBoundingClientRect().left,
      );
      expect(indent).toBeGreaterThanOrEqual(4);

      // The client's own calls are quieter and labelled.
      await expect(entries.nth(3)).toHaveClass(/is-quiet/);
      await expect(entries.nth(3)).toContainText("Helper call");
      await expect(entries.nth(4)).toHaveClass(/is-quiet/);
      await expect(entries.nth(4)).toContainText("Compaction call");
      await expect(entries.nth(0)).not.toHaveClass(/is-quiet/);

      // Turn 2: the failed call, with the transcript's steps marked.
      const turn2 = blocks.nth(2);
      const failed = turn2.locator(".agent-call").first();
      await expect(failed).toHaveClass(/is-error/);
      await expect(failed).toContainText("HTTP 502");
      const uploaded = failed.locator(".agent-tool");
      await expect(uploaded.locator(".agent-tool-name")).toHaveText("bash");
      await expect(uploaded.locator(".agent-step-source")).toHaveText(
        "transcript",
      );
      await expect(uploaded).not.toContainText("reported by the client");
      await expect(turn2).toContainText("Model call (transcript)");

      // Notices, related runs and what the thread does not show.
      await expect(
        view.getByText("Only the latest steps of this run are listed."),
      ).toBeVisible();
      await expect(view.getByText("analytics store")).toBeVisible();
      const related = view.getByRole("list", { name: "Related runs" });
      await expect(related).toContainText("Continued by");
      await expect(
        related.getByRole("link", { name: `run ${nextRun.run_id}` }),
      ).toHaveAttribute("href", `#/agent_runs/${nextRun.run_id}?team=${team}`);
      const gapList = view.locator(".agent-gaps");
      await expect(gapList.locator("summary")).toHaveText(
        "What this thread does not show",
      );
      await gapList.locator("summary").click();
      await expect(gapList.getByRole("listitem")).toHaveCount(3);
      await expect(gapList).toContainText("The client sent no run ID");

      expectNoOverflow(
        await overflow(page, [
          ".agent-run-thread",
          ".agent-run-head",
          ".agent-run-facts",
          ".agent-thread",
          ".agent-branch",
          ".agent-compaction",
          ".agent-gaps",
        ]),
      );
      // No step line is wider than the thread, whatever its model name.
      const wide = await view
        .locator(".agent-step-line, .agent-tool")
        .evaluateAll(
          (els) =>
            els.filter((el) => el.scrollWidth - el.clientWidth > 1).length,
        );
      expect(wide).toBe(0);
      await scrollPageTop(page);
      await page.screenshot({
        path: `test-results/agent-runs-thread-${width}.png`,
        fullPage: true,
      });

      // From the branch to its own thread, and back up to its parent.
      await branch
        .getByRole("link", { name: `Open branch ${subRun.run_id}` })
        .click();
      await expect(view.getByRole("heading", { level: 2 })).toContainText(
        "explorer",
      );
      expect(calls.threads.at(-1)).toEqual({ id: subRun.run_id, team });
      await expect(view.locator(".agent-thread .agent-call")).toHaveCount(2);
      // This reader does not see valuation: no cost on a call.
      await expect(view.locator(".agent-thread")).not.toContainText("$");
      await expect(view.getByText("database")).toBeVisible();
      const parent = view
        .getByRole("list", { name: "Related runs" })
        .getByRole("link", { name: new RegExp(mainRun.run_id) });
      await expect(parent).toBeVisible();
      await expect(
        view.getByRole("list", { name: "Related runs" }),
      ).toContainText("link: inferred");
      expectNoOverflow(await overflow(page, [".agent-run-thread"]));
      await parent.click();
      await expect(view.locator(".agent-thread > li")).toHaveCount(3);

      // Back to the list.
      await view.getByRole("button", { name: "All agent runs" }).click();
      await expect(
        page.getByRole("table", { name: "Agent runs" }),
      ).toBeVisible();
      await expect(page).toHaveURL(/#\/agent_runs$/);
    });
  }

  test("tool names stay hidden when the reader may not see them", async ({
    page,
  }) => {
    await setup(page, { width: 1440, toolNames: false });
    await page.goto(
      `/ui/#/agent_runs/${mainRun.run_id}?team=${encodeURIComponent(team)}`,
    );
    const view = page.getByRole("region", { name: "Agent run" });
    const names = view.locator(".agent-tool-name");
    await expect(names).toHaveCount(4);
    for (const text of await names.allInnerTexts()) expect(text).toBe("tool");
    await expect(view).not.toContainText("read_file");
    await expect(view).not.toContainText("run_tests");
    await expect(
      view.getByText(/Tool names are withheld.*content_structure:read/),
    ).toBeVisible();
    // A failed tool still says so, and the hint stays.
    await expect(view.locator(".agent-tool").nth(1)).toContainText("failed");
    await view.locator(".agent-gaps summary").click();
    await expect(view.locator(".agent-gaps")).toContainText(
      "Tool names are shown to readers with content_structure:read",
    );
  });

  test("a deep link opens the run; an unknown one says so; without the trace explorer there is no trace link", async ({
    page,
  }) => {
    const calls = await setup(page, { width: 1440, explorer: false });
    await page.goto(
      `/ui/#/agent_runs/${mainRun.run_id}?team=${encodeURIComponent(team)}`,
    );
    const view = page.getByRole("region", { name: "Agent run" });
    await expect(view.locator(".agent-thread > li")).toHaveCount(3);
    // The list was never asked: a thread link reads only the thread.
    expect(calls.list).toHaveLength(0);
    await expect(view.getByRole("link", { name: "Open trace" })).toHaveCount(0);
    // The thread is reachable by keyboard: the back button takes focus.
    await view.getByRole("button", { name: "All agent runs" }).focus();
    await expect(
      view.getByRole("button", { name: "All agent runs" }),
    ).toBeFocused();

    await page.goto("/ui/#/analytics");
    await page.goto("/ui/#/agent_runs/sess-missing?team=team-x");
    await expect(page.getByRole("alert")).toHaveText(
      "No agent run with this ID is visible to you.",
    );
    await expect(view.locator(".agent-thread")).toHaveCount(0);
  });
});

test.describe("agent runs: settings", () => {
  for (const width of [1440, 390]) {
    test(`effective values, rules and the digest warning at ${width}px`, async ({
      page,
    }) => {
      await setup(page, { width });
      await page.goto("/ui/#/agent_runs");
      const panel = page.locator(".agent-runs-settings");
      // Collapsed by default, with the warning already on its summary.
      await expect(panel).not.toHaveAttribute("open", "");
      await expect(panel.locator("summary").first()).toContainText(
        "run IDs not stable",
      );
      await panel.locator("summary").first().click();
      await expect(
        panel.getByText(/set in the YAML under agent_recognition/),
      ).toContainText("applies without a restart");
      const warning = panel.getByRole("alert");
      await expect(warning).toContainText("digest_key: process");
      await expect(warning).toContainText(
        "Each replica and each restart derives other run IDs",
      );

      // Effective values with their source.
      const table = panel.getByRole("table", {
        name: "Effective recognition settings",
      });
      const row = (name) =>
        table.getByRole("row").filter({
          has: page.getByRole("rowheader", { name, exact: true }),
        });
      await expect(table.getByRole("row")).toHaveCount(10);
      await expect(row("task_capture")).toContainText(
        "preview (first 200 characters)",
      );
      await expect(row("task_capture")).toContainText("YAML");
      await expect(row("task_capture")).toContainText(
        "no content encryption key is configured",
      );
      await expect(row("retention_days")).toContainText("30 days");
      await expect(row("retention_days")).toContainText("default");
      await expect(row("transcript_ingest.max_request_bytes")).toContainText(
        "4 MiB",
      );
      await expect(row("transcript_ingest.max_spans")).toContainText("1,000");
      await expect(panel.locator(".agent-runs-states")).toContainText(
        "Transcript ingestOff",
      );

      // The rules, in order, each with its origin and source.
      const rules = panel
        .getByRole("list", { name: "Recognition rules" })
        .locator(":scope > li");
      await expect(rules).toHaveCount(2);
      await expect(rules.nth(0)).toContainText("house-agent");
      await expect(rules.nth(0)).toContainText("YAML");
      await expect(rules.nth(0)).toContainText(
        "Source: Internal client, release 4.2",
      );
      await expect(rules.nth(1)).toContainText("coder-cli");
      await expect(rules.nth(1)).toContainText("built in");
      await rules.nth(1).locator("summary").click();
      await expect(rules.nth(1)).toContainText("x-coder-session-id");
      await expect(rules.nth(1)).toContainText("sub → subagent");

      expectNoOverflow(
        await overflow(page, [
          ".agent-runs-settings",
          ".agent-runs-warning",
          ".agent-runs-settings-table",
          ".agent-runs-rules",
        ]),
      );
      if (width === 390) {
        // The table scrolls inside its own box; setting names stay whole.
        const box = panel.locator(".agent-runs-settings-table");
        expect(
          await box.evaluate((el) => el.scrollWidth > el.clientWidth),
        ).toBe(true);
        expect(
          await row("builtin_clients")
            .getByRole("rowheader")
            .evaluate((el) => el.getBoundingClientRect().height),
        ).toBeLessThan(40);
      }
      await scrollPageTop(page);
      await page.screenshot({
        path: `test-results/agent-runs-settings-${width}.png`,
        fullPage: true,
      });
    });
  }

  test("a session the server refuses sees no settings panel", async ({
    page,
  }) => {
    const calls = await setup(page, { width: 1440, settingsStatus: 403 });
    await page.goto("/ui/#/agent_runs");
    await expect(
      page
        .getByRole("table", { name: "Agent runs" })
        .locator(".agent-runs-row"),
    ).toHaveCount(6);
    await expect.poll(() => calls.settings).toBe(1);
    await expect(page.locator(".agent-runs-settings")).toHaveCount(0);
    await expect(page.getByRole("alert")).toHaveCount(0);
  });

  test("a session without config:read never asks for the settings", async ({
    page,
  }) => {
    const calls = await setup(page, { width: 1440 });
    await page.route("**/api/v1/admin/config*", async (route) => {
      const config = structuredClone(fixtures.config);
      Object.assign(config.features, {
        agent_recognition: true,
        agent_sessions: true,
        session_tracking: true,
        request_logs: true,
        usage_analytics: true,
      });
      config.permissions = [
        ...config.permissions.filter((p) => p !== "config:read"),
        "logs:read",
      ];
      return route.fulfill({ json: config });
    });
    await page.goto("/ui/#/agent_runs");
    await expect(
      page
        .getByRole("table", { name: "Agent runs" })
        .locator(".agent-runs-row"),
    ).toHaveCount(6);
    await expect(page.locator(".agent-runs-settings")).toHaveCount(0);
    expect(calls.settings).toBe(0);
  });
});
