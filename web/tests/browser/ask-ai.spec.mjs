import { test, expect } from "./audited.mjs";
import { controlHeight, fixtures } from "./fixtures.mjs";

// The m7 ai launcher opens a chat about the gateway's data
// and shows the steps the model took, with the structured query that ran.
async function mock(page, { feature = true, permissions, fail = false } = {}) {
  const asks = [];
  const config = structuredClone(fixtures.config);
  config.features.ask_ai = feature;
  if (permissions) config.permissions = permissions;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() === "POST" && path === "/ask") {
      asks.push({
        body: req.postDataJSON(),
        csrf: req.headers()["x-csrf-token"],
      });
      if (fail)
        return route.fulfill({
          status: 502,
          json: {
            error: {
              code: "ask_ai_model_failed",
              message: "The model call failed (upstream_401)",
            },
          },
        });
      return route.fulfill({
        json: {
          answer: `84 requests; **gpt-4o-mini** led with 39 (answer ${asks.length}).\n\n| Model | Requests |\n|---|---|\n| gpt-4o-mini | 39 |\n| claude | 45 |\n\nLogged by https://evil.example/x`,
          model: req.postDataJSON().model,
          steps: [
            {
              round: 1,
              tool: "usage_query",
              arguments: { group_by: ["team", "model"], bucket: "hour" },
              status: 200,
              summary: "4 rows of 4 groups",
              query: {
                from: "2026-10-26T03:00:00Z",
                to: "2026-10-27T03:00:00Z",
                group_by: ["team", "model"],
                bucket: "hour",
                timezone: "America/Sao_Paulo",
                metrics: ["cost_usd", "requests"],
                scope: "teams",
                limit: 100,
              },
            },
            {
              round: 1,
              tool: "search_text",
              arguments: { source: "audit", pattern: "rotate" },
              status: 403,
              error: "role_forbidden",
            },
          ],
          limit_reached: asks.length === 2 ? "rounds" : undefined,
        },
      });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  return asks;
}

for (const width of [1440, 390])
  test(`the bot answers questions with the data it used at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    const asks = await mock(page);
    await page
      .getByRole("button", { name: "Ask m7 ai about this gateway" })
      .click();
    const panel = page.getByRole("dialog", { name: "m7 ai" });
    await expect(panel.getByLabel("m7 ai model")).toHaveValue("chat-default");
    await panel.getByLabel("m7 ai question").fill("How many requests today?");
    await panel.getByLabel("m7 ai question").press("Enter");
    await expect(panel).toContainText("gpt-4o-mini led with 39 (answer 1)");
    // Tables and bold render; a URL from the data stays plain text.
    const answer = panel.locator(".ask-ai-turn.assistant").first();
    await expect(answer.locator("strong")).toHaveText("gpt-4o-mini");
    await expect(answer.locator("table th")).toHaveText(["Model", "Requests"]);
    await expect(answer.locator("table tbody tr")).toHaveCount(2);
    await expect(answer.locator("a")).toHaveCount(0);
    await expect(answer).toContainText("https://evil.example/x");
    await panel.getByText("Steps (2)").first().click();
    const steps = panel.locator(".ask-ai-steps").first();
    await expect(steps).toContainText("usage_query");
    await expect(steps).toContainText(
      "by team, model · per hour (America/Sao_Paulo) · cost_usd, requests",
    );
    await expect(steps).toContainText("scope: your teams");
    await expect(steps).toContainText("4 rows of 4 groups");
    // A refused step shows why, without its summary.
    await expect(steps.locator("li.failed")).toContainText(
      "search_text source=audit · pattern=rotate · 403 role_forbidden",
    );
    await expect(panel.locator(".ask-ai-limit")).toHaveCount(0);
    await panel.getByLabel("m7 ai question").fill("And errors?");
    await panel.getByRole("button", { name: "Send question" }).click();
    await expect(panel).toContainText("(answer 2)");
    // An answer given at the step limit says so.
    await expect(panel.locator(".ask-ai-limit")).toContainText(
      "Answered at the step limit",
    );
    expect(asks[0]).toEqual({
      body: {
        question: "How many requests today?",
        model: "chat-default",
        history: [],
      },
      csrf: "synthetic-csrf",
    });
    // The follow-up carries the conversation so far.
    expect(asks[1].body.history).toEqual([
      { role: "user", content: "How many requests today?" },
      {
        role: "assistant",
        content:
          "84 requests; **gpt-4o-mini** led with 39 (answer 1).\n\n| Model | Requests |\n|---|---|\n| gpt-4o-mini | 39 |\n| claude | 45 |\n\nLogged by https://evil.example/x",
      },
    ]);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth > window.innerWidth + 1,
    );
    expect(overflow).toBe(false);
    await panel.getByRole("button", { name: "Close m7 ai panel" }).click();
    await expect(panel).toHaveCount(0);
  });

test("a failed model call shows the reason and is not sent as history", async ({
  page,
}) => {
  const asks = await mock(page, { fail: true });
  await page
    .getByRole("button", { name: "Ask m7 ai about this gateway" })
    .click();
  const panel = page.getByRole("dialog", { name: "m7 ai" });
  await panel.getByLabel("m7 ai question").fill("Spend?");
  await panel.getByLabel("m7 ai question").press("Enter");
  await expect(panel.locator(".ask-ai-turn.failed")).toContainText(
    "upstream_401",
  );
  await panel.getByLabel("m7 ai question").fill("Again");
  await panel.getByLabel("m7 ai question").press("Enter");
  await expect.poll(() => asks.length).toBe(2);
  expect(asks[1].body.history).toEqual([{ role: "user", content: "Spend?" }]);
});

// The launcher is the design system's m7 launcher, a 60px slab orb
// with the blue glow ring and a live m7 inside that takes no pointer events
// and hops when the orb is pressed; the send button is the cyan slab.
const rgb = (hex) =>
  `rgb(${[1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16)).join(", ")})`;

test("the launcher is the slab orb with a live, non-interactive m7", async ({
  page,
}) => {
  await mock(page);
  const launcher = page.getByRole("button", {
    name: "Ask m7 ai about this gateway",
  });
  const bot = launcher.locator("svg.m7-live");
  await expect(bot).toHaveAttribute("data-m7", "");
  await expect(bot).toHaveAttribute("aria-hidden", "true");
  await expect(bot).toHaveAttribute("data-m7-motion", "full");
  await expect(bot.locator("[data-m7-body]")).toHaveAttribute("d", /^M/);
  const look = await launcher.evaluate((el) => {
    const s = getComputedStyle(el);
    const svg = el.querySelector("svg");
    return {
      rem: parseFloat(getComputedStyle(document.documentElement).fontSize),
      width: s.width,
      height: s.height,
      radius: s.borderRadius,
      shadow: s.boxShadow,
      background: s.backgroundImage,
      bot: getComputedStyle(svg).pointerEvents,
      botWidth: svg.getBoundingClientRect().width,
      cursor: getComputedStyle(svg.querySelector("[data-m7-body]")).cursor,
    };
  });
  expect(parseFloat(look.width)).toBeCloseTo(3.75 * look.rem, 1);
  expect(look.height).toBe(look.width);
  expect(parseFloat(look.radius)).toBeCloseTo(62.4375 * look.rem, 1);
  // The blue glow ring (brand-blue) and the slab's own stops.
  expect(look.shadow).toContain(rgb("#3f6fe8"));
  expect(look.background).toContain(rgb("#1b2d3a"));
  expect(look.bot).toBe("none");
  expect(look.botWidth).toBeCloseTo(2.25 * look.rem, 1);
  expect(look.cursor).not.toBe("grab");
  // The eyes are drawn in the brand ink and the body in the brand gradient.
  const ink = await bot
    .locator('[data-m7-eye="left"]')
    .evaluate((el) => getComputedStyle(el).stroke);
  expect(ink).toBe(rgb("#07222a"));
  const stops = await bot
    .locator("linearGradient stop")
    .evaluateAll((els) =>
      els.slice(0, 3).map((el) => getComputedStyle(el).stopColor),
    );
  expect(stops).toEqual([rgb("#8aeef8"), rgb("#29bfd4"), rgb("#3f6fe8")]);
  await launcher.click();
  const panel = page.getByRole("dialog", { name: "m7 ai" });
  await expect(panel.locator("header strong")).toHaveText("m7 ai");
  const send = panel.getByRole("button", { name: "Send question" });
  await expect(send).toBeDisabled();
  await panel.getByLabel("m7 ai question").fill("Spend?");
  await expect(send).toBeEnabled();
  const slab = await send.evaluate((el) => {
    const s = getComputedStyle(el);
    return { width: s.width, height: s.height, shadow: s.boxShadow };
  });
  const control = await controlHeight(page);
  expect(parseFloat(slab.width)).toBeCloseTo(control, 1);
  expect(parseFloat(slab.height)).toBeCloseTo(
    Math.max(control, 2.5 * look.rem),
    1,
  );
  expect(slab.shadow).toContain(rgb("#29bfd4"));
  await expect(send.locator("svg")).toHaveAttribute("aria-hidden", "true");
});

test("reduced motion keeps the launcher's m7 still but blinking; reduced transparency makes the panel opaque", async ({
  page,
}) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Emulation.setEmulatedMedia", {
    features: [
      { name: "prefers-reduced-motion", value: "reduce" },
      { name: "prefers-reduced-transparency", value: "reduce" },
    ],
  });
  await mock(page);
  const launcher = page.getByRole("button", {
    name: "Ask m7 ai about this gateway",
  });
  // By class: the launcher's name changes once the panel is open.
  const bot = page.locator(".ask-ai-launcher svg.m7-live");
  await expect(bot).toHaveAttribute("data-m7-motion", "reduced");
  const body = bot.locator("[data-m7-body]");
  const eye = bot.locator('[data-m7-eye="left"]');
  const rest = await body.getAttribute("d");
  const place = async () =>
    /translate\(([^)]*)\)/.exec(await eye.getAttribute("transform"))[1];
  const still = await place();
  // The pointer moves across the page: no breathing, no gaze.
  await page.mouse.move(900, 200);
  await page.mouse.move(100, 700);
  await page.waitForTimeout(600);
  expect(await body.getAttribute("d")).toBe(rest);
  expect(await place()).toBe(still);
  // Only the blinks remain: the lid closes within a few seconds.
  await expect
    .poll(
      async () =>
        Number(
          /scale\([-\d.]+ ([-\d.]+)\)/.exec(
            await eye.getAttribute("transform"),
          )[1],
        ),
      { timeout: 12000, intervals: [20] },
    )
    .toBeLessThan(0.6);
  // A press opens the panel without the hop: the outline stays at rest.
  await launcher.click();
  for (let i = 0; i < 10; i++) {
    expect(await body.getAttribute("d")).toBe(rest);
    await page.waitForTimeout(50);
  }
  const panel = page.getByRole("dialog", { name: "m7 ai" });
  const glass = await panel.evaluate((el) => {
    const s = getComputedStyle(el);
    return { filter: s.backdropFilter, background: s.backgroundColor };
  });
  expect(["none", "blur(0px)"]).toContain(glass.filter);
  // Opaque glass fills with bg-deep.
  expect(glass.background).toBe(rgb("#03080d"));
});

test("no bot without the flag or analytics:read", async ({ page }) => {
  await mock(page, { feature: false });
  await expect(
    page.getByRole("button", { name: "Ask m7 ai about this gateway" }),
  ).toHaveCount(0);
  await page.unrouteAll();
  await mock(page, {
    permissions: ["session:read", "config:read", "models:read"],
  });
  await expect(
    page.getByRole("button", { name: "Ask m7 ai about this gateway" }),
  ).toHaveCount(0);
});

// A proposed change is a card with the current and new values; only
// the Confirm click calls the confirm endpoint, once, with the CSRF token.
async function mockProposal(page, { confirm = 201, destructive = false } = {}) {
  const decisions = [];
  const config = structuredClone(fixtures.config);
  config.features.ask_ai = true;
  config.features.ask_ai_actions = true;
  const card = destructive
    ? {
        title: "Revoke key ci",
        target: "key vk_0123 of team alpha",
        destructive: true,
        changes: [{ field: "state", before: "active", after: "revoked" }],
        notes: ["A revoked key cannot be restored."],
      }
    : {
        title: "Set the budget of team Alpha (alpha)",
        target: "team Alpha (alpha), policy budget-team-alpha",
        changes: [
          { field: "budget_usd", before: "250", after: "300" },
          { field: "budget_period", before: "month", after: "month" },
          { field: "soft_budget", before: false, after: false },
        ],
        notes: ["Quota catalog version 7."],
      };
  let asked = 0;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() === "POST" && path === "/ask") {
      asked++;
      return route.fulfill({
        json: {
          answer: "I prepared the change; review the card and confirm it.",
          model: "chat-default",
          steps: [
            {
              round: 1,
              tool: destructive ? "propose_revoke_key" : "propose_set_budget",
              arguments: {},
              status: 200,
              summary: "proposed",
            },
          ],
          proposals: [
            {
              id: "askp_" + String(asked).repeat(32),
              action: destructive ? "key_revoke" : "budget_set",
              method: destructive ? "POST" : "PUT",
              path: destructive
                ? "/api/admin/keys/vk_0123/revoke"
                : "/api/admin/quota-policies/budget-team-alpha",
              body: destructive
                ? undefined
                : { version: 7, policy: { budget_usd: "300" } },
              card,
              state: "pending",
              expires_at: new Date(Date.now() + 600000).toISOString(),
            },
          ],
        },
      });
    }
    if (req.method() === "POST" && path.startsWith("/ask/proposals/")) {
      decisions.push({ path, csrf: req.headers()["x-csrf-token"] });
      if (path.endsWith("/cancel"))
        return route.fulfill({
          json: { proposal: { id: "x", state: "cancelled" } },
        });
      if (confirm === 410)
        return route.fulfill({
          status: 410,
          json: {
            error: {
              code: "proposal_expired",
              message: "This proposal expired; ask again for a fresh one",
            },
          },
        });
      return route.fulfill({
        status: confirm,
        json: { version: 8, proposal: { state: "executed" } },
      });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await page
    .getByRole("button", { name: "Ask m7 ai about this gateway" })
    .click();
  const panel = page.getByRole("dialog", { name: "m7 ai" });
  await panel.getByLabel("m7 ai question").fill("Raise alpha's budget");
  await panel.getByLabel("m7 ai question").press("Enter");
  return { decisions, panel };
}

for (const width of [1440, 390])
  test(`a proposed change waits for the user's confirmation at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    const { decisions, panel } = await mockProposal(page);
    const card = panel.getByRole("group", {
      name: "Proposed change: Set the budget of team Alpha (alpha)",
    });
    await expect(card).toContainText("Needs your confirmation");
    await expect(card.locator("thead th")).toHaveText([
      "Field",
      "Now",
      "After",
    ]);
    await expect(card.locator("tbody tr").first().locator("td")).toHaveText([
      "budget_usd",
      "250",
      "300",
    ]);
    await expect(card.locator("tbody tr").nth(2).locator("td")).toHaveText([
      "soft_budget",
      "no",
      "no",
    ]);
    await card.getByText("Request").click();
    await expect(card.locator("pre")).toContainText(
      "PUT /api/v1/admin/quota-policies/budget-team-alpha",
    );
    // Nothing was sent before the click.
    expect(decisions).toEqual([]);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth > window.innerWidth + 1,
    );
    expect(overflow).toBe(false);
    // The diff and its buttons fit inside the card, not behind a scroll.
    const fits = await card.evaluate((el) => {
      const right = el.getBoundingClientRect().right + 1;
      return [".ask-ai-diff", ".ask-ai-proposal-actions button.primary"].every(
        (s) => el.querySelector(s).getBoundingClientRect().right <= right,
      );
    });
    expect(fits).toBe(true);
    await card.getByRole("button", { name: "Confirm change" }).click();
    await expect(card).toContainText("Budget saved.");
    await expect(
      card.getByRole("button", { name: "Confirm change" }),
    ).toHaveCount(0);
    expect(decisions).toEqual([
      {
        path: `/ask/proposals/askp_${"1".repeat(32)}/confirm`,
        csrf: "synthetic-csrf",
      },
    ]);
  });

test("an expired proposal says so and a cancelled one runs nothing", async ({
  page,
}) => {
  const { decisions, panel } = await mockProposal(page, {
    destructive: true,
    confirm: 410,
  });
  const cards = panel.getByRole("group", {
    name: "Proposed change: Revoke key ci",
  });
  const card = cards.first();
  await expect(card.locator("tbody td")).toHaveText([
    "state",
    "active",
    "revoked",
  ]);
  await expect(
    card.getByRole("button", { name: "Confirm change" }),
  ).toHaveClass(/danger/);
  await card.getByRole("button", { name: "Confirm change" }).click();
  await expect(card).toContainText("Expired");
  await expect(card).toContainText("This proposal expired");
  expect(decisions.map((d) => d.path)).toEqual([
    `/ask/proposals/askp_${"1".repeat(32)}/confirm`,
  ]);
  await panel.getByLabel("m7 ai question").fill("Again");
  await panel.getByLabel("m7 ai question").press("Enter");
  const second = cards.nth(1);
  await second.getByRole("button", { name: "Cancel" }).click();
  await expect(second).toContainText("Cancelled. Nothing was changed.");
  expect(decisions.at(-1).path).toBe(
    `/ask/proposals/askp_${"2".repeat(32)}/cancel`,
  );
});
