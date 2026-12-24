import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { openFold } from "./fixtures.mjs";
import { fixtures } from "./fixtures.mjs";

// The audited reveal in the request details and the global
// administrator's capture page. What a session reads follows the
// content permissions of its role; the list says the level a reveal would
// show (received, sent, text or structure).

const record = {
  id: "cc_0123456789abcdef0123456789abcdef",
  request_id: fixtures.event.request_id,
  team_id: fixtures.event.team,
  key_id: fixtures.event.key_id,
  model: "chat-default",
  operation: "chat",
  status: 200,
  captured: "both",
  stream: false,
  request_bytes: 80,
  response_bytes: 120,
  request_truncated: false,
  response_truncated: false,
  output_blocked: false,
  occurred_at: fixtures.event.at,
  expires_at: "2030-01-01T00:00:00Z",
};

// A record kept for audit and
// evaluation, with a sent view the guardrails rewrote.
const viewsRecord = {
  ...record,
  request_view: "both",
  purposes: ["audit", "evaluation"],
  sent_bytes: 70,
  sent_truncated: false,
};
const migrated = [
  {
    team_id: fixtures.event.team,
    outcome: "merged",
    folded_at: fixtures.event.at,
    detail: {
      content_source: "console",
      eval_enabled: true,
      eval_sample_rate: 0.25,
      eval_retention_days: 14,
      eval_models: [],
      evaluation_limits: {
        sample_rate: 0.25,
        retention_days: 14,
        operations: ["chat"],
        models: ["model-with-a-long-alias-0123456789abcdef"],
      },
    },
  },
  {
    team_id: "team-with-a-long-identifier-0123456789abcdef0123456789",
    outcome: "kept_audit",
    folded_at: fixtures.event.at,
    detail: {
      reason:
        "the content policy captures only the request; evaluation needs both sides and the fold never widens a policy",
      content_source: "yaml",
      eval_enabled: true,
      eval_sample_rate: 1,
      eval_retention_days: 30,
      eval_models: [],
    },
  },
];

// The ladder of the built-in roles, as GET /content-capture answers it.
const ladder = [
  {
    role: "admin",
    scope: "every team",
    permissions: [
      "content_structure:read",
      "content_sent:read",
      "content_reasoning:read",
      "content_media:read",
      "content_received:read",
    ],
  },
  {
    role: "org_admin",
    scope: "teams of its organization",
    permissions: [
      "content_structure:read",
      "content_sent:read",
      "content_reasoning:read",
      "content_media:read",
      "content_received:read",
    ],
  },
  {
    role: "team_admin",
    scope: "own teams",
    permissions: [
      "content_structure:read",
      "content_sent:read",
      "content_reasoning:read",
      "content_media:read",
    ],
  },
  {
    role: "operator",
    scope: "every team",
    permissions: ["content_structure:read"],
  },
  {
    role: "team_viewer",
    scope: "own teams",
    permissions: ["content_structure:read"],
  },
  { role: "user", scope: "own teams", permissions: ["content_structure:read"] },
  {
    role: "viewer",
    scope: "every team",
    permissions: ["content_structure:read"],
  },
];

async function setup(
  page,
  {
    reader,
    width = 1440,
    rotation,
    views = false,
    evals = false,
    same = false,
    // Extension: the level the list reports for the record, the
    // reveal's answer when it is not the whole record, and the media store.
    level = "received",
    revealed,
    media = false,
    // The stored-content redaction flag.
    redaction = false,
  },
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.content_capture = true;
  if (views) config.features.content_capture_evaluation = true;
  if (evals) {
    config.features.evals = true;
    config.features.eval_capture = true;
    config.permissions = [...config.permissions, "evals:read", "evals:manage"];
  }
  config.permissions = [
    ...config.permissions,
    "content_capture:manage",
    ...(reader ? ["content_structure:read"] : []),
  ];
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    calls.push({
      method: req.method(),
      path,
      query: url.search,
      csrf: req.headers()["x-csrf-token"] || "",
      body: req.postData() || "",
    });
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/logs")
      return route.fulfill({
        json: { items: [fixtures.event], has_more: false, next_offset: 0 },
      });
    if (path === "/content-captures")
      return route.fulfill({
        json: {
          data: [
            {
              ...(views ? viewsRecord : record),
              ...(media ? { media_count: 2, reasoning_bytes: 40 } : {}),
            },
          ],
          levels: { [record.id]: level },
        },
      });
    if (path === "/teams")
      return route.fulfill({
        json: {
          data: [
            ...fixtures.teams,
            { id: "team_uncaptured", name: "Uncaptured" },
          ],
        },
      });
    if (path === "/evals/capture-policies")
      return route.fulfill({
        json: {
          data: [
            {
              team_id: fixtures.event.team,
              enabled: true,
              sample_rate: 0.5,
              models: [],
              retention_days: 30,
              updated_by: "usr_admin",
              updated_at: fixtures.event.at,
            },
          ],
          ...(views ? { moved_to: "content_capture" } : {}),
        },
      });
    if (path === `/content-captures/${record.id}/reveal` && revealed)
      return route.fulfill({
        headers: { "Cache-Control": "no-store" },
        json: { capture: record, level, ...revealed },
      });
    if (path === `/content-captures/${record.id}/reveal`)
      return route.fulfill({
        headers: { "Cache-Control": "no-store" },
        json: {
          capture: record,
          level: "received",
          withheld: [],
          request: {
            content_type: "application/json",
            format: "body",
            encoding: "utf8",
            body: '{"messages":[{"role":"user","content":"Synthetic question"}]}',
            truncated: false,
          },
          ...(views
            ? {
                request_sent: same
                  ? {
                      content_type: "application/json",
                      format: "body",
                      encoding: "utf8",
                      body: "",
                      truncated: false,
                      dialect: "chat",
                      same_as_received: true,
                    }
                  : {
                      content_type: "application/json",
                      format: "body",
                      encoding: "utf8",
                      body: '{"messages":[{"role":"user","content":"Synthetic [EMAIL] masked"}]}',
                      truncated: false,
                      dialect: "chat",
                    },
              }
            : {}),
          response: {
            content_type: "application/json",
            format: "body",
            encoding: "utf8",
            body: '{"choices":[{"message":{"content":"Synthetic answer"}}]}',
            truncated: false,
          },
        },
      });
    if (path === "/content-capture")
      return route.fulfill({
        json: {
          enabled: true,
          ...(redaction ? { redaction: true } : {}),
          ...(views
            ? {
                views: true,
                live_evaluation: evals,
                migrated,
                operations: [
                  "chat",
                  "messages",
                  "responses",
                  "generate_content",
                ],
              }
            : {}),
          ...(media
            ? {
                media: true,
                reasoning: true,
                media_usage: [
                  { team_id: fixtures.event.team, items: 3, bytes: 4096 },
                ],
                media_limits: {
                  default_max_items: 4,
                  max_max_items: 16,
                  default_max_item_bytes: 2097152,
                  min_max_item_bytes: 1024,
                  max_max_item_bytes: 10485760,
                  default_max_team_bytes: 1073741824,
                  min_max_team_bytes: 1048576,
                  max_max_team_bytes: 107374182400,
                },
              }
            : {}),
          ladder,
          key: {
            configured: true,
            current_ref: "0123456789abcdef",
            ...(rotation ? { previous_ref: "fedcba9876543210", rotation } : {}),
          },
          policies: [
            {
              policy: {
                team: fixtures.event.team,
                capture: "both",
                sample_rate: 1,
                retention_days: 30,
                max_bytes: 65536,
                keys: [],
                models: [],
                disabled: false,
                ...(views
                  ? {
                      request_view: "both",
                      purposes: ["audit", "evaluation"],
                      operations: ["chat", "responses"],
                      evaluation: {
                        sample_rate: 0.25,
                        retention_days: 14,
                        operations: ["chat"],
                      },
                    }
                  : {}),
              },
              source: "yaml",
            },
          ],
          readers: [
            {
              user_id: "usr_0123456789abcdef0123456789abcdef",
              all_teams: false,
              teams: [fixtures.event.team],
              granted_by: "usr_admin",
              granted_at: fixtures.event.at,
            },
          ],
        },
      });
    if (req.method() === "PUT") return route.fulfill({ json: {} });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  return calls;
}

async function select(page, name) {
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name, exact: true })
    .click();
}

for (const width of [1440, 390])
  test(`a reader reveals captured content on purpose at ${width}px`, async ({
    page,
  }) => {
    const calls = await setup(page, { reader: true, width });
    await select(page, "Logs");
    await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
    await expect(
      page.getByRole("heading", { name: "Request details", exact: true }),
    ).toBeVisible();
    const show = page.getByRole("button", { name: "Show captured content" });
    await expect(show).toBeVisible();
    // Listing is metadata only: nothing was revealed yet.
    expect(calls.some((c) => c.path.endsWith("/reveal"))).toBe(false);
    await expect(page.getByText("Synthetic question")).toHaveCount(0);
    await show.click();
    await expect(page.getByText(/Synthetic question/)).toBeVisible();
    await expect(page.getByText(/Synthetic answer/)).toBeVisible();
    await expect(
      page.getByText("This read was recorded in the audit log."),
    ).toBeVisible();
    const reveal = calls.find((c) => c.path.endsWith("/reveal"));
    expect(reveal.method).toBe("POST");
    expect(reveal.csrf).toBe("synthetic-csrf");
    const box = await page.locator(".captured-side pre").first().boundingBox();
    expect(box.width).toBeLessThanOrEqual(width);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true);
  });

test("without a grant the request details neither list nor offer content", async ({
  page,
}) => {
  const calls = await setup(page, { reader: false });
  await select(page, "Logs");
  await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
  await expect(
    page.getByRole("heading", { name: "Request details", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Show captured content" }),
  ).toHaveCount(0);
  expect(calls.some((c) => c.path.startsWith("/content-captures"))).toBe(false);
});

test("the capture page saves a policy and grants a reader", async ({
  page,
}) => {
  const calls = await setup(page, { reader: false });
  await select(page, "Content capture");
  await expect(
    page.getByRole("heading", { name: "Content capture", exact: true }),
  ).toBeVisible();
  await page
    .locator("summary")
    .filter({ hasText: /^Content encryption and rotation$/ })
    .click();
  await expect(page.getByText(/configured \(reference/)).toBeVisible();
  const policies = page.locator(
    '.identity-list[aria-label="Capture policies"]',
  );
  const team = fixtures.teams.find(({ id }) => id === fixtures.event.team);
  const teamLabel = policies.getByText(team.name, { exact: true });
  await expect(teamLabel).toBeVisible();
  await expect(teamLabel).toHaveAttribute("title", team.id);
  await page
    .locator('.identity-list[aria-label="Capture policies"]')
    .getByRole("button", { name: /^Manage / })
    .click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const form = formDialog(page, "Capture policy");
  await form.getByLabel("Retention (days, 1-3650)").fill("7");
  // The first select is Capture; the form has others (request view with
  // the views on, identifiers).
  await form.locator("select").first().selectOption("request");
  await form.getByRole("button", { name: "Save policy" }).click();
  await expect(page.getByText("Capture policy saved")).toBeVisible();
  const put = calls.find(
    (c) =>
      c.method === "PUT" && c.path.startsWith("/content-capture/policies/"),
  );
  expect(JSON.parse(put.body)).toMatchObject({
    capture: "request",
    retention_days: 7,
    sample_rate: 1,
  });
  await page
    .locator("summary")
    .filter({ hasText: /^Reader grants/ })
    .click();
  await page.getByRole("button", { name: "New reader grant" }).click();
  const grant = formDialog(page, "New reader grant");
  await grant
    .getByLabel("Console user ID")
    .fill("usr_fedcba9876543210fedcba9876543210");
  await grant.getByLabel("All teams").check();
  await grant.getByRole("button", { name: "Grant content:read" }).click();
  await expect(page.getByText("Reader granted")).toBeVisible();
  const reader = calls.find(
    (c) => c.method === "PUT" && c.path.startsWith("/content-capture/readers/"),
  );
  expect(JSON.parse(reader.body)).toEqual({ all_teams: true });
});

// Content-key rotation status, only when the server sends it.
for (const width of [1440, 390])
  test(`the capture page shows content key rotation progress at ${width}px`, async ({
    page,
  }) => {
    await setup(page, {
      reader: false,
      width,
      rotation: {
        enabled: true,
        current_records: 3,
        previous_records: 2,
        unknown_records: 0,
        complete: false,
      },
    });
    await select(page, "Content capture");
    await page
      .locator("summary")
      .filter({ hasText: /^Content encryption and rotation$/ })
      .click();
    const region = page.getByRole("region", { name: "Content key rotation" });
    await expect(region).toContainText(
      "3 records on the current key, 2 on the previous key.",
    );
    await expect(region).toContainText(
      "In progress: run gateway content-rewrap --apply",
    );
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true);
  });

test("without rotation status the capture page shows no rotation panel", async ({
  page,
}) => {
  await setup(page, { reader: false });
  await select(page, "Content capture");
  await page
    .locator("summary")
    .filter({ hasText: /^Content encryption and rotation$/ })
    .click();
  await expect(page.getByText(/configured \(reference/)).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Content key rotation" }),
  ).toHaveCount(0);
});

// One content-capture policy. With content_capture_evaluation the
// policy form sets the purposes, the request view and the operations, the
// page reports what became of the evaluation capture policies, and a reveal
// shows the two views of the request.
const noOverflow = (page) =>
  page.evaluate(
    () => document.documentElement.scrollWidth <= window.innerWidth,
  );

for (const width of [1440, 390])
  test(`the capture page sets purposes, view and operations at ${width}px`, async ({
    page,
  }) => {
    const calls = await setup(page, { reader: false, width, views: true });
    await select(page, "Content capture");
    await expect(
      page.getByRole("heading", { name: "Content capture", exact: true }),
    ).toBeVisible();
    const policies = page.locator(
      '.identity-list[aria-label="Capture policies"]',
    );
    await expect(policies).toContainText("audit + evaluation");
    await expect(policies).toContainText("both view");
    await expect(policies).toContainText("Chat Completions, Responses");
    await expect(policies).toContainText(
      "evaluation limited to 25.0% of captured requests · Chat Completions · 14 days",
    );
    await page
      .locator('.identity-list[aria-label="Capture policies"]')
      .getByRole("button", { name: /^Manage / })
      .click();
    await page.getByRole("button", { name: "Edit", exact: true }).click();
    const form = formDialog(page, "Capture policy");
    const save = form.getByRole("button", { name: "Save policy" });
    await expect(form.getByLabel("Evaluation (judges")).toBeChecked();
    await expect(form.getByLabel("Responses")).toBeChecked();
    await expect(form.getByLabel("Messages")).not.toBeChecked();
    // A policy that cannot serve evaluation is refused before it is sent.
    await form.getByLabel("Request view").selectOption("received");
    await expect(form).toContainText(
      "Evaluation reads the sent view: choose As sent or Both views",
    );
    await expect(save).toBeDisabled();
    await form.getByLabel("Request view").selectOption("sent");
    await form.locator("select").first().selectOption("request");
    await expect(form).toContainText(
      "Evaluation needs the request and the response",
    );
    await expect(save).toBeDisabled();
    await form.locator("select").first().selectOption("both");
    await form.getByLabel("Messages").check();
    await expect(form).toContainText(
      "rules judge these records once live evaluation (eval_capture) is on",
    );
    // Every control of the form stays inside it.
    const spill = await form.evaluate((el) => {
      const outer = el.getBoundingClientRect();
      return [...el.querySelectorAll("label, fieldset, select, input")].filter(
        (c) => {
          const r = c.getBoundingClientRect();
          return r.right > outer.right + 1 || r.left < outer.left - 1;
        },
      ).length;
    });
    expect(spill).toBe(0);
    // Adding an operation widens the capture: saving asks first, and
    // cancelling sends nothing.
    await save.click();
    const confirm = page.getByRole("alert", { name: "Confirm wider capture" });
    await expect(confirm).toContainText("also captures Messages");
    await expect(confirm).not.toContainText("sent view");
    const sent = () =>
      calls.filter(
        (c) =>
          c.method === "PUT" && c.path.startsWith("/content-capture/policies/"),
      );
    expect(sent()).toHaveLength(0);
    await confirm.getByRole("button", { name: "Cancel" }).click();
    await expect(confirm).toHaveCount(0);
    expect(sent()).toHaveLength(0);
    await save.click();
    {
      const rect = await confirm.boundingBox();
      expect(rect.x + rect.width).toBeLessThanOrEqual(width);
    }
    await confirm.getByRole("button", { name: "Confirm and save" }).click();
    await expect(page.getByText("Capture policy saved")).toBeVisible();
    const put = calls.find(
      (c) =>
        c.method === "PUT" && c.path.startsWith("/content-capture/policies/"),
    );
    expect(JSON.parse(put.body)).toMatchObject({
      evaluation: {
        sample_rate: 0.25,
        retention_days: 14,
        operations: ["chat"],
      },
      capture: "both",
      request_view: "sent",
      purposes: ["audit", "evaluation"],
      operations: ["chat", "messages", "responses"],
    });
    await page
      .locator("summary")
      .filter({ hasText: /^Moved from evaluation capture/ })
      .click();
    const moved = page.getByLabel("Moved from evaluation capture");
    await expect(moved).toContainText("Audit policy kept, evaluation added");
    await expect(moved).toContainText(
      "Evaluation keeps what it had: 25.0% of captured requests · Chat Completions · models model-with-a-long-alias-0123456789abcdef · 14 days",
    );
    await expect(moved).toContainText("the fold never widens a policy");
    expect(await noOverflow(page)).toBe(true);
    for (const box of [policies, moved]) {
      const rect = await box.boundingBox();
      expect(rect.x).toBeGreaterThanOrEqual(0);
      expect(rect.x + rect.width).toBeLessThanOrEqual(width);
    }
  });

test("with the views off the capture page shows no purposes and keeps stored ones", async ({
  page,
}) => {
  const calls = await setup(page, { reader: false });
  await select(page, "Content capture");
  const form = formDialog(page, "Capture policy");
  await expect(page.getByLabel("Moved from evaluation capture")).toHaveCount(0);
  await page
    .locator('.identity-list[aria-label="Capture policies"]')
    .getByRole("button", { name: /^Manage / })
    .click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  await expect(form.getByLabel("Request view")).toHaveCount(0);
  await expect(form.getByText("Purposes")).toHaveCount(0);
  await form.getByRole("button", { name: "Save policy" }).click();
  await expect(page.getByText("Capture policy saved")).toBeVisible();
  const put = calls.find(
    (c) =>
      c.method === "PUT" && c.path.startsWith("/content-capture/policies/"),
  );
  expect(JSON.parse(put.body)).toMatchObject({ purposes: ["audit"] });
  expect(JSON.parse(put.body).request_view).toBeUndefined();
});

for (const width of [1440, 390])
  test(`a reader sees the request as received and as sent at ${width}px`, async ({
    page,
    context,
  }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    const calls = await setup(page, { reader: true, width, views: true });
    await select(page, "Logs");
    await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
    const captured = page.getByLabel("Captured content");
    await expect(captured).toContainText("used for evaluation");
    await expect(
      captured.getByRole("button", { name: "Copy Response" }),
    ).toHaveCount(0);
    await captured
      .getByRole("button", { name: "Show captured content" })
      .click();
    await expect(captured).toContainText("Request as received");
    await expect(captured).toContainText(
      "Request as sent (after input guardrails)",
    );
    await expect(captured.getByText(/Synthetic question/)).toBeVisible();
    await expect(
      captured.getByText(/Synthetic \[EMAIL\] masked/),
    ).toBeVisible();
    for (const pre of await captured.locator(".captured-side pre").all()) {
      const box = await pre.boundingBox();
      expect(box.x + box.width).toBeLessThanOrEqual(width);
    }
    expect(await noOverflow(page)).toBe(true);
    for (const label of ["Request as received", "Response"]) {
      const payload = captured.getByRole("region", {
        name: label,
        exact: true,
      });
      await payload.getByRole("button", { name: `Copy ${label}` }).click();
      await expect(payload.getByRole("status")).toHaveText("Copied");
      expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(
        await payload.locator("pre").textContent(),
      );
    }
    expect(calls.filter(({ path }) => path.endsWith("/reveal"))).toHaveLength(
      1,
    );
  });

test("a sent view no guardrail changed is named, not repeated", async ({
  page,
}) => {
  await setup(page, { reader: true, views: true, same: true });
  await select(page, "Logs");
  await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
  const captured = page.getByLabel("Captured content");
  await captured.getByRole("button", { name: "Show captured content" }).click();
  await expect(captured).toContainText(
    "Request as sent: identical to the request as received",
  );
  await expect(captured.locator(".captured-side")).toHaveCount(2);
});

// The Captures tab of Evals (the Live tab before this change folded live
// rules into evaluators) holds the pointer to the capture policy; the
// warning about uncaptured traffic is the evaluator preview's now.
for (const width of [1440, 390])
  test(`the Captures tab points to content capture for the policy at ${width}px`, async ({
    page,
  }) => {
    const calls = await setup(page, {
      reader: false,
      width,
      views: true,
      evals: true,
    });
    await select(page, "Evals");
    await page.getByRole("tab", { name: "Captures", exact: true }).click();
    await page.getByText("Capture policies", { exact: true }).click();
    const help = page.getByRole("button", { name: "About capture policy" });
    await help.click();
    const note = page
      .getByRole("tooltip")
      .filter({ hasText: "Governance → Content capture" });
    await expect(note).toContainText("Governance → Content capture");
    await expect(note).toContainText("after input guardrail masking");
    await expect(formDialog(page, "Capture policy")).toHaveCount(0);
    await expect(
      page.locator('.identity-list[aria-label="Capture policies"]'),
    ).toContainText("Captured for evaluation");
    expect(
      calls.some(
        (c) =>
          c.method === "PUT" && c.path.startsWith("/evals/capture-policies"),
      ),
    ).toBe(false);
    expect(await noOverflow(page)).toBe(true);
    const box = await note.boundingBox();
    expect(box.x + box.width).toBeLessThanOrEqual(width);
  });

test("a new policy and a new purpose are confirmed before they are saved", async ({
  page,
}) => {
  const calls = await setup(page, { reader: false, views: true });
  await select(page, "Content capture");
  const form = formDialog(page, "Capture policy");
  await expect(form).toHaveCount(0);
  await page.getByRole("button", { name: "Add policy", exact: true }).click();
  await form.getByLabel("Team ID").fill("team_new");
  await form.getByRole("button", { name: "Save policy" }).click();
  const confirm = page.getByRole("alert", { name: "Confirm wider capture" });
  await expect(confirm).toContainText("starts capturing this team's requests");
  expect(calls.some((c) => c.method === "PUT")).toBe(false);
  // Changing the form withdraws the question.
  await form.getByLabel("Retention (days, 1-3650)").fill("5");
  await expect(confirm).toHaveCount(0);
  await form.getByRole("button", { name: "Save policy" }).click();
  await confirm.getByRole("button", { name: "Confirm and save" }).click();
  await expect(page.getByText("Capture policy saved")).toBeVisible();
  await expect(form).toHaveCount(0);
  expect(JSON.parse(calls.find((c) => c.method === "PUT").body)).toMatchObject({
    retention_days: 5,
    purposes: ["audit"],
  });
});

test("without the views the Captures tab keeps its capture policy form", async ({
  page,
}) => {
  await setup(page, { reader: false, evals: true });
  await select(page, "Evals");
  await page.getByRole("tab", { name: "Captures", exact: true }).click();
  await openFold(page, "Capture policies");
  await expect(formDialog(page, "Capture policy")).toHaveCount(0);
  await page
    .getByRole("button", { name: "Edit capture policy", exact: true })
    .click();
  await expect(formDialog(page, "Capture policy")).toBeVisible();
});

test("raising an evaluation limit is confirmed as a wider capture", async ({
  page,
}) => {
  const calls = await setup(page, { reader: false, views: true });
  await select(page, "Content capture");
  await page
    .locator('.identity-list[aria-label="Capture policies"]')
    .getByRole("button", { name: /^Manage / })
    .click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const form = formDialog(page, "Capture policy");
  await form
    .locator("summary")
    .filter({ hasText: "Scope, redaction and optional limits" })
    .click();
  const limits = form.getByRole("group", { name: "Evaluation limits" });
  await expect(
    limits.getByLabel("Share of captured requests (0-1]"),
  ).toHaveValue("0.25");
  await limits.getByLabel("Share of captured requests (0-1]").fill("1");
  await limits.getByLabel("Evaluation retention (days)").fill("");
  await limits.getByLabel("Evaluation operations (comma separated)").fill("");
  await form.getByRole("button", { name: "Save policy" }).click();
  const confirm = page.getByRole("alert", { name: "Confirm wider capture" });
  await expect(confirm).toContainText(
    "evaluation reads 100.0% of captured requests instead of 25.0%",
  );
  await expect(confirm).toContainText(
    "evaluation reads records for 30 days instead of 14",
  );
  await expect(confirm).toContainText(
    "evaluation reads every captured operation, not only chat",
  );
  await confirm.getByRole("button", { name: "Confirm and save" }).click();
  await expect(page.getByText("Capture policy saved")).toBeVisible();
  const body = JSON.parse(calls.find((c) => c.method === "PUT").body);
  expect(body.evaluation).toEqual({ sample_rate: 1 });
});

// --- extension: the ladder, media bounds, reasoning and levels ---

for (const width of [1440, 390])
  test(`the capture page shows who reads what and sets media bounds at ${width}px`, async ({
    page,
  }) => {
    const calls = await setup(page, {
      reader: false,
      width,
      views: true,
      media: true,
    });
    await select(page, "Content capture");
    await page
      .locator("summary")
      .filter({ hasText: /^Who reads what/ })
      .click();
    const rungs = page.getByLabel("Content ladder");
    await expect(rungs.locator(".identity-row")).toHaveCount(7);
    await expect(rungs.locator(".identity-row").first()).toContainText(
      "Administrator",
    );
    await expect(rungs.locator(".identity-row").first()).toContainText(
      "Structure · Sent view · Reasoning · Media · Received view",
    );
    await expect(rungs.locator(".identity-row").nth(2)).toContainText(
      "Team administrator",
    );
    await expect(rungs.locator(".identity-row").nth(2)).not.toContainText(
      "Received view",
    );
    await expect(rungs.locator(".identity-row").last()).toContainText(
      "Structure",
    );
    await expect(rungs.locator(".identity-row").last()).not.toContainText(
      "Sent view",
    );
    await page
      .getByRole("button", { name: "About capture permissions" })
      .click();
    await expect(page.getByText(/Media store: on/)).toBeVisible();
    const policies = page.locator(
      '.identity-list[aria-label="Capture policies"]',
    );
    await expect(policies).toContainText(
      "media default bounds (3 stored, 4096 bytes)",
    );
    await page
      .locator('.identity-list[aria-label="Capture policies"]')
      .getByRole("button", { name: /^Manage / })
      .click();
    await page.getByRole("button", { name: "Edit", exact: true }).click();
    const form = formDialog(page, "Capture policy");
    await form
      .locator("summary")
      .filter({ hasText: "Scope, redaction and optional limits" })
      .click();
    const bounds = form.getByLabel("Media bounds");
    await bounds.getByLabel("Attachments per record").fill("2");
    await bounds.getByLabel("Bytes per attachment").fill("524288");
    await bounds.getByLabel("Bytes for the whole team").fill("10485760");
    // Nothing spills at either width: the ladder rows, the bounds and
    // their inputs stay inside the page.
    for (const box of [
      ...(await rungs.locator(".identity-row").all()),
      bounds,
      ...(await bounds.locator("input").all()),
    ]) {
      const b = await box.boundingBox();
      expect(b.x).toBeGreaterThanOrEqual(0);
      expect(b.x + b.width).toBeLessThanOrEqual(width + 1);
    }
    const check = await bounds.locator('input[type="checkbox"]').boundingBox();
    expect(check.width).toBeLessThan(40);
    expect(await noOverflow(page)).toBe(true);
    await form.getByRole("button", { name: "Save policy" }).click();
    await expect
      .poll(() =>
        calls.some((c) => c.method === "PUT" && c.path.includes("/policies/")),
      )
      .toBe(true);
    const put = calls.find(
      (c) => c.method === "PUT" && c.path.includes("/policies/"),
    );
    expect(JSON.parse(put.body).media).toEqual({
      max_items: 2,
      max_item_bytes: 524288,
      max_team_bytes: 10485760,
    });
  });

test("without the media flag the capture page offers no media bounds and keeps stored ones", async ({
  page,
}) => {
  await setup(page, { reader: false, views: true });
  await select(page, "Content capture");
  await expect(page.getByLabel("Media bounds")).toHaveCount(0);
  await page
    .locator("summary")
    .filter({ hasText: /^Who reads what/ })
    .click();
  await page.getByRole("button", { name: "About capture permissions" }).click();
  await expect(page.getByText(/Media store: off/)).toBeVisible();
  await expect(page.getByLabel("Content ladder")).toBeVisible();
});

for (const width of [1440, 390])
  test(`a reader of the sent view sees reasoning and attachments, never the received view, at ${width}px`, async ({
    page,
  }) => {
    await setup(page, {
      reader: true,
      width,
      views: true,
      media: true,
      level: "sent",
      revealed: {
        withheld: ["received"],
        request_sent: {
          content_type: "application/json",
          format: "body",
          encoding: "utf8",
          body: '{"messages":[{"role":"user","content":[{"type":"text","text":"Synthetic [EMAIL] masked"},{"type":"image_url","image_url":{"url":"gateway-media:cm_0123456789abcdef0123456789abcdef"}}]}]}',
          truncated: false,
          dialect: "chat",
        },
        response: {
          content_type: "application/json",
          format: "body",
          encoding: "utf8",
          body: '{"choices":[{"message":{"content":"Synthetic answer"}}]}',
          truncated: false,
        },
        reasoning: {
          content_type: "text/plain",
          format: "text",
          encoding: "utf8",
          body: "Synthetic chain of thought",
          truncated: false,
        },
        media: [
          {
            id: "cm_0123456789abcdef0123456789abcdef",
            source: "request",
            kind: "image",
            content_type: "image/png",
            bytes: 2048,
            sha256: "0".repeat(64),
            stored: true,
          },
          {
            id: "cm_1123456789abcdef0123456789abcdef",
            source: "response",
            kind: "audio",
            content_type: "audio/wav-with-a-long-parameter-list-0123456789",
            bytes: 9000000,
            sha256: "1".repeat(64),
            stored: false,
            reason: "item_too_large",
          },
        ],
      },
    });
    await select(page, "Logs");
    await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
    const captured = page.getByLabel("Captured content");
    await expect(captured).toContainText("2 media attachments");
    await expect(captured).toContainText("reasoning kept apart");
    await captured
      .getByRole("button", { name: "Show captured content" })
      .click();
    await expect(captured).toContainText(
      "You were shown the sent view, reasoning and media",
    );
    await expect(captured).toContainText("Model reasoning");
    await expect(
      captured.getByText("Synthetic chain of thought"),
    ).toBeVisible();
    await expect(captured).toContainText("image · image/png · 2048 bytes");
    await expect(captured).toContainText("not stored (item too large)");
    await expect(captured).toContainText(
      "Not shown with your permissions: received.",
    );
    await expect(captured).not.toContainText("Request as received");
    for (const el of [
      ...(await captured.locator(".captured-side").all()),
      ...(await captured.locator(".captured-media li").all()),
    ]) {
      const box = await el.boundingBox();
      expect(box.x + box.width).toBeLessThanOrEqual(width + 1);
    }
    expect(await noOverflow(page)).toBe(true);
  });

for (const width of [1440, 390])
  test(`a reader of text gets the conversation with media and reasoning withheld at ${width}px`, async ({
    page,
  }) => {
    await setup(page, {
      reader: true,
      width,
      views: true,
      level: "text",
      revealed: {
        withheld: ["received", "reasoning", "media"],
        input: [
          {
            role: "user",
            content: [
              { type: "text", text: "Synthetic [EMAIL] masked" },
              { type: "withheld", kind: "media" },
            ],
          },
        ],
        output: "Synthetic answer as text",
        output_truncated: false,
      },
    });
    await select(page, "Logs");
    await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
    const captured = page.getByLabel("Captured content");
    await captured
      .getByRole("button", { name: "Show captured content" })
      .click();
    await expect(captured).toContainText(
      "You were shown the sent view as text",
    );
    await expect(captured).toContainText("Request as sent (text)");
    await expect(
      captured.getByText(/Synthetic \[EMAIL\] masked/),
    ).toBeVisible();
    await expect(captured.getByText("Synthetic answer as text")).toBeVisible();
    await expect(captured).toContainText(
      "Not shown with your permissions: received, reasoning, media.",
    );
    await expect(captured).not.toContainText("Model reasoning");
    await expect(captured).not.toContainText("Media attachments");
    expect(await noOverflow(page)).toBe(true);
  });

test("a reader of structure sees the record's metadata and no reveal", async ({
  page,
}) => {
  const calls = await setup(page, {
    reader: true,
    views: true,
    level: "structure",
  });
  await select(page, "Logs");
  await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
  const captured = page.getByLabel("Captured content");
  await expect(captured).toContainText("used for evaluation");
  await expect(captured).toContainText(
    "Your permissions cover this record's metadata, not its content.",
  );
  await expect(
    captured.getByRole("button", { name: "Show captured content" }),
  ).toHaveCount(0);
  await expect(captured.getByRole("button", { name: /^Copy/ })).toHaveCount(0);
  expect(calls.some((c) => c.path.endsWith("/reveal"))).toBe(false);
});

for (const width of [1440, 390])
  test(`the capture policy form sets the redaction of stored content at ${width}px`, async ({
    page,
  }) => {
    const calls = await setup(page, { reader: false, width, redaction: true });
    await select(page, "Content capture");
    const policies = page.locator(
      '.identity-list[aria-label="Capture policies"]',
    );
    await expect(policies).toContainText("redaction essential");
    await page
      .locator('.identity-list[aria-label="Capture policies"]')
      .getByRole("button", { name: /^Manage / })
      .click();
    await page.getByRole("button", { name: "Edit", exact: true }).click();
    const form = formDialog(page, "Capture policy");
    await form
      .locator("summary")
      .filter({ hasText: "Scope, redaction and optional limits" })
      .click();
    await form.getByLabel("Redaction of stored content").selectOption("strict");
    await form.getByLabel("Redacted entity types").fill("PERSON, BR_CPF");
    await form.getByLabel("Redaction exceptions").fill("ORD-\\d+\nTCK-\\d{6}");
    for (const label of [
      "Redaction of stored content",
      "Redacted entity types",
      "Redaction exceptions",
    ]) {
      const b = await form.getByLabel(label).boundingBox();
      expect(b.x).toBeGreaterThanOrEqual(0);
      expect(b.x + b.width).toBeLessThanOrEqual(width + 1);
    }
    expect(await noOverflow(page)).toBe(true);
    await form.getByRole("button", { name: "Save policy" }).click();
    await expect
      .poll(() =>
        calls.some((c) => c.method === "PUT" && c.path.includes("/policies/")),
      )
      .toBe(true);
    const put = calls.find(
      (c) => c.method === "PUT" && c.path.includes("/policies/"),
    );
    expect(JSON.parse(put.body).redaction).toEqual({
      level: "strict",
      entities: ["PERSON", "BR_CPF"],
      allow: ["ORD-\\d+", "TCK-\\d{6}"],
    });
  });

test("without the redaction flag the capture form offers no redaction and sends none", async ({
  page,
}) => {
  const calls = await setup(page, { reader: false });
  await select(page, "Content capture");
  await expect(page.getByLabel("Redaction of stored content")).toHaveCount(0);
  const policies = page.locator(
    '.identity-list[aria-label="Capture policies"]',
  );
  await expect(policies).not.toContainText("redaction");
  await page
    .locator('.identity-list[aria-label="Capture policies"]')
    .getByRole("button", { name: /^Manage / })
    .click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  await formDialog(page, "Capture policy")
    .getByRole("button", { name: "Save policy" })
    .click();
  await expect
    .poll(() =>
      calls.some((c) => c.method === "PUT" && c.path.includes("/policies/")),
    )
    .toBe(true);
  const put = calls.find(
    (c) => c.method === "PUT" && c.path.includes("/policies/"),
  );
  expect(JSON.parse(put.body).redaction).toBeUndefined();
});
