import {
  openPlaygroundSettings,
  playgroundCatalogFixture,
} from "./playground-helpers.mjs";
import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, openFold, selectStripTab } from "./fixtures.mjs";
import { openManage } from "./row-menu.mjs";

const team = fixtures.teams[0];
const runs = [
  {
    id: "run_b",
    team_id: team.id,
    name: "fun-fact",
    dataset_id: "ds_1",
    model: "chat-default",
    prompt_id: "capital-verbose",
    status: "completed",
    total: 2,
    done: 2,
    failed: 0,
    created_at: "2026-10-26T04:00:00Z",
    input_tokens: 300,
    output_tokens: 180,
    average_latency_ms: 6000,
    score_aggregates: { correct: { avg: 0.5, count: 2 } },
    description: "Verbose prompt against the capitals set",
    metadata: { branch: "feat/verbose", commit: "a1b2c3" },
    run_scores: [
      {
        id: "s_run",
        name: "release-ready",
        value: 0,
        comment: "too wordy",
        source: "annotation",
      },
    ],
  },
  {
    id: "run_a",
    team_id: team.id,
    name: "city-only",
    dataset_id: "ds_1",
    model: "chat-default",
    prompt_id: "capital",
    status: "completed",
    total: 2,
    done: 2,
    failed: 0,
    created_at: "2026-10-26T03:00:00Z",
    input_tokens: 100,
    output_tokens: 40,
    average_latency_ms: 500,
    score_aggregates: { correct: { avg: 1, count: 2 } },
  },
];
const evaluators = [
  {
    id: "ev_1",
    team_id: team.id,
    name: "correct",
    judge_model: "chat-default",
    prompt: "Reference {{expected}} answer {{output}}",
    output: { data_type: "boolean" },
    version: 2,
  },
];

async function mock(
  page,
  { manage = true, play, oneTeam = false, runsOverride } = {},
) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.evals = true;
  config.features.eval_capture = true;
  if (play !== undefined)
    config.features.playground = config.features.chat_completions = play;
  config.permissions = [
    ...(config.permissions || []),
    "evals:read",
    ...(play ? ["playground:use"] : []),
    ...(manage
      ? ["evals:manage", "review_queues:manage", "reviews:annotate"]
      : []),
  ];
  // The session user's mentions inbox.
  const mentions = [
    {
      id: "cm_m1",
      team_id: team.id,
      target_type: "request",
      target_id: "req-live-1",
      content: `Is this right, @[Me](user:usr_${"c".repeat(32)})?`,
      author: "ana",
      created_at: "2026-10-27T09:00:00Z",
      read_at: null,
    },
    {
      id: "cm_m0",
      team_id: team.id,
      target_type: "prompt",
      target_id: "support-text",
      content: "Older note",
      author: "bruno",
      created_at: "2026-10-26T09:00:00Z",
      read_at: "2026-10-26T10:00:00Z",
    },
  ];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (path === "/evals/mentions/read") {
      const ids = req.postDataJSON().comment_ids || [];
      writes.push({ method: "POST", path, body: req.postDataJSON() });
      for (const m of mentions)
        if (!ids.length || ids.includes(m.id))
          m.read_at ||= "2026-10-27T10:00:00Z";
      return route.fulfill({ json: { updated: 1 } });
    }
    if (path === "/evals/mentions") {
      const unread = mentions.filter((m) => !m.read_at);
      return route.fulfill({
        json: {
          data: new URL(req.url()).searchParams.get("unread")
            ? unread
            : mentions,
          unread: unread.length,
        },
      });
    }
    if (req.method() !== "GET") {
      let body;
      try {
        body = req.postDataJSON();
      } catch {
        body = req.postData();
      }
      writes.push({
        method: req.method(),
        path,
        body,
        contentType: req.headers()["content-type"],
      });
      if (path.endsWith("/items/import"))
        return route.fulfill({ json: { imported: 2, items: [] } });
      if (path.endsWith("/items/from-captures"))
        return route.fulfill({ json: { added: 1, items: [] } });
      if (path === "/evals/evaluators/test")
        return route.fulfill({
          json: { value: 1, explanation: "same city", latency_ms: 120 },
        });
      return route.fulfill({
        status: 201,
        json: { ...runs[0], id: "run_new", name: "new" },
      });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/playground/catalog")
      data = playgroundCatalogFixture(
        config,
        new URL(req.url()).searchParams.get("team"),
      );
    else if (path === "/teams")
      data = { data: oneTeam ? fixtures.teams.slice(0, 1) : fixtures.teams };
    else if (path === "/evals/runs") data = { data: runsOverride || runs };
    else if (path === "/evals/score-configs")
      data = {
        data: [
          {
            id: "sc_1",
            team_id: team.id,
            name: "helpful",
            data_type: "boolean",
            description: "Did it help?",
            archived: false,
          },
          {
            id: "sc_2",
            team_id: team.id,
            name: "old-tone",
            data_type: "categorical",
            categories: ["kind", "rude"],
            category_values: [1, 0],
            archived: true,
          },
        ],
      };
    else if (path === "/evals/evaluators") data = { data: evaluators };
    else if (path === "/evals/datasets")
      data = {
        data: [
          {
            id: "ds_1",
            team_id: team.id,
            name: "capitals",
            item_count: 2,
            created_at: "2026-10-26T02:00:00Z",
          },
        ],
      };
    else if (path === "/evals/datasets/ds_1")
      data = {
        dataset: {
          id: "ds_1",
          team_id: team.id,
          name: "capitals",
          item_count: 0,
          created_at: "2026-10-26T02:00:00Z",
        },
        items: [],
      };
    else if (path === "/evals/captures/req-live-1")
      data = {
        capture: { request_id: "req-live-1", model: "chat-default" },
        content: {
          input: [{ role: "user", content: "Where is my order?" }],
          output: "It ships tomorrow.",
        },
      };
    else if (path === "/evals/capture-policies")
      data = {
        data: [
          {
            team_id: team.id,
            enabled: false,
            sample_rate: 0.5,
            models: ["chat-default"],
            retention_days: 30,
          },
        ],
      };
    else if (path === "/evals/captures")
      data = {
        data: [
          {
            request_id: "req-live-1",
            team_id: team.id,
            model: "chat-default",
            created_at: "2026-10-26T05:00:00Z",
            expires_at: "2026-11-02T05:00:00Z",
          },
        ],
      };
    else if (path === "/evals/runs/run_b")
      data = {
        run: runs[0],
        items: [
          {
            item_id: "fr",
            status: "completed",
            input: { country: "France" },
            expected_output: "Paris",
            output: "The Louvre is in Paris",
            latency_ms: 5000,
            scores: [
              {
                id: "s1",
                name: "correct",
                data_type: "boolean",
                value: 1,
                source: "eval",
                target_type: "run_item",
                target_id: "run_b/fr",
                comment: "names Paris",
              },
            ],
          },
        ],
      };
    else if (path === "/evals/runs/run_b/compare/run_a")
      data = {
        summary: {
          correct: { improved: 0, regressed: 1, unchanged: 1, changed: 0 },
        },
      };
    else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Evals", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName("Evals");
  return writes;
}

test("a run shows its description, metadata and run scores, and takes a score", async ({
  page,
}) => {
  const writes = await mock(page);
  await page
    .getByRole("button", { name: "Manage fun-fact", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Open run fun-fact", exact: true })
    .click();
  const overview = page.getByLabel("Run overview");
  await expect(overview).toContainText(
    "Verbose prompt against the capitals set",
  );
  await expect(overview.getByLabel("Run metadata")).toContainText(
    "branchfeat/verbose",
  );
  await expect(overview.getByLabel("Run scores")).toContainText(
    "release-ready 0 · too wordy",
  );
  await overview.getByLabel("Run score name").fill("cost-ok");
  await overview.getByLabel("Run score value").fill("abc");
  await expect(
    overview.getByRole("button", { name: "Score run" }),
  ).toBeDisabled();
  await overview.getByLabel("Run score value").fill("0.8");
  await overview.getByLabel("Run score comment").fill("under budget");
  await overview.getByRole("button", { name: "Score run" }).click();
  await expect
    .poll(() => writes.find((w) => w.path === "/evals/scores")?.body)
    .toEqual({
      team_id: team.id,
      name: "cost-ok",
      value: 0.8,
      data_type: "numeric",
      comment: "under budget",
      target: { type: "run", id: "run_b" },
    });
  // A name with a score config takes its type from the config.
  await overview.getByLabel("Run score name").fill("helpful");
  await overview.getByLabel("Run score value").fill("1");
  await overview.getByRole("button", { name: "Score run" }).click();
  await expect
    .poll(() => writes.filter((w) => w.path === "/evals/scores")[1]?.body)
    .toEqual({
      team_id: team.id,
      name: "helpful",
      value: 1,
      target: { type: "run", id: "run_b" },
    });
});

test("runs list scores and compare against a baseline shows regressions", async ({
  page,
}) => {
  await mock(page);
  const list = page.locator('[aria-label="Experiment results"]');
  await expect(list).toContainText("correct 0.50 (2)");
  await expect(list).toContainText("prompt capital-verbose");
  await page
    .getByRole("button", { name: "Manage fun-fact", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Open run fun-fact", exact: true })
    .click();
  await page.getByLabel("Baseline run").selectOption("run_a");
  await expect(page.locator('[aria-label="Comparison"]')).toContainText(
    "1 regressed",
  );
  await expect(page.locator('[aria-label="Run item fr"]')).toContainText(
    "correct: true",
  );
});

test("new experiment sends dataset, model, prompt and only the team's evaluators", async ({
  page,
}) => {
  const writes = await mock(page);
  await page.getByRole("button", { name: "New experiment" }).click();
  const form = formDialog(page, "New experiment");
  await form.getByLabel("Name").fill("new");
  await form.getByLabel("Prompt ID (optional)").fill("capital");
  await form.getByLabel("Use evaluator correct").check();
  await form.getByRole("button", { name: "Start" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0]).toMatchObject({
    method: "POST",
    path: "/evals/runs",
    body: {
      name: "new",
      dataset_id: "ds_1",
      model: "chat-default",
      prompt_id: "capital",
      evaluator_ids: ["ev_1"],
    },
  });
});

test("mentions inbox shows unread comments and marks them read", async ({
  page,
}) => {
  const writes = await mock(page);
  const tab = page.getByRole("tab", { name: /Mentions/ });
  await expect(tab).toHaveText("Mentions 1");
  await tab.click();
  const inbox = page.getByRole("region", { name: "Mentions" });
  await expect(inbox).toContainText("Is this right, @Me?");
  await expect(inbox.locator(".mention")).toHaveText("@Me");
  await expect(inbox).toContainText("Request req-live-1");
  await expect(inbox).not.toContainText("Older note");
  await inbox.getByLabel("Unread only").uncheck();
  await expect(inbox).toContainText("Older note");
  await inbox
    .getByRole("button", { name: "Manage mention by ana", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Mark comment by ana read", exact: true })
    .click();
  await expect(tab).toHaveText("Mentions 0");
  await expect(
    page.getByRole("button", { name: "Mark all read" }),
  ).toBeDisabled();
  expect(writes.find((w) => w.path === "/evals/mentions/read").body).toEqual({
    comment_ids: ["cm_m1"],
  });
});

test("score configs edit their description and come back from the archive", async ({
  page,
}) => {
  const writes = await mock(page);
  await page.getByRole("tab", { name: /Score configs/ }).click();
  const list = page.getByLabel("Score config results");
  await expect(list).toContainText("Did it help?");
  await expect(list).toContainText("old-tone · archived");
  await expect(list).toContainText("categorical: kind=1, rude=0");
  await list
    .getByRole("button", { name: "Manage helpful", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit description of helpful", exact: true })
    .click();
  await list
    .getByRole("textbox", { name: "Description of helpful", exact: true })
    .fill("Useful to the user");
  await list.getByRole("button", { name: "Save" }).click();
  await list
    .getByRole("button", { name: "Manage old-tone", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Unarchive old-tone", exact: true })
    .click();
  await list
    .getByRole("button", { name: "Manage helpful", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Archive helpful", exact: true })
    .click();
  // A categorical config with a number per label.
  await expect(formDialog(page, "New score config")).toHaveCount(0);
  await page
    .getByRole("button", { name: "New score config", exact: true })
    .click();
  const form = formDialog(page, "New score config");
  await form.getByLabel("Team").selectOption({ index: 1 });
  await form.getByLabel("Name").fill("tone");
  await form.getByLabel("Type").selectOption("categorical");
  await form.getByLabel(/Categories/).fill("kind=1, curt=0.5, rude=0");
  await form.getByRole("button", { name: "Create config" }).click();
  await expect
    .poll(() =>
      writes.map(
        (w) => `${w.method} ${w.path} ${JSON.stringify(w.body ?? null)}`,
      ),
    )
    .toEqual([
      'PATCH /evals/score-configs/sc_1 {"description":"Useful to the user"}',
      'PATCH /evals/score-configs/sc_2 {"archived":false}',
      "DELETE /evals/score-configs/sc_1 null",
      `POST /evals/score-configs {"team_id":"${team.id}","name":"tone","data_type":"categorical","categories":["kind","curt","rude"],"category_values":[1,0.5,0]}`,
    ]);
});

test("read-only roles see results without actions", async ({ page }) => {
  await mock(page, { manage: false });
  await expect(
    page.getByRole("button", { name: "New experiment" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Manage city-only" }),
  ).toBeVisible();
});

test("annotation saves typed scores with Ctrl+Enter and agreement shows kappa", async ({
  page,
}) => {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.evals = true;
  config.permissions = [
    ...(config.permissions || []),
    "evals:read",
    "evals:manage",
    "review_queues:manage",
    "reviews:annotate",
    "playground:use",
  ];
  const queue = {
    id: "queue_1",
    team_id: team.id,
    name: "review",
    description: "",
    score_names: ["human-correct"],
    assignees: [],
    pending: 1,
    completed: 0,
    can_annotate: true,
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ path, body: req.postData() ? req.postDataJSON() : null });
      if (path.endsWith("/next"))
        return route.fulfill({
          json: writes.filter((w) => w.path.endsWith("/complete")).length
            ? { item: null }
            : {
                item: { target_type: "request", target_id: "req-9" },
                content: {
                  input: [{ role: "user", content: "capital of France?" }],
                  output: "Paris",
                },
                score_configs: [
                  {
                    id: "sc1",
                    team_id: team.id,
                    name: "human-correct",
                    data_type: "boolean",
                  },
                ],
              },
        });
      return route.fulfill({ json: { stored: 1 } });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/playground/catalog")
      data = playgroundCatalogFixture(
        config,
        new URL(req.url()).searchParams.get("team"),
      );
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/evals/queues") data = { data: [queue] };
    else if (path === "/evals/scores")
      data = {
        data: [
          {
            id: "a",
            team_id: team.id,
            name: "correct",
            data_type: "boolean",
            value: 1,
            source: "eval",
            target_type: "request",
            target_id: "req-9",
            created_at: "2026-10-26T01:00:00Z",
          },
          {
            id: "b",
            team_id: team.id,
            name: "human-correct",
            data_type: "boolean",
            value: 1,
            source: "annotation",
            target_type: "request",
            target_id: "req-9",
            created_at: "2026-10-26T01:00:00Z",
          },
        ],
      };
    else if (path === "/evals/agreement")
      data = {
        pairs: 3,
        accuracy: 1,
        cohen_kappa: 1,
        macro_f1: 1,
        heatmap: {
          a_bins: [
            { lower: 0, upper: 0.5 },
            { lower: 0.5, upper: 1 },
          ],
          b_bins: [
            { lower: 0, upper: 0.5 },
            { lower: 0.5, upper: 1 },
          ],
          counts: [
            [1, 0],
            [0, 2],
          ],
        },
      };
    else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Evals", exact: true })
    .click();
  await page.getByRole("tab", { name: /Annotation/ }).click();
  await page
    .getByRole("button", { name: "Manage review", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Review review", exact: true })
    .click();
  const panel = formDialog(page, "Annotate");
  await expect(panel).toContainText("Paris");
  await panel.getByLabel("Score human-correct").selectOption("1");
  await panel.getByLabel("Score human-correct").press("Control+Enter");
  await expect
    .poll(() => writes.find((w) => w.path.endsWith("/complete"))?.body)
    .toEqual({
      target_type: "request",
      target_id: "req-9",
      scores: [{ name: "human-correct", value: 1 }],
    });
  await expect(panel).toContainText("Nothing left to review");
  await panel.getByRole("button", { name: "Close", exact: true }).click();
  await page.getByRole("tab", { name: /Analytics/ }).click();
  await page
    .getByText("Score agreement and calibration", { exact: true })
    .click();
  const agreement = page.locator('[aria-label="Score agreement"]');
  await agreement.getByLabel("Team").selectOption(team.id);
  await agreement.getByLabel("Score A").selectOption("correct");
  await agreement.getByLabel("Score B").selectOption("human-correct");
  await agreement.getByRole("button", { name: "Compare" }).click();
  await expect(page.locator('[aria-label="Agreement result"]')).toContainText(
    "Cohen's κ: 1.000",
  );
  await expect(page.locator('[aria-label="Agreement result"]')).toContainText(
    "Macro F1: 1.000",
  );
  // The heatmap: a count per cell, the fuller one marked.
  const heat = page.getByRole("figure", { name: "Agreement heatmap" });
  await expect(heat).toContainText("correct (rows) × human-correct (columns)");
  await expect(heat.locator("tbody td")).toHaveText(["1", "", "", "2"]);
  await expect(heat.locator("td.strong")).toHaveText("2");
  await expect(heat.locator("thead th").nth(2)).toHaveText("0.5–1");
});

test("a reviewer corrects the output with a diff and keeps a comment thread", async ({
  page,
}) => {
  const writes = [];
  let comments = [
    {
      id: "cm_1",
      content: "Check the tone too.",
      author: "ana",
      created_at: "2026-10-27T08:00:00Z",
    },
  ];
  const config = structuredClone(fixtures.config);
  config.features.evals = true;
  config.features.playground = true;
  config.features.chat_completions = true;
  config.permissions = [
    ...(config.permissions || []),
    "evals:read",
    "evals:manage",
    "review_queues:manage",
    "reviews:annotate",
    "playground:use",
  ];
  const queue = {
    id: "queue_1",
    team_id: team.id,
    name: "review",
    description: "",
    score_names: ["human-correct"],
    assignees: [],
    pending: 1,
    completed: 0,
    can_annotate: true,
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      const body = req.postData() ? req.postDataJSON() : null;
      writes.push({ method: req.method(), path, body });
      if (path.endsWith("/next"))
        return route.fulfill({
          json: {
            item: { target_type: "request", target_id: "req-9" },
            content: {
              input: [
                { role: "system", content: "Answer in one sentence." },
                { role: "user", content: "capital of Japan?" },
              ],
              model: config.models[0].id,
              output: "The capital is Tokyo.",
            },
            score_configs: [],
          },
        });
      if (path === "/evals/comments") {
        comments = [
          ...comments,
          {
            id: "cm_2",
            content: body.content,
            author: "me",
            created_at: "2026-10-27T09:00:00Z",
          },
        ];
        return route.fulfill({ status: 201, json: comments.at(-1) });
      }
      if (req.method() === "DELETE" && path.startsWith("/evals/comments/")) {
        comments = comments.filter((c) => !path.endsWith(c.id));
        return route.fulfill({ status: 204, body: "" });
      }
      return route.fulfill({ status: 201, json: { id: "corr_1" } });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/playground/catalog")
      data = playgroundCatalogFixture(
        config,
        new URL(req.url()).searchParams.get("team"),
      );
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/evals/queues") data = { data: [queue] };
    else if (path === "/evals/comments") {
      expect(Object.fromEntries(url.searchParams)).toEqual({
        team_id: team.id,
        target_type: "request",
        target_id: "req-9",
      });
      data = { data: comments };
    } else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Evals", exact: true })
    .click();
  await page.getByRole("tab", { name: /Annotation/ }).click();
  await page
    .getByRole("button", { name: "Manage review", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Review review", exact: true })
    .click();
  const fix = page.locator('[aria-label="Corrected output"]');
  // The editor starts from the original answer; nothing to save yet.
  await expect(fix.getByLabel("Corrected output text")).toHaveValue(
    "The capital is Tokyo.",
  );
  await expect(
    fix.getByRole("button", { name: "Save correction" }),
  ).toBeDisabled();
  await fix
    .getByLabel("Corrected output text")
    .fill("The capital is Tokyo, Japan.");
  await fix.getByLabel("Show diff").check();
  await expect(fix.locator("del")).toHaveText("Tokyo.");
  await expect(fix.locator("ins")).toHaveText("Tokyo, Japan.");
  await fix.getByRole("button", { name: "Save correction" }).click();
  await expect
    .poll(() => writes.find((w) => w.path === "/evals/scores")?.body)
    .toEqual({
      team_id: team.id,
      name: "output",
      data_type: "correction",
      string_value: "The capital is Tokyo, Japan.",
      target: { type: "request", id: "req-9" },
    });
  await expect(fix).toContainText("Saved");
  // Comments: the thread loads, Ctrl+Enter posts without submitting the
  // queue form, and a comment can be removed.
  const thread = page.locator('[aria-label="Comments"]');
  await expect(thread).toContainText("Check the tone too.");
  await thread.getByLabel("New comment").fill("Corrected the country.");
  await thread.getByLabel("New comment").press("Control+Enter");
  await expect(thread).toContainText("Corrected the country.");
  expect(writes.some((w) => w.path.endsWith("/complete"))).toBe(false);
  await expect(thread.getByLabel("New comment")).toHaveValue("");
  await thread.getByRole("button", { name: "Delete comment by ana" }).click();
  await expect(thread).not.toContainText("Check the tone too.");
  // Open in Playground: the conversation arrives once, with
  // its system prompt, and the last user turn waits in the prompt box.
  await formDialog(page, "Annotate")
    .getByRole("button", { name: "Open in Playground" })
    .click();
  await expect(page).toHaveURL(/#\/playground$/);
  await expect(
    page.getByRole("status").filter({ hasText: "Loaded from req-9" }),
  ).toBeVisible();
  await openPlaygroundSettings(page);
  await expect(page.locator("#playground-system")).toHaveValue(
    "Answer in one sentence.",
  );
  await expect(page.locator("#playground-prompt")).toHaveValue(
    "capital of Japan?",
  );
  expect(
    await page.evaluate(
      () =>
        Object.keys(sessionStorage).find((k) => k.includes("handoff")) ?? null,
    ),
  ).toBeNull();
  await page.goBack();
  await page.getByRole("tab", { name: /Annotation/ }).click();
  // On a phone the review fits the screen.
  await page.setViewportSize({ width: 390, height: 844 });
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          document.documentElement.scrollWidth -
          document.documentElement.clientWidth,
      ),
    )
    .toBe(0);
});

test("queues: sessions show their turns, items are managed and assignees edited", async ({
  page,
}) => {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.evals = true;
  config.admin_role = "admin";
  config.permissions = [
    ...(config.permissions || []),
    "evals:read",
    "evals:manage",
    "review_queues:manage",
    "reviews:annotate",
  ];
  const users = [
    {
      id: "u_ana",
      name: "Ana",
      role: "team_admin",
      team_ids: [team.id],
      version: 1,
      created_at: "2026-10-01T00:00:00Z",
    },
    {
      id: "u_out",
      name: "Outsider",
      role: "team_admin",
      team_ids: ["elsewhere"],
      version: 1,
      created_at: "2026-10-01T00:00:00Z",
    },
  ];
  const conversations = {
    id: "queue_c",
    team_id: team.id,
    name: "conversations",
    description: "Judge the whole conversation",
    score_names: ["human-correct"],
    assignees: [],
    pending: 2,
    completed: 1,
    can_annotate: true,
  };
  const locked = {
    ...conversations,
    id: "queue_l",
    name: "legal",
    description: "",
    assignees: ["u_ana"],
    can_annotate: false,
  };
  let items = [
    {
      target_type: "session",
      target_id: "conv-1",
      status: "pending",
      locked_by: "u_ana",
      created_at: "2026-10-26T01:00:00Z",
    },
    {
      target_type: "request",
      target_id: "req-2",
      status: "pending",
      created_at: "2026-10-26T01:01:00Z",
    },
    {
      target_type: "request",
      target_id: "req-1",
      status: "completed",
      completed_by: "u_ana",
      created_at: "2026-10-26T00:59:00Z",
    },
  ];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({
        method: req.method(),
        path,
        query: url.search,
        body: req.postData() ? req.postDataJSON() : null,
      });
      if (req.method() === "DELETE") {
        items = items.filter(
          (i) => i.target_id !== url.searchParams.get("target_id"),
        );
        return route.fulfill({ status: 204 });
      }
      if (path.endsWith("/next"))
        return route.fulfill({
          json: {
            item: { target_type: "session", target_id: "conv-1" },
            content: {
              summary: {
                requests: 3,
                errors: 0,
                duration_ms: 4200,
                input_tokens: 90,
                output_tokens: 40,
                models: ["chat-default"],
              },
              requests: 3,
              turns: [
                {
                  request_id: "t1",
                  model: "chat-default",
                  input: [{ role: "user", content: "first question" }],
                  output: "first answer",
                },
                {
                  request_id: "t2",
                  model: "chat-default",
                  input: [{ role: "user", content: "second question" }],
                  output: "second answer",
                },
              ],
            },
            score_configs: [
              {
                id: "sc1",
                team_id: team.id,
                name: "human-correct",
                data_type: "boolean",
              },
            ],
          },
        });
      if (path.endsWith("/items")) return route.fulfill({ json: { added: 1 } });
      return route.fulfill({ json: conversations });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/playground/catalog")
      data = playgroundCatalogFixture(
        config,
        new URL(req.url()).searchParams.get("team"),
      );
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/users") data = { data: users };
    else if (path === "/evals/queues") data = { data: [conversations, locked] };
    else if (path === "/evals/queues/queue_c/items") {
      const status = url.searchParams.get("status");
      data = { data: items.filter((i) => !status || i.status === status) };
    } else if (path === "/evals/score-configs")
      data = {
        data: [
          {
            id: "sc1",
            team_id: team.id,
            name: "human-correct",
            data_type: "boolean",
          },
        ],
      };
    else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Evals", exact: true })
    .click();
  await page.getByRole("tab", { name: /Annotation/ }).click();
  const list = page.locator('[aria-label="Queue results"]');
  await expect(list).toContainText("Judge the whole conversation");
  await expect(list).toContainText("Assigned to Ana");
  // An assigned queue is not offered to someone else.
  await expect(page.getByRole("button", { name: "Review legal" })).toHaveCount(
    0,
  );

  await (
    await openManage(page, "conversations")
  )
    .getByRole("button", { name: "Review conversations", exact: true })
    .click();
  const panel = formDialog(page, "Annotate");
  await expect(panel.locator('[aria-label="Session"]')).toContainText(
    "3 requests",
  );
  await expect(panel).toContainText("2 of 3 turns captured");
  await expect(panel.locator(".evals-turns > li")).toHaveCount(2);
  await expect(panel.locator(".evals-turns > li").nth(1)).toContainText(
    "second answer",
  );
  await panel.getByRole("button", { name: "Close", exact: true }).click();

  await (
    await openManage(page, "conversations")
  )
    .getByRole("button", { name: "Items of conversations", exact: true })
    .click();
  const manage = formDialog(page, "Queue items");
  await expect(manage).toContainText("in review by Ana");
  await expect(manage.getByRole("button", { name: /^Remove/ })).toHaveCount(2);
  await manage.getByRole("button", { name: "Remove req-2" }).click();
  await expect
    .poll(() => writes.find((w) => w.method === "DELETE")?.query)
    .toBe("?target_type=request&target_id=req-2");
  await manage.getByLabel("Item status").selectOption("completed");
  await expect(manage).toContainText("done by Ana");
  await expect(manage.getByRole("button", { name: /^Remove/ })).toHaveCount(0);
  await manage.getByLabel("Target type").selectOption("session");
  await manage.getByLabel("Targets, one per line").fill("conv-7\nconv-8");
  await manage.getByRole("button", { name: "Add to conversations" }).click();
  await expect
    .poll(
      () =>
        writes.find((w) => w.method === "POST" && w.path.endsWith("/items"))
          ?.body,
    )
    .toEqual({
      targets: [
        { type: "session", id: "conv-7" },
        { type: "session", id: "conv-8" },
      ],
    });

  await manage.getByRole("button", { name: "Close", exact: true }).click();
  await (
    await openManage(page, "conversations")
  )
    .getByRole("button", { name: "Edit conversations", exact: true })
    .click();
  const form = formDialog(page, /^(New queue|Edit .+)$/);
  const assignees = form.locator('[aria-label="Queue assignees"]');
  // Only people who can annotate for the team are offered.
  await expect(assignees).toContainText("Ana");
  await expect(assignees).not.toContainText("Outsider");
  await assignees.getByLabel("Ana").check();
  await form.getByLabel("Description").fill("Tone and facts");
  await form.getByRole("button", { name: "Save queue" }).click();
  await expect
    .poll(() => writes.find((w) => w.method === "PUT"))
    .toEqual({
      method: "PUT",
      path: "/evals/queues/queue_c",
      query: "",
      body: {
        name: "conversations",
        description: "Tone and facts",
        score_names: ["human-correct"],
        assignees: ["u_ana"],
      },
    });
});

test("a CSV file imports dataset items as one text/csv request", async ({
  page,
}) => {
  const writes = await mock(page);
  await page.getByRole("tab", { name: /Datasets/ }).click();
  await page
    .getByRole("button", { name: "Manage capitals", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Open dataset capitals", exact: true })
    .click();
  const csv = 'input,expected_output\n"{""country"":""France""}",Paris\n';
  await page.getByLabel("Import CSV").setInputFiles({
    name: "items.csv",
    mimeType: "text/csv",
    buffer: Buffer.from(csv),
  });
  await expect(page.getByText("2 items imported")).toBeVisible();
  const sent = writes.find((w) => w.path.endsWith("/items/import"));
  expect(sent.path).toBe("/evals/datasets/ds_1/items/import");
  expect(sent.contentType).toBe("text/csv");
  expect(sent.body).toBe(csv);
});

test("selected captures are added to a dataset of the same team", async ({
  page,
}) => {
  const writes = await mock(page);
  await page.getByRole("tab", { name: /Captures/ }).click();
  const add = page.getByRole("button", { name: "Add to dataset", exact: true });
  await expect(add).toBeDisabled();
  await page.getByLabel("Select capture req-live-1").check();
  await page.getByLabel("Target dataset").selectOption("ds_1");
  await page.getByLabel("Captured answer as expected output").uncheck();
  await add.click();
  await expect(page.getByText("1 captures added to the dataset")).toBeVisible();
  const sent = writes.find((w) => w.path.endsWith("/items/from-captures"));
  expect(sent.path).toBe("/evals/datasets/ds_1/items/from-captures");
  expect(sent.body).toEqual({
    request_ids: ["req-live-1"],
    include_output: false,
  });
});

test("a capture opens in the Playground, and only with the Playground on", async ({
  page,
}) => {
  await mock(page, { play: false });
  await page.getByRole("tab", { name: /Captures/ }).click();
  await expect(page.getByLabel("Select capture req-live-1")).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Open req-live-1 in Playground" }),
  ).toHaveCount(0);
  await page.unrouteAll();
  await mock(page, { play: true });
  await page.getByRole("tab", { name: /Captures/ }).click();
  await page
    .getByRole("button", { name: "Manage req-live-1", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Open req-live-1 in Playground", exact: true })
    .click();
  await expect(page).toHaveURL(/#\/playground$/);
  await expect(
    page.getByRole("status").filter({ hasText: "Loaded from req-live-1" }),
  ).toBeVisible();
  await expect(page.locator("#playground-prompt")).toHaveValue(
    "Where is my order?",
  );
});

for (const width of [1440, 390])
  test(`Playground handoffs never read storage and cancel on reload at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    await mock(page, { play: true });
    await page.evaluate(() => {
      sessionStorage.setItem(
        "planted.playground.handoff",
        JSON.stringify({
          model: "chat-default",
          system: "Legacy private system",
          messages: [],
          prompt: "Legacy private prompt",
          source: "legacy-owner",
        }),
      );
    });
    await page.goto("/ui/#/playground");
    await expect(page.locator("#playground-prompt")).toHaveValue("");
    await openPlaygroundSettings(page);
    await expect(page.locator("#playground-system")).toHaveValue("");
    await expect(
      page.getByRole("status").filter({ hasText: "Loaded from" }),
    ).toHaveCount(0);
    expect(
      await page.evaluate(() =>
        sessionStorage.getItem("planted.playground.handoff"),
      ),
    ).toContain("Legacy private prompt");
    // The authorized path still works, but a reload deliberately cancels it.
    await mock(page, { play: true });
    await page.getByRole("tab", { name: /Captures/ }).click();
    await page
      .getByRole("button", { name: "Manage req-live-1", exact: true })
      .click();
    await page
      .getByRole("button", {
        name: "Open req-live-1 in Playground",
        exact: true,
      })
      .click();
    await expect(page.locator("#playground-prompt")).toHaveValue(
      "Where is my order?",
    );
    await page.reload();
    await expect(page.locator("#playground-prompt")).toHaveValue("");
    await openPlaygroundSettings(page);
    await expect(page.locator("#playground-system")).toHaveValue("");
    await expect(
      page.getByRole("status").filter({ hasText: "Loaded from" }),
    ).toHaveCount(0);
    expect(
      await page.evaluate(() =>
        sessionStorage.getItem("planted.playground.handoff"),
      ),
    ).toContain("Legacy private prompt");
    expect(
      await page.evaluate(
        () =>
          document.documentElement.scrollWidth >
          document.documentElement.clientWidth,
      ),
    ).toBe(false);
  });

test("a capture finishing while logout is pending cannot navigate or restore its content", async ({
  page,
}) => {
  await mock(page, { play: true });
  await page.getByRole("tab", { name: /Captures/ }).click();
  let startCapture, finishCapture, startLogout, finishLogout;
  const captureStarted = new Promise((resolve) => {
    startCapture = resolve;
  });
  const captureRelease = new Promise((resolve) => {
    finishCapture = resolve;
  });
  const logoutStarted = new Promise((resolve) => {
    startLogout = resolve;
  });
  const logoutRelease = new Promise((resolve) => {
    finishLogout = resolve;
  });
  await page.route(
    "**/api/v1/admin/evals/captures/req-live-1?team=*",
    async (route) => {
      startCapture();
      await captureRelease;
      await route.fulfill({
        json: {
          content: {
            input: [
              { role: "system", content: "Old owner's system" },
              { role: "user", content: "Old owner's question" },
            ],
          },
        },
      });
    },
  );
  await page.route("**/api/v1/admin/logout", async (route) => {
    startLogout();
    await logoutRelease;
    await route.fulfill({ json: {} });
  });
  try {
    await page
      .getByRole("button", { name: "Manage req-live-1", exact: true })
      .click();
    await page
      .getByRole("button", {
        name: "Open req-live-1 in Playground",
        exact: true,
      })
      .click();
    await captureStarted;
    await page.getByRole("button", { name: "Sign out", exact: true }).click();
    await logoutStarted;
    await expect(page.locator(".app-shell")).toHaveCount(0);
    const response = page.waitForResponse((r) =>
      r.url().includes("/evals/captures/req-live-1?team="),
    );
    finishCapture();
    await (await response).finished();
    // Drain the response handler and its React work, without a timing sleep.
    await page.evaluate(
      () => new Promise((resolve) => requestAnimationFrame(resolve)),
    );
    expect(new URL(page.url()).hash).not.toBe("#/playground");
    expect(
      await page.evaluate(
        () =>
          Object.keys(sessionStorage).find((k) => k.includes("handoff")) ??
          null,
      ),
    ).toBeNull();
    finishLogout();
    await expect(page.getByLabel("Console access token")).toBeVisible();
    await page.goto("/ui/#/playground");
    await page.reload();
    await expect(page.locator("#playground-prompt")).toHaveValue("");
    await openPlaygroundSettings(page);
    await expect(page.locator("#playground-system")).toHaveValue("");
  } finally {
    finishCapture();
    finishLogout();
  }
});

test("leaving the capture source cancels its pending handoff without changing identity", async ({
  page,
}) => {
  await mock(page, { play: true });
  await page.getByRole("tab", { name: /Captures/ }).click();
  let started, release;
  const seen = new Promise((resolve) => {
    started = resolve;
  });
  const proceed = new Promise((resolve) => {
    release = resolve;
  });
  await page.route(
    "**/api/v1/admin/evals/captures/req-live-1?team=*",
    async (route) => {
      started();
      await proceed;
      await route.fulfill({
        json: {
          content: {
            input: [
              { role: "system", content: "Cancelled system" },
              { role: "user", content: "Cancelled prompt" },
            ],
          },
        },
      });
    },
  );
  try {
    await page
      .getByRole("button", { name: "Manage req-live-1", exact: true })
      .click();
    await page
      .getByRole("button", {
        name: "Open req-live-1 in Playground",
        exact: true,
      })
      .click();
    await seen;
    await page.evaluate(() => {
      window.location.hash = "#/playground";
    });
    await expect(page.locator("#playground-prompt")).toHaveValue("");
    const response = page.waitForResponse((r) =>
      r.url().includes("/evals/captures/req-live-1?team="),
    );
    release();
    await (await response).finished();
    await page.evaluate(
      () => new Promise((resolve) => requestAnimationFrame(resolve)),
    );
    await expect(page.locator("#playground-prompt")).toHaveValue("");
    await openPlaygroundSettings(page);
    await expect(page.locator("#playground-system")).toHaveValue("");
    await expect(
      page.getByRole("status").filter({ hasText: "Loaded from" }),
    ).toHaveCount(0);
    expect(
      await page.evaluate(
        () =>
          Object.keys(sessionStorage).find((k) => k.includes("handoff")) ??
          null,
      ),
    ).toBeNull();
  } finally {
    release();
  }
});

for (const width of [1440, 390])
  test(`failed sign-out clears captured content and reports server uncertainty at ${width}px`, async ({
    page,
  }, info) => {
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.setViewportSize({ width, height: 900 });
    await mock(page, { play: true });
    await page.getByRole("tab", { name: /Captures/ }).click();
    await page
      .getByRole("button", { name: "Manage req-live-1", exact: true })
      .click();
    await page
      .getByRole("button", {
        name: "Open req-live-1 in Playground",
        exact: true,
      })
      .click();
    await expect(page.locator("#playground-prompt")).toHaveValue(
      "Where is my order?",
    );
    await page.route("**/api/v1/admin/logout", (route) =>
      route.fulfill({
        status: 503,
        json: { error: { message: "synthetic unavailable" } },
      }),
    );
    const navigation = page.getByRole("button", {
      name: "Open navigation",
      exact: true,
    });
    await page.locator(".app-shell").waitFor();
    if (await navigation.isVisible()) await navigation.click();
    await page.getByRole("button", { name: "Sign out", exact: true }).click();
    await expect(page.getByLabel("Console access token")).toBeVisible();
    await expect(page.getByRole("alert")).toHaveText(
      "The sign-out request failed. This tab was cleared, but the server session may still be active.",
    );
    await expect(page.locator("#playground-prompt")).toHaveCount(0);
    expect(
      await page.evaluate(
        () =>
          Object.keys(sessionStorage).find((k) => k.includes("handoff")) ??
          null,
      ),
    ).toBeNull();
    expect(
      await page.evaluate(
        () =>
          document.documentElement.scrollWidth >
          document.documentElement.clientWidth,
      ),
    ).toBe(false);
    await page.screenshot({ path: info.outputPath("logout-failure.png") });
    expect(errors).toEqual([]);
  });

// The owner reported broken layouts in the Evals menu. Every tab fits
// a phone, the tabs are the size of the rest of the console, a capture row
// keeps its checkbox, request, team, model, expiry and action on one line,
// and a button of a form grid keeps its own height.
test("every Evals tab fits a phone and the Live and Analytics tabs are laid out", async ({
  page,
}) => {
  await mock(page);
  const tablist = page.getByRole("tablist", { name: "Evals sections" });
  await expect(tablist).toBeVisible();
  const tabs = tablist.getByRole("tab");
  const ids = await tabs.evaluateAll((items) =>
    items.map((tab) => tab.dataset.tab),
  );
  expect(ids.length).toBeGreaterThan(5);
  const tabSize = await tabs
    .first()
    .evaluate((e) => parseFloat(getComputedStyle(e).fontSize));
  expect(tabSize).toBeLessThanOrEqual(13);
  for (const width of [1440, 390]) {
    await page.setViewportSize({ width, height: 900 });
    for (const id of ids) {
      const tab = await selectStripTab(tablist, id);
      await expect(tab).toHaveAttribute("aria-selected", "true");
      const [scroll, client] = await page.evaluate(() => [
        document.documentElement.scrollWidth,
        document.documentElement.clientWidth,
      ]);
      expect(scroll, `${id} at ${width}px`).toBeLessThanOrEqual(client);
    }
  }
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.getByRole("tab", { name: /Captures/ }).click();
  const row = page.locator('[aria-label="Captures"] .capture-row').first();
  await expect(row).toBeVisible();
  const tops = await row
    .locator(":scope > *")
    .evaluateAll((els) =>
      els.map((e) =>
        Math.round(
          e.getBoundingClientRect().top + e.getBoundingClientRect().height / 2,
        ),
      ),
    );
  expect(Math.max(...tops) - Math.min(...tops)).toBeLessThan(20);
  await page.getByRole("tab", { name: /Analytics/ }).click();
  await openFold(page, "Score agreement and calibration");
  const compare = page.getByRole("button", { name: "Compare", exact: true });
  await expect(compare).toBeVisible();
  expect((await compare.boundingBox()).height).toBeLessThan(50);
  // The list tools (the filters among them) are drawn only for a list that
  // has rows; an empty list shows them just while its first page loads. The
  // default fixtures have no score, so this check used to read the filter in
  // that loading window and timed out whenever the page loaded first.
  // One score makes the filter a settled part of the page.
  await page.route("**/api/v1/admin/evals/scores**", (route) =>
    route.fulfill({
      json: {
        data: [
          {
            id: "score_layout",
            team_id: team.id,
            name: "correct",
            data_type: "boolean",
            value: 1,
            source: "eval",
            target_type: "request",
            target_id: "req-9",
            created_at: "2026-10-26T01:00:00Z",
          },
        ],
      },
    }),
  );
  await page.getByRole("tab", { name: /Scores/ }).click();
  const scores = page.getByLabel("Score results");
  // The page has loaded: the row is there, and the tools stayed.
  await expect(scores.getByText("req-9").first()).toBeVisible();
  const filter = page.getByLabel("Score name", { exact: true });
  await expect(filter).toBeVisible();
  expect(
    await filter.evaluate((e) => getComputedStyle(e).backgroundColor),
  ).not.toBe("rgb(255, 255, 255)");
});

// The run detail controls take the console's field style and its text
// the console's size.
test("the run detail has styled fields and small text", async ({ page }) => {
  await mock(page);
  await page
    .getByRole("button", { name: "Manage fun-fact", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Open run fun-fact", exact: true })
    .click();
  const field = page.getByLabel("Run score name");
  expect(
    await field.evaluate((e) => getComputedStyle(e).backgroundColor),
  ).not.toBe("rgb(255, 255, 255)");
  const item = page.getByLabel(/^Run item /).first();
  expect(
    await item.evaluate((e) => parseFloat(getComputedStyle(e).fontSize)),
  ).toBeLessThanOrEqual(13);
  const baseline = page.getByLabel("Baseline run");
  expect(
    await baseline.evaluate((e) => getComputedStyle(e).backgroundColor),
  ).not.toBe("rgb(255, 255, 255)");
});

// Picking a team in the capture policy form shows that team's saved
// policy; the form used to keep its defaults (10%, 14 days, on), so saving
// without reading silently replaced the real policy.
test("the capture policy form loads the saved policy of the chosen team", async ({
  page,
}) => {
  await mock(page);
  await page.getByRole("tab", { name: /Captures/ }).click();
  await page.getByText("Capture policies", { exact: true }).click();
  await expect(page.getByLabel("Capture policies")).toContainText("50.0%");
  await page.getByRole("button", { name: "Edit capture policy" }).click();
  const form = formDialog(page, "Capture policy");
  await form.getByLabel("Team").selectOption(team.id);
  await expect(form.getByLabel(/^Sample rate/)).toHaveValue("0.5");
  await expect(form.getByLabel(/^Retention/)).toHaveValue("30");
  await expect(form.getByLabel("Capture enabled")).not.toBeChecked();
  await expect(form.getByLabel(/^Models/)).toHaveValue("chat-default");
});

// The capture policy takes the models the API accepts.
test("the capture policy form sends its models", async ({ page }) => {
  const writes = await mock(page);
  await page.getByRole("tab", { name: /Captures/ }).click();
  await page.getByText("Capture policies", { exact: true }).click();
  await expect(page.getByLabel("Capture policies")).toContainText("50.0%");
  await page.getByRole("button", { name: "Edit capture policy" }).click();
  const form = formDialog(page, "Capture policy");
  await form.getByLabel("Team").selectOption(team.id);
  await form.getByLabel(/^Models/).fill("chat-default, chat-alt");
  await form.getByRole("button", { name: "Save policy" }).click();
  await expect
    .poll(() => writes.find((w) => w.method === "PUT")?.body)
    .toEqual({
      enabled: false,
      sample_rate: 0.5,
      retention_days: 30,
      models: ["chat-default", "chat-alt"],
    });
});

// With exactly one team the team (and its only evaluator) is chosen.
test("a single team and a single score are chosen for the operator", async ({
  page,
}) => {
  await mock(page, { oneTeam: true });
  await page.getByRole("tab", { name: /Captures/ }).click();
  await page.getByText("Capture policies", { exact: true }).click();
  await page.getByRole("button", { name: "Edit capture policy" }).click();
  await expect(
    formDialog(page, "Capture policy").getByLabel("Team"),
  ).toHaveValue(team.id);
  await formDialog(page, "Capture policy")
    .getByRole("button", { name: "Close" })
    .click();
  await page.getByRole("tab", { name: /Analytics/ }).click();
  await expect(page.getByLabel("Analytics team")).toHaveValue(team.id);
});

// An API run that linked 1 of the dataset's 4 items is not a finished
// "1/1".
test("a partial API run says how many of the dataset's items it linked", async ({
  page,
}) => {
  await mock(page, {
    runsOverride: [
      {
        id: "run_api",
        team_id: team.id,
        name: "ci-partial",
        dataset_id: "ds_1",
        model: "",
        origin: "api",
        status: "completed",
        total: 1,
        done: 1,
        failed: 0,
        dataset_items: 4,
        created_at: "2026-10-26T04:00:00Z",
        input_tokens: 0,
        output_tokens: 0,
      },
    ],
  });
  const row = page.getByRole("button", { name: "Manage ci-partial" });
  await expect(row).toBeVisible();
  await expect(page.getByText("1 of 4 items linked")).toBeVisible();
  await expect(page.getByText("incomplete")).toBeVisible();
});

// A list's tools (filters, columns, export) wait for its first page.
// Before, they were drawn while the page loaded and vanished when it arrived
// empty. Once the page is here they show when the list has rows or a filter
// is set, so a filter that matches nothing can still be seen and cleared.
for (const width of [1440, 390]) {
  test(`an empty list never flashes its tools at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    await mock(page);
    // The first page of scores is held back so the loading state is in view.
    let release;
    const held = new Promise((resolve) => (release = resolve));
    await page.route("**/api/v1/admin/evals/scores**", async (route) => {
      await held;
      await route.fulfill({ json: { data: [] } });
    });
    await page.getByRole("tab", { name: /Scores/ }).click();
    const tools = page.getByLabel("Score list tools");
    await expect(page.getByText("Loading…")).toBeVisible();
    await expect(tools).toHaveCount(0);
    await expect(page.getByLabel("Score name", { exact: true })).toHaveCount(0);
    release();
    await expect(page.getByText("No scores yet").first()).toBeVisible();
    await expect(page.getByText("Loading…")).toHaveCount(0);
    await expect(tools).toHaveCount(0);
  });

  test(`a filter that matches nothing keeps the list tools at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    await mock(page);
    const score = {
      id: "score_tools",
      team_id: team.id,
      name: "correct",
      data_type: "boolean",
      value: 1,
      source: "eval",
      target_type: "request",
      target_id: "req-9",
      created_at: "2026-10-26T01:00:00Z",
    };
    // The server filters by exact name, as the gateway does.
    await page.route("**/api/v1/admin/evals/scores**", (route) => {
      const name = new URL(route.request().url()).searchParams.get("name");
      return route.fulfill({
        json: { data: !name || name === score.name ? [score] : [] },
      });
    });
    await page.getByRole("tab", { name: /Scores/ }).click();
    const tools = page.getByLabel("Score list tools");
    const filter = tools.getByLabel("Score name", { exact: true });
    const list = page.getByLabel("Score results");
    // With rows, the tools arrive with the first page.
    await expect(list.getByText("req-9").first()).toBeVisible();
    await expect(filter).toBeVisible();
    await filter.fill("no-such-score");
    await expect(page.getByText("No row matches these filters.")).toBeVisible();
    // The filter the user set is still there to read and to change.
    await expect(tools).toBeVisible();
    await expect(filter).toHaveValue("no-such-score");
    await expect(page.getByText("No scores yet")).toHaveCount(0);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - window.innerWidth,
      ),
    ).toBeLessThanOrEqual(0);
    await page.getByRole("button", { name: "Clear filters" }).click();
    await expect(list.getByText("req-9").first()).toBeVisible();
    await expect(filter).toHaveValue("");
  });
}
