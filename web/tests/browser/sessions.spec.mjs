import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The Sessions and Users scopes of the Traces screen. The lists
// (columns, the per-evaluator column, totals, cursor pages, the query),
// a session page (header, results, child session, transcript with and
// without content, previous and next) and an end user page (totals and
// tabs). Geometry is checked at 1440 and 390 px with an overflow probe per
// container.

const team = fixtures.teams[0].id;
const start = Date.parse("2026-11-26T10:00:00Z");
const at = (ms) => new Date(start + ms).toISOString();
const TRACE = (n) => n.toString(16).padStart(32, "a");

const badge = (failed, passed, results = []) => ({
  failed,
  passed,
  neutral: 0,
  pending: 0,
  errors: 0,
  results,
});
const session = (id, extra = {}) => ({
  team_id: team,
  session_id: id,
  first_at: at(0),
  last_at: at(60000),
  duration_us: 60000000,
  traces: 3,
  requests: 3,
  cost_state: "known",
  cost_usd: "0.000052",
  tokens: 315,
  end_user: "bob",
  first_trace_id: TRACE(1),
  agents: [],
  ...extra,
});
const bob = session("sess-bob", {
  evaluations: badge(1, 1, [{ id: "r1", name: "quality", assessment: "fail" }]),
  scores: [{ name: "helpfulness", count: 1, failed: 0, mean: 4 }],
});
const longID =
  "session-with-a-very-long-identifier-that-a-client-chose-0123456789abcdef";
const sessions = [
  bob,
  session("run-42", {
    agents: ["planner", "researcher"],
    cost_state: "partial",
    traces: 5,
  }),
  session(longID, { end_user: "", tokens: undefined, cost_state: "unknown" }),
];
const child = session("run-42-child", {
  parent_session_id: "run-42",
  traces: 1,
  agents: ["researcher"],
});
const users = [
  {
    team_id: team,
    end_user: "bob",
    declared: true,
    first_at: at(0),
    last_at: at(60000),
    traces: 4,
    sessions: 2,
    requests: 4,
    errors: 0,
    cost_state: "known",
    cost_usd: "0.000052",
    tokens: 743,
    evaluations: badge(1, 0),
  },
  {
    team_id: team,
    end_user: "a-very-long-end-user-identifier@example.com-0123456789",
    declared: true,
    first_at: at(0),
    last_at: at(1000),
    traces: 1,
    sessions: 0,
    requests: 1,
    errors: 1,
    cost_state: "unknown",
    tokens: 8,
  },
];
const turns = (content) =>
  [1, 2, 3].map((n) => ({
    team_id: team,
    trace_id: TRACE(n),
    root_request_id: `req-${n}`,
    root_name: "POST /v1/chat/completions",
    first_at: at(n * 1000),
    last_at: at(n * 1000 + 800),
    duration_us: 800000,
    llm_calls: 1,
    tool_calls: n === 2 ? 2 : 0,
    errors: 0,
    models: ["chat-default"],
    cost_state: "known",
    cost_usd: "0.00001",
    input_tokens: 70,
    output_tokens: 30,
    evaluations:
      n === 2
        ? badge(1, 0, [{ id: "r1", name: "quality", assessment: "fail" }])
        : undefined,
    content: content
      ? {
          state: "shown",
          input: `Question ${n}: ${"why does the checkout fail on a long cart ".repeat(4)}`,
          output: `Answer ${n}`,
        }
      : undefined,
  }));

async function setup(
  page,
  { width, flags = true, content = true, manage = false } = {},
) {
  await page.setViewportSize({ width, height: 900 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    session_tracking: true,
    end_user_tracking: true,
    span_store: true,
    trace_explorer: true,
    request_logs: true,
    usage_analytics: true,
    session_explorer: flags,
    end_user_pages: flags,
    evaluation_results: true,
    evals: true,
  });
  config.permissions = [
    ...new Set([
      ...config.permissions,
      "logs:read",
      "evals:read",
      ...(manage ? ["evals:manage"] : []),
    ]),
  ];
  if (!manage)
    config.permissions = config.permissions.filter((p) => p !== "evals:manage");
  const calls = {
    sessions: [],
    users: [],
    transcript: [],
    overview: [],
    feedback: [],
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const q = url.searchParams;
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (
      (path === "/evaluations" || path.startsWith("/evaluations/")) &&
      route.request().method() !== "GET"
    ) {
      const method = route.request().method();
      calls.feedback.push({
        method,
        path,
        body: JSON.parse(route.request().postData() || "{}"),
      });
      return route.fulfill({
        status: method === "POST" ? 201 : 200,
        json: { id: "evr_thumbs_1" },
      });
    }
    if (path === "/sessions") {
      calls.sessions.push(Object.fromEntries(q));
      const more = !q.get("cursor");
      let data = more ? sessions : [child];
      if (q.get("q")?.includes("end_user:bob")) data = [bob];
      return route.fulfill({
        json: {
          scope: "sessions",
          data,
          has_more: more && !q.get("q"),
          next_cursor: more ? "c2" : undefined,
          valuation_shown: true,
          evaluations_shown: true,
          content_shown: false,
          session_evaluators: ["helpfulness"],
          totals: q.get("totals")
            ? { rows: 4, traces: 12, cost_state: "partial", cost_usd: "0.0002" }
            : undefined,
        },
      });
    }
    const ov = /^\/sessions\/([^/]+)\/overview$/.exec(path);
    if (ov) {
      const id = decodeURIComponent(ov[1]);
      calls.overview.push(id);
      calls.overviewQuery = (calls.overviewQuery ?? []).concat([
        Object.fromEntries(q),
      ]);
      if (id === "sess-moved") {
        const parts = ["org-a", "org-b"]
          .filter((o) => !q.has("organization") || q.get("organization") === o)
          .map((o) => session("sess-moved", { organization_id: o, traces: 1 }));
        return route.fulfill({
          json: {
            session_id: id,
            sessions: parts,
            children: [],
            valuation_shown: true,
            evaluations_shown: true,
            evaluations: [],
            trace_evaluations: badge(0, 0),
          },
        });
      }
      const row = sessions.find((s) => s.session_id === id) ?? child;
      return route.fulfill({
        json: {
          session_id: id,
          sessions: [row],
          children: id === "run-42" ? [child] : [],
          valuation_shown: true,
          evaluations_shown: true,
          evaluations:
            id === "sess-bob"
              ? [
                  {
                    id: "s1",
                    name: "helpfulness",
                    value: 4,
                    assessment: "none",
                    status: "ok",
                    source: "llm",
                    reasoning: "The assistant solved the problem in two turns.",
                    judge_trace_id: TRACE(9),
                    created_at: at(70000),
                  },
                ]
              : [],
          trace_evaluations: badge(1, 1),
        },
      });
    }
    const tr = /^\/sessions\/([^/]+)\/transcript$/.exec(path);
    if (tr) {
      calls.transcript.push(Object.fromEntries(q));
      return route.fulfill({
        json: {
          session_id: decodeURIComponent(tr[1]),
          team_id: team,
          traces: 3,
          // The server decides where thumbs are offered: here every turn
          // of a session that may write results, none otherwise.
          turns: turns(content).map((t) => ({ ...t, can_annotate: manage })),
          has_more: false,
          valuation_shown: true,
          content_shown: content,
        },
      });
    }
    if (path === "/end-users") {
      calls.users.push(Object.fromEntries(q));
      return route.fulfill({
        json: {
          scope: "users",
          data: users,
          has_more: false,
          valuation_shown: true,
          evaluations_shown: true,
          totals: {
            rows: 2,
            traces: 5,
            cost_state: "partial",
            cost_usd: "0.000052",
          },
        },
      });
    }
    if (/^\/end-users\/[^/]+$/.test(path))
      return route.fulfill({
        json: {
          scope: "users",
          data: [users[0]],
          has_more: false,
          valuation_shown: true,
          evaluations_shown: true,
          totals: {
            rows: 1,
            traces: 4,
            cost_state: "known",
            cost_usd: "0.000052",
            tokens: 743,
          },
        },
      });
    if (path === "/traces")
      return route.fulfill({
        json: { data: turns(false), has_more: false, valuation_shown: true },
      });
    if (path === "/evaluations" && q.get("mine") === "true")
      return route.fulfill({
        json: {
          data: [
            {
              id: "rev_mine",
              name: "thumbs",
              assessment: "pass",
              trace_id: TRACE(1),
              comment: "fine",
            },
          ],
        },
      });
    if (path === "/evaluations")
      return route.fulfill({
        json: {
          data: [
            {
              id: "r1",
              name: "quality",
              assessment: "fail",
              status: "ok",
              value: 0.1,
              scope: "span",
              trace_id: TRACE(2),
              created_at: at(5000),
            },
          ],
        },
      });
    if (path.startsWith("/query/fields"))
      return route.fulfill({ json: { fields: [] } });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  return calls;
}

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

test("the flags off: no Sessions or Users scope", async ({ page }) => {
  const calls = await setup(page, { width: 1440, flags: false });
  await page.route("**/api/v1/admin/traces?*", (route) =>
    route.fulfill({ json: { scope: "traces", data: [], has_more: false } }),
  );
  await page.route("**/api/v1/admin/traces/facets?*", (route) =>
    route.fulfill({
      json: {
        scope: "traces",
        total: 0,
        fields: [],
        facets: {},
        maxima: {},
        evaluators: [],
        histogram: [],
      },
    }),
  );
  // A link to a scope that is off opens the trace explorer.
  await page.goto("/ui/#/traces?scope=sessions");
  await expect(page.getByRole("table", { name: "Traces" })).toBeVisible();
  const scopes = page.getByRole("tablist", { name: "Scope" });
  await expect(scopes.getByRole("tab", { name: "Traces" })).toBeVisible();
  await expect(scopes.getByRole("tab", { name: "Sessions" })).toHaveCount(0);
  await expect(scopes.getByRole("tab", { name: "Users" })).toHaveCount(0);
  expect(calls.sessions).toHaveLength(0);
});

for (const width of [1440, 390]) {
  test(`sessions list at ${width}px`, async ({ page }) => {
    const calls = await setup(page, { width });
    // From the Users scope, the strip moves to Sessions.
    await page.goto("/ui/#/traces?scope=users");
    await page
      .getByRole("tablist", { name: "Scope" })
      .getByRole("tab", { name: "Sessions" })
      .click();
    await expect(page).toHaveURL(/scope=sessions/);
    const table = page.getByRole("table", { name: "Sessions" });
    const rows = table.locator(".traces-tr:not(.traces-th)");
    await expect(rows).toHaveCount(3);
    expect(calls.sessions[0].totals).toBe("true");
    expect(
      Date.parse(calls.sessions[0].to) - Date.parse(calls.sessions[0].from),
    ).toBe(86400000);
    // The session's own result as a column, the trace results as a badge,
    // the partial and unknown costs named, never zero.
    await expect(table.getByText("helpfulness Ø 4.00")).toBeVisible();
    await expect(table.getByText("1 failed").first()).toBeVisible();
    await expect(table.getByText("≥ US$0.000052")).toBeVisible();
    await expect(table.getByText("Unknown")).toBeVisible();
    await expect(page.getByText("3 of 4 sessions · 12 traces")).toBeVisible();
    await page.getByRole("button", { name: "Load more" }).click();
    await expect(rows).toHaveCount(4);
    expect(calls.sessions[1].cursor).toBe("c2");
    expectNoOverflow(
      await overflow(page, [
        ".sessions-page",
        ".traces-table-wrap",
        ".sessions-foot",
      ]),
    );
    // The query reaches the server as written.
    const bar = page.getByRole("search").getByRole("combobox");
    await bar.fill("session.traces>=3 session.failed_evaluations>=1");
    await bar.press("Enter");
    await expect
      .poll(() => calls.sessions.at(-1)?.q)
      .toBe("session.traces>=3 session.failed_evaluations>=1");
  });

  test(`session page at ${width}px`, async ({ page }) => {
    const calls = await setup(page, { width });
    await page.goto("/ui/#/traces?scope=sessions");
    await page
      .getByRole("table", { name: "Sessions" })
      .locator(".traces-tr:not(.traces-th)")
      .first()
      .click();
    await expect(page).toHaveURL(/open=sess-bob/);
    await expect(
      page.getByRole("heading", { name: /^Session sess-bob/ }),
    ).toBeVisible();
    await expect(page.getByText("3 (3 requests)")).toBeVisible();
    await expect(page.getByText("1 failed · 1 passed")).toBeVisible();
    // The session's own result, its reasoning and the judge's trace.
    const results = page.getByRole("region", { name: "Session results" });
    await expect(results.getByText("helpfulness: 4")).toBeVisible();
    await expect(results.getByText(/solved the problem/)).toBeVisible();
    await expect(
      results.getByRole("link", { name: "Judge trace" }),
    ).toHaveAttribute("href", `#/traces/${TRACE(9)}`);
    // The transcript: one turn per trace, in order, the user on one side.
    const tr = page.getByRole("region", { name: "Transcript" });
    await expect(tr.locator(".session-turn")).toHaveCount(3);
    await expect(tr.getByText("Turn 1 of 3")).toBeVisible();
    await expect(tr.getByText(/^Question 1:/)).toBeVisible();
    await expect(tr.getByText("Answer 3")).toBeVisible();
    await expect(
      tr.locator(".session-turn").nth(1).getByText("1 failed"),
    ).toBeVisible();
    expect(calls.transcript[0].team).toBe(team);
    expectNoOverflow(
      await overflow(page, [
        ".session-detail",
        ".session-counters",
        ".session-turns",
        ".session-turn:nth-child(2)",
      ]),
    );
    // Next opens the next session of the list; it has a child session.
    await page.getByRole("button", { name: "Next session" }).click();
    await expect(page).toHaveURL(/open=run-42/);
    const children = page.getByRole("region", { name: "Child sessions" });
    await expect(
      children.getByRole("button", { name: "run-42-child" }),
    ).toBeVisible();
    await page.getByRole("button", { name: "Previous session" }).click();
    await expect(page).toHaveURL(/open=sess-bob/);
    // j and k step through the list from the keyboard too.
    const heading = (name) =>
      page.getByRole("heading", { name: new RegExp(`^Session ${name}`) });
    await expect(heading("sess-bob")).toBeVisible();
    await page.keyboard.press("j");
    await expect(heading("run-42")).toBeVisible();
    await expect(page).toHaveURL(/open=run-42/);
    await page.keyboard.press("k");
    await expect(heading("sess-bob")).toBeVisible();
    await page.getByRole("button", { name: "← Sessions" }).click();
    await expect(page.getByRole("table", { name: "Sessions" })).toBeVisible();
  });

  test(`end users at ${width}px`, async ({ page }) => {
    const calls = await setup(page, { width });
    await page.goto("/ui/#/traces?scope=users");
    const table = page.getByRole("table", { name: "Users" });
    const rows = table.locator(".traces-tr:not(.traces-th)");
    await expect(rows).toHaveCount(2);
    await expect(table.getByText("client-declared").first()).toBeVisible();
    await expect(page.getByText("2 of 2 end users · 5 traces")).toBeVisible();
    expect(calls.users[0].totals).toBe("true");
    expectNoOverflow(
      await overflow(page, [".sessions-page", ".traces-table-wrap"]),
    );
    await rows.first().click();
    await expect(page).toHaveURL(/scope=users.*open=bob/);
    // The page's totals use the list's money format.
    await expect(
      page.locator(".session-counters").getByText("US$0.000052"),
    ).toBeVisible();
    await expect(page.getByText("743")).toBeVisible();
    const tabs = page.getByRole("tablist", { name: "End user tabs" });
    await tabs.getByRole("tab", { name: "Sessions" }).click();
    await expect(
      page.getByRole("tabpanel").getByRole("link", { name: "sess-bob" }),
    ).toBeVisible();
    await tabs.getByRole("tab", { name: "Evaluations" }).click();
    await expect(
      page.getByRole("tabpanel").getByText("quality: 0.1"),
    ).toBeVisible();
    expectNoOverflow(
      await overflow(page, [
        ".session-detail",
        ".session-counters",
        ".session-tab-list",
      ]),
    );
  });
}

test("a transcript without content says so", async ({ page }) => {
  await setup(page, { width: 1440, content: false });
  await page.goto("/ui/#/traces?scope=sessions&open=sess-bob&team=" + team);
  await expect(page.getByText(/3 turns, content not shown/)).toBeVisible();
  await expect(page.locator(".session-turn")).toHaveCount(3);
  await expect(page.getByText(/^Question 1:/)).toHaveCount(0);
});

test("a team that moved: each organization's part opens on its own", async ({
  page,
}) => {
  const calls = await setup(page, { width: 1440 });
  await page.goto("/ui/#/traces?scope=sessions&open=sess-moved&team=" + team);
  await expect(page.getByText(/held 2 times/)).toBeVisible();
  await page.getByRole("button", { name: `${team} (org-b)` }).click();
  await expect(page).toHaveURL(/org=org-b/);
  await expect
    .poll(() => calls.overviewQuery.at(-1)?.organization)
    .toBe("org-b");
  await expect.poll(() => calls.transcript.at(-1)?.organization).toBe("org-b");
});

// Closing pass: thumbs and a comment on a turn, as a reviewer's
// boolean result on the turn's trace, shown beside the answer.
for (const width of [1440, 390]) {
  test(`turn feedback at ${width}px`, async ({ page }) => {
    const calls = await setup(page, { width, manage: true });
    await page.goto("/ui/#/traces?scope=sessions");
    await page
      .getByRole("table", { name: "Sessions" })
      .locator(".traces-tr:not(.traces-th)")
      .first()
      .click();
    // The reviewer's earlier vote on the first turn is loaded back.
    const first = page
      .locator(".session-turn")
      .first()
      .getByRole("group", { name: "Feedback on this turn" });
    await expect(first.getByRole("status")).toHaveText(
      "Marked helpful · commented",
    );
    await expect(
      first.getByRole("button", { name: "Helpful", exact: true }),
    ).toHaveAttribute("aria-pressed", "true");
    const turn = page.locator(".session-turn").nth(1);
    const group = turn.getByRole("group", { name: "Feedback on this turn" });
    await group
      .getByRole("button", { name: "Not helpful", exact: true })
      .click();
    await expect(group.getByRole("status")).toHaveText("Marked not helpful");
    const posted = calls.feedback[0];
    expect(posted.method).toBe("POST");
    expect(posted.path).toBe("/evaluations");
    expect(posted.body).toMatchObject({
      name: "thumbs",
      metric_type: "boolean",
      value: 0,
      assessment: "fail",
    });
    expect(posted.body.trace_id).toMatch(/^[0-9a-f]{32}$/);
    expect(posted.body.team_id).toBeTruthy();
    // The other thumb changes the vote; a comment is added to it.
    await group.getByRole("button", { name: "Helpful", exact: true }).click();
    await expect(group.getByRole("status")).toHaveText("Marked helpful");
    // The same POST: the server keeps one result per reviewer and turn.
    expect(calls.feedback[1]).toMatchObject({
      method: "POST",
      path: "/evaluations",
      body: { value: 1, assessment: "pass" },
    });
    // A vote change sends no comment: the server keeps the one it has.
    expect(calls.feedback[1].body.comment).toBeUndefined();
    await group.getByRole("button", { name: "Add a comment" }).click();
    await group.getByLabel("Feedback comment").fill("Clear and correct");
    await group.getByRole("button", { name: "Save" }).click();
    await expect(group.getByRole("status")).toHaveText(
      "Marked helpful · commented",
    );
    expect(calls.feedback[2]).toMatchObject({
      method: "POST",
      body: { value: 1, assessment: "pass", comment: "Clear and correct" },
    });
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    const box = await group.boundingBox();
    expect(box.x + box.width).toBeLessThanOrEqual(width + 1);
  });
}

test("no thumbs where the server says the session may not write", async ({
  page,
}) => {
  await setup(page, { width: 1440 });
  await page.goto("/ui/#/traces?scope=sessions");
  await page
    .getByRole("table", { name: "Sessions" })
    .locator(".traces-tr:not(.traces-th)")
    .first()
    .click();
  await expect(page.locator(".session-turn").first()).toBeVisible();
  await expect(
    page.getByRole("group", { name: "Feedback on this turn" }),
  ).toHaveCount(0);
  // The reviewer's own earlier vote is shown, read-only.
  await expect(
    page.locator(".session-turn").first().locator(".turn-feedback-state"),
  ).toHaveText("You marked it helpful · commented");
});
