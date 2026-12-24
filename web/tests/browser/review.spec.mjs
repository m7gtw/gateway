import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import fs from "node:fs";
import path from "node:path";
import { fixtures } from "./fixtures.mjs";

// Human review v2 in the console. The queue form and list with
// the review settings, the full-screen runner with the trace inside it,
// the judges' results and the keyboard, the item list with every
// reviewer, the final values and a tie settled, a reviewer's own list,
// calibration, automations, what each permission shows, and the queue of
// before when review_multi_annotator is off. Geometry is checked at 1440
// and 390 px with an overflow probe per container.

const team = fixtures.teams[0];
const SHOTS = process.env.CONSOLE_SHOTS || "";
async function shot(page, name) {
  if (!SHOTS) return;
  fs.mkdirSync(SHOTS, { recursive: true });
  await page.screenshot({ path: path.join(SHOTS, `${name}.png`) });
}
const traceID = "ab".repeat(16);
const spanID = "cd".repeat(8);
const longID = "request-with-a-very-long-identifier-" + "x".repeat(40);
const configs = [
  {
    id: "sc_1",
    team_id: team.id,
    name: "helpful",
    data_type: "boolean",
    description: "Did the answer solve the question?",
  },
  {
    id: "sc_2",
    team_id: team.id,
    name: "grade",
    data_type: "numeric",
    min: 1,
    max: 5,
  },
  {
    id: "sc_3",
    team_id: team.id,
    name: "tone",
    data_type: "categorical",
    categories: ["cold", "neutral", "friendly"],
  },
  { id: "sc_4", team_id: team.id, name: "ideal_answer", data_type: "text" },
];
const queue = (extra = {}) => ({
  id: "q_1",
  team_id: team.id,
  name: "Support answers",
  description: "Whole conversations of the support assistant",
  score_names: ["helpful", "grade", "tone", "ideal_answer"],
  assignees: [],
  pending: 3,
  completed: 1,
  can_annotate: true,
  scope: "any",
  instructions:
    "Read the whole trace before you answer.\nA refusal is not helpful.",
  annotators_per_item: 2,
  lock_timeout_seconds: 600,
  comments_enabled: true,
  required_names: ["helpful"],
  disagreements: 1,
  unresolved: 1,
  automations: 1,
  created_at: "2026-11-25T10:00:00Z",
  ...extra,
});
const reviewed = {
  queue_id: "q_1",
  target_type: "request",
  target_id: longID,
  status: "completed",
  completed_by: "usr_alice",
  created_at: "2026-11-25T10:05:00Z",
  annotators_required: 2,
  source: "automation",
  automation_id: "auto_1",
  assignees: [],
  disagreement: true,
  unresolved: true,
  reviews: [
    {
      reviewer: "usr_alice",
      status: "completed",
      completed_at: "2026-11-25T10:06:00Z",
      answers: [
        { name: "helpful", data_type: "boolean", value: 1 },
        { name: "grade", data_type: "numeric", value: 4, comment: "clear" },
      ],
    },
    {
      reviewer: "usr_bob",
      status: "completed",
      completed_at: "2026-11-25T10:07:00Z",
      answers: [
        { name: "helpful", data_type: "boolean", value: 0 },
        { name: "grade", data_type: "numeric", value: 2 },
      ],
    },
  ],
  finals: {
    helpful: { state: "tie", disagreement: true, annotators: 2 },
    grade: { state: "mean", value: 3, disagreement: true, annotators: 2 },
  },
};
const pendingItems = [
  {
    queue_id: "q_1",
    target_type: "trace",
    target_id: traceID,
    status: "pending",
    created_at: "2026-11-25T10:08:00Z",
    annotators_required: 2,
    source: "manual",
    assignees: ["usr_bob"],
    disagreement: false,
    unresolved: false,
    reviews: [{ reviewer: "usr_alice", status: "completed" }],
  },
  {
    queue_id: "q_1",
    target_type: "span",
    target_id: `${traceID}/${spanID}`,
    status: "pending",
    created_at: "2026-11-25T10:09:00Z",
    annotators_required: 2,
    source: "manual",
    assignees: [],
    disagreement: false,
    unresolved: false,
    reviews: [],
  },
];
const traceView = {
  trace_id: traceID,
  team_id: team.id,
  truncated: false,
  retained: true,
  valuation_shown: false,
  links: {},
  source: "database",
  summary: {
    trace_id: traceID,
    first_at: "2026-11-25T10:00:00Z",
    last_at: "2026-11-25T10:00:01Z",
    root_name: "POST /v1/chat/completions",
    spans: 2,
    requests: 1,
    llm_calls: 1,
    tool_calls: 0,
    errors: 0,
    fell_back: false,
    cache_hits: 0,
    guardrail_flags: 0,
    dropped_spans: 0,
    models: ["chat-default"],
  },
  spans: [
    {
      trace_id: traceID,
      span_id: spanID,
      trace_source: "gateway",
      request_id: "req-1",
      kind: "request",
      name: "POST /v1/chat/completions",
      origin: "app",
      started_at: "2026-11-25T10:00:00Z",
      duration_us: 900000,
      status: "ok",
      model: "chat-default",
    },
    {
      trace_id: traceID,
      span_id: "ee".repeat(8),
      parent_span_id: spanID,
      trace_source: "gateway",
      request_id: "req-1",
      kind: "llm",
      name: "chat chat-default",
      origin: "app",
      started_at: "2026-11-25T10:00:00.100Z",
      duration_us: 700000,
      status: "ok",
      model: "chat-default",
      provider: "openai",
    },
  ],
  evaluations: [],
};
const judgeResult = {
  id: "res_1",
  team_id: team.id,
  name: "auto_helpful",
  data_type: "boolean",
  value: 0,
  source: "llm",
  target_type: "request",
  target_id: "req-1",
  scope: "span",
  assessment: "fail",
  status: "ok",
  created_by: "eval:auto_helpful",
  created_at: "2026-11-25T10:00:05Z",
};
const calibration = {
  team_id: team.id,
  label: "helpful",
  pair_by: "target",
  basis: "final",
  human_results: 12,
  judges: [
    {
      judge: "auto_helpful",
      pairs: 10,
      accuracy: 0.8,
      kappa: 0.706,
      macro_f1: 0.8,
      confusion: { 0: { 0: 4, 1: 1 }, 1: { 0: 1, 1: 4 } },
      unmatched_human: 2,
      unmatched_judge: 3,
      truncated: false,
      disagreements: [
        {
          target_type: "request",
          target_id: longID,
          trace_id: traceID,
          human: "1",
          judge: "0",
          reviewer: "usr_alice",
        },
      ],
    },
  ],
  reviewers: { pairs: 4, accuracy: 0.75, kappa: 0.5, items: 4, unanimous: 3 },
};
const automation = (extra = {}) => ({
  id: "auto_1",
  team_id: team.id,
  name: "Failed helpfulness",
  description: "",
  scope: "traces",
  query: "evaluation.auto_helpful.assessment:fail fell_back:true",
  destination: "queue",
  destination_id: "q_1",
  sample_rate: 0.05,
  max_items: 1000,
  daily_cap: 50,
  status: "active",
  added: 12,
  added_today: 3,
  matched: 14,
  owner: "usr_alice",
  ...extra,
});
const bound = (value, min, max) => ({ value, min, max, default: value });
const settings = {
  features: { review_multi_annotator: true, review_automations: true },
  review: {
    annotators_per_item: bound(1, 1, 10),
    lock_timeout_seconds: bound(600, 60, 86400),
    automations: {
      interval_seconds: bound(30, 5, 3600),
      lookback_seconds: bound(1800, 60, 86400),
      sample_rate: bound(1, 0, 1),
      max_items: bound(1000, 1, 100000),
      daily_cap: bound(0, 0, 100000),
      per_team: bound(20, 1, 200),
      max_matches_per_sweep: bound(200, 1, 5000),
    },
  },
};

const allPermissions = [
  "evals:read",
  "evals:manage",
  "logs:read",
  "reviews:annotate",
  "reviews:assign",
  "review_queues:manage",
  "reviews:calibrate",
];

async function mockReview(
  page,
  {
    width = 1440,
    v2 = true,
    permissions = allPermissions,
    hash = "",
    queueExtra = {},
    automations = [automation()],
  } = {},
) {
  await page.setViewportSize({ width, height: 900 });
  const writes = [];
  page.on(
    "console",
    (m) =>
      m.type() === "error" && console.log("CONSOLE", m.text().slice(0, 1800)),
  );
  page.on("pageerror", (e) =>
    console.log("PAGEERROR", String(e.stack).slice(0, 1800)),
  );
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    evals: true,
    eval_capture: true,
    evaluation_results: true,
    span_store: true,
    trace_explorer: true,
    trace_query: true,
    review_multi_annotator: v2,
    review_automations: v2,
  });
  config.permissions = [
    ...config.permissions.filter((p) => !allPermissions.includes(p)),
    ...permissions,
  ];
  const state = {
    step: 0,
    queue: queue(queueExtra),
    items: [reviewed, ...pendingItems],
  };
  const nextItem = () => {
    const item = pendingItems[state.step];
    if (!item)
      return {
        item: null,
        queue: state.queue,
        progress: { reviewed: 2, skipped: 0, remaining: 0 },
      };
    return {
      item,
      queue: state.queue,
      score_configs: configs,
      content:
        item.target_type === "span"
          ? { trace_id: traceID, span_id: spanID }
          : { trace_id: traceID },
      trace:
        item.target_type === "span"
          ? { trace_id: traceID, span_id: spanID }
          : { trace_id: traceID },
      draft: state.step === 0 ? [{ name: "grade", value: 4 }] : [],
      progress: { reviewed: state.step, skipped: 0, remaining: 2 - state.step },
    };
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const p = url.pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      const body = req.postData() ? req.postDataJSON() : null;
      writes.push({ method: req.method(), path: p, body });
      if (p === "/evals/queues/q_1/next" || p === "/evals/queues/q_1/open")
        return route.fulfill({
          json: v2
            ? nextItem()
            : {
                item: { target_type: "request", target_id: "req-1" },
                score_configs: configs.slice(0, 2),
                content: {
                  input: [{ role: "user", content: "hi" }],
                  output: "hello",
                },
                queue: state.queue,
              },
        });
      if (
        p === "/evals/queues/q_1/complete" ||
        p === "/evals/queues/q_1/skip"
      ) {
        state.step++;
        return p.endsWith("skip")
          ? route.fulfill({ status: 204, body: "" })
          : route.fulfill({ json: { stored: 1, item_status: "pending" } });
      }
      if (p === "/evals/queues/q_1/draft")
        return route.fulfill({ status: 204, body: "" });
      if (p === "/evals/queues/q_1/final")
        return route.fulfill({ json: reviewed });
      if (p === "/evals/queues/q_1/assign")
        return route.fulfill({ json: { assigned: 1 } });
      if (p === "/evals/queues/q_1/items")
        return route.fulfill({ json: { added: 1, duplicates: 0 } });
      if (p === "/automations")
        return route.fulfill({ status: 201, json: automation() });
      if (/^\/automations\/auto_1\/(pause|resume)$/.test(p))
        return route.fulfill({ json: automation() });
      return route.fulfill({ json: {} });
    }
    let data = { data: [] };
    if (p === "/config") data = config;
    else if (p === "/session")
      data = {
        authenticated: true,
        csrf_token: "csrf",
        role: "team_admin",
        user_id: "usr_alice",
        team_ids: [team.id],
        permissions: config.permissions,
      };
    else if (p === "/teams") data = { data: fixtures.teams };
    else if (p === "/evals/score-configs") data = { data: configs };
    else if (p === "/evals/queues") data = { data: [state.queue] };
    else if (p === "/evals/queues/q_1/items") {
      const status = url.searchParams.get("status");
      const differ = url.searchParams.get("disagreement") === "true";
      data = {
        data: state.items.filter(
          (i) =>
            (!status || i.status === status) && (!differ || i.disagreement),
        ),
      };
    } else if (p === "/evals/mentions") data = { data: [], unread: 0 };
    else if (p === "/evals/mentionable")
      data = {
        data: [
          { id: "usr_alice", name: "Alice Reviewer" },
          { id: "usr_bob", name: "Bob Reviewer" },
        ],
      };
    else if (p === "/evals/review/my-items")
      data = {
        pending: 2,
        data: [
          {
            queue_id: "q_1",
            name: state.queue.name,
            team_id: team.id,
            pending: 2,
            assigned: 1,
            items: pendingItems,
          },
        ],
      };
    else if (p === "/evals/review/settings") data = settings;
    else if (p === "/evals/calibration")
      data = url.searchParams.get("label")
        ? calibration
        : {
            team_id: team.id,
            labels: ["helpful", "grade"],
            judges: ["auto_helpful"],
          };
    else if (p === "/automations") data = { data: automations };
    else if (p === `/traces/${traceID}`) data = traceView;
    else if (p === `/traces/${traceID}/records`)
      data = { records: [], counts: { span: 0, trace: 0 } };
    else if (p.startsWith("/traces/"))
      return route.fulfill({
        status: 404,
        json: { error: { message: "Not found" } },
      });
    else if (p === "/evaluations") data = { data: [judgeResult] };
    else if (p === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/" + hash);
  await page.locator(".app-shell").waitFor();
  if (!hash) {
    const nav = page.getByRole("button", {
      name: "Open navigation",
      exact: true,
    });
    if (await nav.isVisible()) await nav.click();
    await page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Evals", exact: true })
      .click();
    await page
      .getByRole("tab", { name: v2 ? /^Review/ : /^Annotation/ })
      .first()
      .click();
  }
  return { writes, state };
}

// overflow measures the page and each container against the viewport.
async function overflow(page, selectors) {
  return page.evaluate((list) => {
    const out = {
      page: document.documentElement.scrollWidth - window.innerWidth,
    };
    for (const sel of list) {
      for (const el of document.querySelectorAll(sel)) {
        const r = el.getBoundingClientRect();
        if (!r.width) continue;
        out[sel] = Math.max(
          out[sel] || 0,
          Math.round(r.right - window.innerWidth),
          Math.round(-r.left),
        );
      }
    }
    return out;
  }, selectors);
}
function expectNoOverflow(o) {
  for (const [name, value] of Object.entries(o))
    expect(value, `${name} overflows by ${value}px`).toBeLessThanOrEqual(1);
}

for (const width of [1440, 390]) {
  test(`review v2: queues, the runner with the trace and the keyboard at ${width}px`, async ({
    page,
  }) => {
    const { writes } = await mockReview(page, { width });
    const list = page.getByLabel("Queue results");
    await expect(list).toContainText("Support answers");
    await expect(list).toContainText("3 pending · 1 done");
    await expect(list).toContainText("2 reviewers per item");
    await expect(list).toContainText("Automation on");
    await expect(list).toContainText("1 disagreement, 1 not settled");
    await expect(list.locator(".review-label-chip")).toHaveCount(4);
    // The editor is for wide screens; reviewing works everywhere.
    if (width < 768) {
      await expect(formDialog(page, /^(New queue|Edit .+)$/)).toBeHidden();
      await expect(
        page.getByText("Create and edit queues on a wider screen"),
      ).toBeVisible();
    } else {
      await expect(formDialog(page, /^(New queue|Edit .+)$/)).toHaveCount(0);
      await page
        .getByRole("button", { name: "New queue", exact: true })
        .click();
      await expect(formDialog(page, /^(New queue|Edit .+)$/)).toBeVisible();
      await expect(page.getByLabel("Reviewers per item")).toBeVisible();
      await page.getByRole("button", { name: "Cancel", exact: true }).click();
    }
    expectNoOverflow(
      await overflow(page, [".identity-row", ".review-queue-meta", ".panel"]),
    );
    await shot(page, `queues-${width}`);

    await page
      .getByRole("button", { name: "Manage Support answers", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Review Support answers", exact: true })
      .click();
    const runner = page.getByRole("dialog", { name: "Review Support answers" });
    // Instructions first, then the item.
    await expect(runner.getByLabel("Before you start")).toContainText(
      "Read the whole trace before you answer.",
    );
    await runner.getByRole("button", { name: "Start reviewing" }).click();
    await expect(runner.getByLabel("Review progress")).toContainText(
      "0 of 2 reviewed (0%)",
    );
    // The trace inside the review, and the judges' results beside the form.
    const trace = runner.getByRole("region", { name: "Trace", exact: true });
    await expect(trace).toContainText("POST /v1/chat/completions");
    await expect(
      runner.getByLabel("Judges' results on this item"),
    ).toContainText("auto_helpful");
    const form = runner.getByLabel("Review form");
    // The draft came back; the required field blocks saving.
    await expect(form.getByLabel("Score grade")).toHaveValue("4");
    const save = form.getByRole("button", { name: "Save and next" });
    await expect(save).toBeDisabled();
    await expect(form).toContainText("Required: helpful");
    expectNoOverflow(
      await overflow(page, [
        ".review-runner",
        ".review-runner-head",
        ".review-subject",
        ".review-form",
        ".review-field",
        ".review-trace",
        ".review-form-foot",
      ]),
    );
    await shot(page, `runner-${width}`);
    // The whole review from the keyboard: the first field is active, 1
    // chooses Yes, down twice reaches tone, 3 chooses friendly.
    await runner.getByRole("heading", { name: "Support answers" }).click();
    await page.keyboard.press("1");
    await expect(form.getByRole("button", { name: "1 Yes" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await expect(save).toBeEnabled();
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("3");
    await expect(
      form.getByRole("button", { name: "3 friendly" }),
    ).toHaveAttribute("aria-pressed", "true");
    await expect(form.locator(".review-save")).toHaveText("Draft saved");
    expect(writes.some((w) => w.path === "/evals/queues/q_1/draft")).toBe(true);
    await page.keyboard.press("?");
    await expect(runner.locator(".review-shortcuts")).toContainText(
      "Save and open the next item",
    );
    await page.keyboard.press("Escape");
    await page.keyboard.press("Control+Enter");
    await expect(runner.getByLabel("Review progress")).toContainText(
      "1 of 2 reviewed (50%)",
    );
    const complete = writes.find(
      (w) => w.path === "/evals/queues/q_1/complete",
    );
    expect(complete.body).toEqual({
      target_type: "trace",
      target_id: traceID,
      scores: [
        { name: "helpful", value: 1 },
        { name: "grade", value: 4 },
        { name: "tone", string_value: "friendly" },
      ],
    });
    // The second item is a span; Shift and the right arrow skip it.
    await expect(runner.getByLabel("Item under review")).toContainText("span");
    await runner.getByRole("heading", { name: "Support answers" }).click();
    await page.keyboard.press("Shift+ArrowRight");
    await expect(runner.getByLabel("Queue done")).toContainText(
      "Nothing left for you in this queue",
    );
    expect(
      writes.find((w) => w.path === "/evals/queues/q_1/skip").body,
    ).toEqual({ target_type: "span", target_id: `${traceID}/${spanID}` });
    expectNoOverflow(
      await overflow(page, [".review-runner", ".review-welcome"]),
    );
    await runner.getByRole("button", { name: "Back to the queues" }).click();
    await expect(page.getByLabel("Queue results")).toBeVisible();
  });

  test(`review v2: items, reviewers, finals and a settled tie at ${width}px`, async ({
    page,
  }) => {
    const { writes } = await mockReview(page, { width });
    await page
      .getByRole("button", { name: "Manage Support answers", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Items of Support answers", exact: true })
      .click();
    const items = page.getByLabel("Queue items");
    await expect(
      items.getByRole("tab", { name: /Needs review/ }),
    ).toContainText("3");
    await expect(items.getByLabel("Queue item results")).toContainText(
      "1 of 2 reviews: Alice Reviewer (completed)",
    );
    await expect(items.getByLabel("Queue item results")).toContainText(
      "Assigned to Bob Reviewer",
    );
    await items.getByRole("tab", { name: /Disagreements/ }).click();
    const row = items.locator(".review-item").first();
    await expect(row).toContainText("Disagreement, not settled");
    await expect(row).toContainText("Automation");
    await expect(row).toContainText("Alice Reviewer: Yes · Bob Reviewer: No");
    await expect(row).toContainText("grade 3 mean");
    await expect(row).toContainText("Alice Reviewer: 4 (clear)");
    expectNoOverflow(
      await overflow(page, [
        ".review-items",
        ".review-item",
        ".review-item-main",
        ".review-item-finals",
        ".review-final",
        ".review-tabs",
      ]),
    );
    await shot(page, `items-${width}`);
    await row.getByLabel("Final value of helpful").selectOption("1");
    await row.getByRole("button", { name: "Settle" }).click();
    await expect
      .poll(
        () => writes.find((w) => w.path === "/evals/queues/q_1/final")?.body,
      )
      .toEqual({
        target_type: "request",
        target_id: longID,
        name: "helpful",
        value: 1,
      });
    // Assigning one item.
    await items.getByRole("tab", { name: /Needs review/ }).click();
    await items
      .getByRole("button", { name: `Assign ${traceID}`, exact: true })
      .click();
    const assign = items.getByLabel("Assign item");
    await expect(assign.getByLabel("Bob Reviewer")).toBeChecked();
    await assign.getByLabel("Alice Reviewer").check();
    await assign.getByRole("button", { name: "Assign" }).click();
    await expect
      .poll(
        () => writes.find((w) => w.path === "/evals/queues/q_1/assign")?.body,
      )
      .toEqual({
        targets: [{ type: "trace", id: traceID }],
        assignees: ["usr_bob", "usr_alice"],
      });
  });

  test(`review v2: my items, calibration and automations at ${width}px`, async ({
    page,
  }) => {
    const { writes } = await mockReview(page, {
      width,
      automations: [
        automation(),
        automation({
          id: "auto_2",
          name: "Sample of everything",
          query: "",
          status: "paused",
          paused_reason: "cap_reached",
          added: 1000,
          destination: "dataset",
          destination_id: "ds_1",
        }),
      ],
    });
    const sections = page.getByRole("tablist", { name: "Review sections" });
    await sections.getByRole("tab", { name: "My items" }).click();
    const mine = page.getByLabel("My review items");
    await expect(mine).toContainText("2 to review · 1 assigned to you by name");
    expectNoOverflow(await overflow(page, [".review-work", ".review-work li"]));
    await mine
      .getByRole("button", { name: "Review", exact: true })
      .first()
      .click();
    const runner = page.getByRole("dialog", { name: "Review Support answers" });
    await expect(runner.getByLabel("Item under review")).toContainText("trace");
    expect(
      writes.find((w) => w.path === "/evals/queues/q_1/open").body,
    ).toEqual({
      target_type: "trace",
      target_id: traceID,
    });
    await runner.getByRole("button", { name: "Exit review" }).click();

    await sections.getByRole("tab", { name: "Calibration" }).click();
    const cal = page.getByLabel("Calibration", { exact: true });
    await cal.getByLabel("Calibration team").selectOption(team.id);
    const judge = cal.getByLabel("Judges against reviewers");
    await expect(judge).toContainText("auto_helpful");
    await expect(judge).toContainText("10 matched pairs");
    await expect(judge).toContainText(
      "2 human and 3 judge results with no match",
    );
    await expect(judge).toContainText("80%");
    await expect(judge).toContainText("0.706 substantial");
    await expect(judge.getByLabel("Confusion matrix")).toContainText("4");
    await judge.getByRole("button", { name: /item where they differ/ }).click();
    await expect(judge.locator(".review-differ")).toContainText(
      "Alice Reviewer: 1 · judge: 0",
    );
    await expect(cal.getByLabel("Between reviewers")).toContainText(
      "3 of 4 items reviewed by several people are unanimous (75%)",
    );
    expectNoOverflow(
      await overflow(page, [
        ".review-calibration",
        ".review-judge",
        ".review-figures",
        ".review-differ li",
      ]),
    );
    await shot(page, `calibration-${width}`);

    await sections.getByRole("tab", { name: "Automations" }).click();
    const autos = page.getByLabel("Automation results");
    await expect(autos).toContainText("Failed helpfulness");
    await expect(autos).toContainText(
      "5% sample · 12 of 1000 added · 3 of 50 today",
    );
    await expect(autos).toContainText(
      "It added the items it may in all (max items). Raise the cap to resume it.",
    );
    await expect(autos).toContainText("every trace");
    expectNoOverflow(
      await overflow(page, [".review-automation", ".review-automation code"]),
    );
    await shot(page, `automations-${width}`);
    await autos
      .getByRole("button", { name: "Pause Failed helpfulness" })
      .click();
    await expect
      .poll(() => writes.some((w) => w.path === "/automations/auto_1/pause"))
      .toBe(true);
    if (width < 768) {
      await expect(formDialog(page, /^(New|Edit) automation$/)).toBeHidden();
      await expect(
        page.getByText("Edit automations on a wider screen"),
      ).toBeVisible();
      return;
    }
    await page.getByRole("button", { name: "New automation" }).click();
    const form = formDialog(page, /^(New|Edit) automation$/);
    await form.getByLabel("Automation team").selectOption(team.id);
    await form.getByLabel("Automation name").fill("Fallbacks");
    await form.getByLabel("Automation query").fill("fell_back:true");
    await form
      .getByLabel("Automation destination", { exact: true })
      .selectOption("q_1");
    await form.getByLabel("Automation sample").fill("5");
    await form.getByLabel("Automation daily cap").fill("0");
    await form.getByRole("button", { name: "Create automation" }).click();
    await expect
      .poll(
        () =>
          writes.find((w) => w.method === "POST" && w.path === "/automations")
            ?.body,
      )
      .toEqual({
        team_id: team.id,
        name: "Fallbacks",
        description: "",
        scope: "traces",
        query: "fell_back:true",
        destination: "queue",
        destination_id: "q_1",
        sample_rate: 0.05,
        daily_cap: 0,
      });
  });
}

test("review v2: a queue link opens its runner, and Automate this query opens the form", async ({
  page,
}) => {
  await mockReview(page, { hash: "#/evals/review?queue=q_1" });
  await expect(
    page.getByRole("dialog", { name: "Review Support answers" }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Exit review" }).click();
  await page.evaluate(() => {
    window.location.hash =
      "#/evals/review?" +
      new URLSearchParams({
        automate: "status:error model:chat*",
        scope: "spans",
      });
  });
  const form = formDialog(page, /^(New|Edit) automation$/);
  await expect(form.getByLabel("Automation query")).toHaveValue(
    "status:error model:chat*",
  );
  await expect(form.getByLabel("Automation scope")).toHaveValue("spans");
});

test("review v2: a reviewer with only reviews:annotate sees the queues to work and nothing to manage", async ({
  page,
}) => {
  await mockReview(page, { permissions: ["evals:read", "reviews:annotate"] });
  await expect(formDialog(page, /^(New queue|Edit .+)$/)).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Edit Support answers" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Delete Support answers" }),
  ).toHaveCount(0);
  const sections = page.getByRole("tablist", { name: "Review sections" });
  await expect(sections.getByRole("tab", { name: "Calibration" })).toHaveCount(
    0,
  );
  await page
    .getByRole("button", { name: "Manage Support answers", exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: "Review Support answers", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Edit Support answers", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Delete Support answers", exact: true }),
  ).toHaveCount(0);
  await page
    .getByRole("button", { name: "Items of Support answers", exact: true })
    .click();
  const items = page.getByLabel("Queue items");
  await expect(items.getByRole("button", { name: "Export CSV" })).toHaveCount(
    0,
  );
  await expect(items.getByRole("button", { name: /^Assign / })).toHaveCount(0);
  await expect(items.getByRole("button", { name: /^Remove / })).toHaveCount(0);
  await expect(items.getByLabel("Target type")).toHaveCount(0);
});

test("review off: the annotation queue of before", async ({ page }) => {
  const { writes } = await mockReview(page, { v2: false });
  await expect(
    page.getByRole("tablist", { name: "Review sections" }),
  ).toHaveCount(0);
  await expect(page.getByLabel("Reviewers per item")).toHaveCount(0);
  await page
    .getByRole("button", { name: "Manage Support answers", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Review Support answers", exact: true })
    .click();
  const annotate = formDialog(page, "Annotate");
  await expect(annotate).toContainText("hello");
  await annotate.getByLabel("Score helpful").selectOption("1");
  await annotate.getByRole("button", { name: "Save and next" }).click();
  await expect
    .poll(
      () => writes.find((w) => w.path === "/evals/queues/q_1/complete")?.body,
    )
    .toEqual({
      target_type: "request",
      target_id: "req-1",
      scores: [{ name: "helpful", value: 1 }],
    });
});
