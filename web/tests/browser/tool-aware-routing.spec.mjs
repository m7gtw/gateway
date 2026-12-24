import { formDialog } from "./form-dialog.mjs";
import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

const surfaces = ["chat", "messages", "responses"];

function routingStatus() {
  return {
    scope: "process",
    process_instance_id: "synthetic-trajectory",
    observed_at: "2026-11-25T00:00:00Z",
    aliases: [],
    destinations: [],
    totals: { in_flight: 0, queued: 0, overflow: 0, timeouts: 0, canceled: 0 },
    tool_aware_routing: true,
    trajectory: [
      {
        alias: "agent",
        header: "X-Gateway-Session-Id",
        ttl_seconds: 3600,
        max_entries: 10000,
        escalation_turns: 2,
        min_cheaper_turns: 0,
        sessions: 37,
        holds_active: 4,
        stateless_requests: 12,
        evictions: 0,
        expired: 9,
        tiers: ["simple", "complex"],
        sessions_by_tier: [30, 7],
      },
    ],
  };
}

async function open(
  page,
  { enabled = true, decision, strategy = "complexity" } = {},
) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(catalog),
  };
  Object.assign(config.features, {
    auto_routing: true,
    tool_aware_routing: enabled,
    routing_affinity: false,
    shared_routing_state: false,
    adaptive_routing: false,
    latency_routing: false,
    weighted_routing: false,
    destination_limits: false,
    canary_routing: false,
  });
  const base = config.models[0];
  const alias = (id) => ({
    ...structuredClone(base),
    id,
    capabilities: surfaces,
    targets: [{ provider: base.targets[0].provider, model: id + "-upstream" }],
  });
  config.models = [
    {
      ...structuredClone(base),
      id: "agent",
      capabilities: surfaces,
      targets: [],
      auto_route: {
        strategy,
        default: "small",
        tiers: { simple: "small", complex: "big" },
      },
    },
    alias("small"),
    alias("big"),
    { ...alias("judge"), capabilities: ["chat"] },
  ];
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    calls.push({ path, method: req.method(), body: req.postDataJSON() });
    if (path === "/auto-routes/test") return route.fulfill({ json: decision });
    if (req.method() !== "GET")
      return route.fulfill({
        status: 409,
        json: { error: { message: "Synthetic conflict" } },
      });
    let data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/catalog/models"
              ? fixtures.catalog
              : path === "/teams"
                ? { data: fixtures.teams }
                : { items: [] };
    if (path === "/routing-status") data = routingStatus();
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return { calls, config };
}

async function navigate(page, label) {
  const button = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await button.isVisible()) await button.click();
  await page.getByRole("button", { name: label, exact: true }).click();
  await expect
    .poll(() =>
      page
        .locator(".sidebar")
        .evaluate(
          (el) => innerWidth > 768 || el.getBoundingClientRect().right <= 1,
        ),
    )
    .toBe(true);
}

const fits = (page, selector) =>
  expect
    .poll(() =>
      page
        .locator(selector)
        .first()
        .evaluate((e) => e.scrollWidth <= e.clientWidth + 1),
    )
    .toBe(true);

for (const width of [1440, 390])
  test(`trajectory editor and sessions at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const { calls } = await open(page, {
      decision: {
        route: "complex",
        target: "big",
        score: 1,
        reason: "override",
        tier: "complex",
        strategy: "trajectory",
        override: "repeated_failure",
        direction: "up",
        signals: ["repeated failure"],
        window_results: 2,
        stateless: true,
        scores: [],
      },
    });
    await navigate(page, "Providers");
    if (
      await page.getByRole("tab", { name: "Resilience", exact: true }).count()
    )
      await page.getByRole("tab", { name: "Resilience", exact: true }).click();
    const sessions = page.getByRole("region", {
      name: "Tool-aware routing sessions",
    });
    await expect(sessions).toContainText("agent · session header");
    await expect(sessions).toContainText("37/10000 sessions");
    await expect(sessions).toContainText("4 held");
    await expect(sessions).toContainText("simple 30 · complex 7");
    await expect(sessions).toContainText(
      "12 requests without a session (not held)",
    );
    await fits(page, "html");

    await navigate(page, "Model catalog");
    await editModel(page, "agent");
    await openFold(
      formDialog(page, /^(Create model|Edit .+)$/),
      "Auto routing",
    );
    const auto = page.getByRole("group", { name: "Auto routing", exact: true });
    await auto.getByLabel("Strategy").selectOption("trajectory");
    const group = auto.getByRole("group", { name: "Trajectory settings" });
    await expect(group).toContainText("Tool-aware routing enabled");
    // The defaults are placeholders: nothing is stored until it is typed.
    await expect(group.getByLabel(/Tool results read/)).toHaveAttribute(
      "placeholder",
      "3",
    );
    await expect(
      group.getByLabel(/Turns held after moving up/),
    ).toHaveAttribute("placeholder", "2");
    await group.getByLabel(/Tool results read/).fill("5");
    await group.getByLabel(/Confidence needed/).fill("0.6");
    await group.getByLabel(/Move up on a critical error/).uncheck();
    await group
      .getByLabel(/Compaction markers/)
      .fill("This session is being continued");
    await group.getByLabel(/Tools that write/).fill("update_inventory\n");
    await group.getByLabel(/Turns held after moving up/).fill("3");
    await group.getByLabel(/Turns on a cheaper tier/).fill("1");
    await group
      .getByRole("textbox", { name: "Session header" })
      .fill("X-Run-Id");
    await group.getByLabel(/Session state lifetime/).fill("30m");
    await group.getByLabel(/Sessions tracked per replica/).fill("5000");
    await auto
      .getByLabel("Judge for undecided turns")
      .selectOption("ambiguous");
    await auto.getByLabel("Judge alias").selectOption("judge");
    await fits(page, "dialog[open]");
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(page.locator(".form-error")).toContainText(
      "Synthetic conflict",
    );
    const write = calls.find((c) => c.method === "PUT");
    expect(write.body.model.capabilities).toEqual(surfaces);
    expect(write.body.model.auto_route).toEqual({
      strategy: "trajectory",
      default: "small",
      tiers: { simple: "small", complex: "big" },
      trajectory: {
        window: 5,
        confidence_threshold: 0.6,
        overrides: {
          critical_error: false,
          compaction_markers: ["This session is being continued"],
        },
        tool_classes: { mutate: ["update_inventory"] },
        hold: {
          escalation_turns: 3,
          min_cheaper_turns: 1,
          header: "X-Run-Id",
          ttl: "30m",
          max_entries: 5000,
        },
      },
      classifier: { mode: "ambiguous", model: "judge" },
    });
    // A default outside the tiers is called out before saving.
    await auto.getByLabel("Simple tier alias").selectOption("big");
    await expect(auto.getByRole("alert")).toContainText(
      "Choose a default that is the alias of one of the tiers",
    );
    expect(errors).toEqual([]);
  });

test("trajectory is not offered with the flag off", async ({ page }) => {
  const { calls } = await open(page, {
    enabled: false,
    decision: {
      route: "default",
      target: "small",
      score: 0.4621,
      reason: "complexity",
      tier: "simple",
      signals: ["stalled tool loop"],
      scores: [],
    },
  });
  await navigate(page, "Model catalog");
  await editModel(page, "agent");
  await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Auto routing");
  const auto = page.getByRole("group", { name: "Auto routing", exact: true });
  await expect(
    auto.getByLabel("Strategy").locator("option[value=trajectory]"),
  ).toHaveCount(0);
  await expect(
    page.getByRole("group", { name: "Trajectory settings" }),
  ).toHaveCount(0);
  expect(calls.some((c) => c.path === "/routing-status")).toBe(false);
});

for (const width of [1440, 390])
  test(`routing test reads a conversation at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { calls } = await open(page, {
      strategy: "trajectory",
      decision: {
        route: "complex",
        target: "big",
        score: 1,
        reason: "override",
        tier: "complex",
        strategy: "trajectory",
        override: "repeated_failure",
        direction: "up",
        signals: ["repeated failure"],
        window_results: 2,
        stateless: true,
        scores: [],
      },
    });
    await navigate(page, "Model catalog");
    await editModel(page, "agent");
    await openFold(
      formDialog(page, /^(Create model|Edit .+)$/),
      "Auto routing",
    );
    const auto = page.getByRole("group", { name: "Auto routing", exact: true });
    const messages = [
      { role: "user", content: "make the tests pass" },
      { role: "tool", tool_call_id: "1", content: "1 failed" },
    ];
    await auto
      .getByLabel("Conversation to test")
      .fill(JSON.stringify(messages));
    await auto.getByRole("button", { name: "Test routing" }).click();
    const decision = auto.getByLabel("Routing decision");
    await expect(decision).toContainText("complex → big");
    await expect(decision).toContainText("An override moved the tier up");
    await expect(decision).toContainText("the newest failure repeats");
    await expect(decision).toContainText("one tier up");
    expect(calls.find((c) => c.path === "/auto-routes/test").body).toEqual({
      model: "agent",
      messages,
    });
    await fits(page, "dialog[open]");
  });
