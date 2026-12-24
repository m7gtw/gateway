import { formDialog } from "./form-dialog.mjs";
import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { openModelFold, fixtures, editModel } from "./fixtures.mjs";

async function mockRouting(
  page,
  { disabled = false, unavailable = false, retry = false, auto = false } = {},
) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(catalog),
  };
  if (auto) {
    config.models.push(
      {
        ...structuredClone(config.models[0]),
        id: "plain-chat",
        targets: [config.models[0].targets[0]],
      },
      {
        ...structuredClone(config.models[0]),
        id: "embed",
        capabilities: ["embeddings"],
        targets: [config.models[0].targets[0]],
      },
    );
  }
  if (retry) {
    config.features.inference_retries = true;
    config.models[0].capabilities = ["embeddings"];
    config.models[0].targets = [config.models[0].targets[0]];
  }
  config.features.weighted_routing = !disabled;
  // The panel also opens for routing_strategies alone.
  config.features.routing_strategies = !disabled;
  config.features.destination_limits = !disabled;
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    requests.push({ path, method: req.method(), body: req.postDataJSON() });
    if (req.method() !== "GET") {
      await route.fulfill({
        status: 405,
        json: { error: { message: "Synthetic writes are blocked" } },
      });
      return;
    }
    if (path === "/routing-status") {
      if (unavailable) {
        await route.fulfill({
          status: 503,
          json: { error: { message: "Unavailable" } },
        });
        return;
      }
      await route.fulfill({
        json: {
          scope: "process",
          process_instance_id: "synthetic-routing-process",
          observed_at: "2026-10-23T22:00:00Z",
          aliases: [
            {
              alias: "chat-default",
              strategy: "smooth_weighted",
              responses_ordered: true,
              targets: [
                {
                  index: 0,
                  provider_id: "openai",
                  model_id: "upstream-test",
                  weight: 3,
                  selected: 9,
                },
                {
                  index: 1,
                  provider_id: "deepinfra",
                  model_id: "other-test",
                  weight: 1,
                  selected: 3,
                },
              ],
            },
            // A least_busy alias reads as least busy, with the
            // in-flight count each target is ranked by.
            {
              alias: "local-replicas",
              strategy: "least_busy",
              responses_ordered: false,
              targets: [
                {
                  index: 0,
                  provider_id: "replica-one",
                  model_id: "local-model",
                  weight: 1,
                  selected: 31,
                  in_flight: 4,
                },
                {
                  index: 1,
                  provider_id: "replica-two",
                  model_id: "local-model",
                  weight: 1,
                  selected: 29,
                  in_flight: 2,
                },
              ],
            },
          ],
          destinations: [
            {
              destination_id: "nonsecret-hash",
              provider_id: "openai",
              model_id: "upstream-test",
              retired: false,
              max_concurrency: 3,
              queue_capacity: 5,
              queue_timeout_ms: 1000,
              in_flight: 2,
              queued: 1,
              counters: {
                admitted: 12,
                overflow: 1,
                timeouts: 0,
                canceled: 1,
                removed: 0,
              },
            },
          ],
          totals: {
            in_flight: 2,
            queued: 1,
            overflow: 1,
            timeouts: 0,
            canceled: 1,
          },
        },
      });
      return;
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/catalog/models"
              ? fixtures.catalog
              : path === "/keys"
                ? { data: fixtures.keys }
                : path === "/teams"
                  ? { data: fixtures.teams }
                  : path === "/users"
                    ? { data: fixtures.users }
                    : { items: [] };
    await route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return requests;
}

async function navigate(page, label) {
  const open = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await open.isVisible()) await open.click();
  await page.getByRole("button", { name: label, exact: true }).click();
}

for (const viewport of [
  { width: 1440, height: 1000 },
  { width: 390, height: 844 },
]) {
  test(`routing form and process observations stay usable at ${viewport.width}px`, async ({
    page,
  }) => {
    await page.setViewportSize(viewport);
    const requests = await mockRouting(page);
    await navigate(page, "Providers");
    // Cache and resilience are tabs of Providers.
    if (
      await page.getByRole("tab", { name: "Resilience", exact: true }).count()
    )
      await page.getByRole("tab", { name: "Resilience", exact: true }).click();
    const panel = page.getByRole("region", {
      name: "Routing & destination capacity",
    });
    await expect(
      panel.getByText("smooth weighted · Responses remains ordered", {
        exact: true,
      }),
    ).toBeVisible();
    await expect(
      panel.getByText("openai / upstream-test · weight 3 · first choice of 9", {
        exact: true,
      }),
    ).toBeVisible();
    await expect(panel.getByText("least busy", { exact: true })).toBeVisible();
    await expect(
      panel.getByText(
        "replica-one / local-model · in flight 4 · first choice of 31",
        {
          exact: true,
        },
      ),
    ).toBeVisible();
    await expect(
      panel.getByText(
        "replica-two / local-model · in flight 2 · first choice of 29",
        {
          exact: true,
        },
      ),
    ).toBeVisible();
    await expect(
      panel.getByText("2/3 active · 1/5 queued · wait limit 1000ms", {
        exact: true,
      }),
    ).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await navigate(page, "Model catalog");
    await editModel(page);
    await openModelFold(page, "Routing and health");
    const fields = page
      .getByRole("group", { name: "Target routing and admission" })
      .first();
    await fields.getByLabel("Selection weight", { exact: true }).fill("7");
    await fields
      .getByLabel("Configure destination admission", { exact: true })
      .check();
    await fields
      .getByLabel("Maximum concurrent requests", { exact: true })
      .fill("4");
    await fields.getByLabel("Queue capacity", { exact: true }).fill("6");
    await fields.getByLabel("Queue timeout", { exact: true }).fill("250ms");
    await expect(
      fields.getByLabel("Maximum concurrent requests", { exact: true }),
    ).toBeVisible();
    expect(
      await formDialog(page, /^(Create model|Edit .+)$/).evaluate(
        (element) => element.scrollWidth <= element.clientWidth + 1,
      ),
    ).toBe(true);
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(
      page.getByText("Synthetic writes are blocked", { exact: true }),
    ).toBeVisible();
    const payload = requests.find(
      (r) => r.method === "PUT" && r.path.startsWith("/models/"),
    );
    expect(payload.body.model.targets[0].weight).toBe(7);
    expect(payload.body.model.targets[0].admission).toEqual({
      max_concurrency: 4,
      queue_capacity: 6,
      queue_timeout: "250ms",
    });
  });
}

test("routing flags off hide observations without fetching them", async ({
  page,
}) => {
  const requests = await mockRouting(page, { disabled: true });
  await navigate(page, "Providers");
  // Cache and resilience are tabs of Providers.
  if (await page.getByRole("tab", { name: "Resilience", exact: true }).count())
    await page.getByRole("tab", { name: "Resilience", exact: true }).click();
  await expect(
    page.getByRole("region", { name: "Routing & destination capacity" }),
  ).toHaveCount(0);
  expect(requests.some((r) => r.path === "/routing-status")).toBe(false);
});

test("routing observations fail explicitly instead of showing zero activity", async ({
  page,
}) => {
  await mockRouting(page, { unavailable: true });
  await navigate(page, "Providers");
  // Cache and resilience are tabs of Providers.
  if (await page.getByRole("tab", { name: "Resilience", exact: true }).count())
    await page.getByRole("tab", { name: "Resilience", exact: true }).click();
  const panel = page.getByRole("region", {
    name: "Routing & destination capacity",
  });
  await expect(panel.getByRole("alert")).toContainText(
    "Routing status unavailable",
  );
  await expect(panel.getByText("0 active", { exact: false })).toHaveCount(0);
});

test("V6 retry draft presets stay separate from required and cross-field constraints", async ({
  page,
}) => {
  const requests = await mockRouting(page, { retry: true });
  await navigate(page, "Model catalog");
  await editModel(page);
  await openModelFold(page, "Timeouts and retries");
  const group = page.getByRole("group", { name: "Inference retry policy" });
  await group.getByLabel("Configure inference retry policy").check();
  await expect(group.getByLabel("Total attempts")).toHaveValue("2");
  await expect(group.getByLabel("Initial retry backoff")).toHaveValue("100ms");
  await expect(group.getByLabel("Maximum retry backoff")).toHaveValue("2s");
  await group.getByLabel("Initial retry backoff").fill("500ms");
  await group.getByLabel("Maximum retry backoff").fill("100ms");
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  await expect(page.locator(".form-error")).toContainText(
    "outside its accepted range",
  );
  expect(requests.some((r) => r.method !== "GET")).toBe(false);
});

test("F03 routing controls preserve zero selectors and continuous accepted values", async ({
  page,
}) => {
  const requests = await mockRouting(page, { auto: true });
  await navigate(page, "Model catalog");
  await editModel(page);
  await openModelFold(page, "Auto routing");
  const group = page.getByRole("group", { name: "Auto routing", exact: true });
  await group
    .getByLabel("Route by prompt meaning instead of fixed targets")
    .check();
  const valid = async (label, value) => {
    const field = group.getByLabel(label);
    await field.fill(value);
    expect(await field.evaluate((el) => el.validity.valid)).toBe(true);
  };
  await valid(/^Prompt characters used/, "0");
  await valid(/^Threshold /, "0.955");
  await group.getByLabel(/^Example prompts/).fill("hello");
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  await expect.poll(() => requests.some((r) => r.method === "PUT")).toBe(true);
  expect(
    requests.find((r) => r.method === "PUT").body.model.auto_route,
  ).toMatchObject({ max_input_chars: 0, routes: [{ threshold: 0.955 }] });
  await expect(
    page.getByText("Synthetic writes are blocked", { exact: true }),
  ).toBeVisible();
  await group
    .getByRole("combobox", { name: "Strategy", exact: true })
    .selectOption("complexity");
  await valid("Simple to medium", "0.005");
  await valid("Medium to complex", "0.3456");
  await valid("Complex to reasoning", "0.7891");
  await group
    .getByRole("combobox", { name: "Tier decision", exact: true })
    .selectOption("near_boundary");
  await valid(/^Boundary margin/, "0.0555");
  const timeout = group.getByLabel(/^Classifier timeout/);
  await timeout.fill("99");
  expect(await timeout.evaluate((el) => el.validity.valid)).toBe(false);
  await valid(/^Classifier timeout/, "0");
  await valid(/^Classifier timeout/, "101");
  await group
    .getByLabel("Move one tier up when an agent repeats the same tool call")
    .check();
  const window = group.getByLabel(/^Tool calls to look at/);
  await window.fill("1");
  expect(await window.evaluate((el) => el.validity.valid)).toBe(false);
  await valid(/^Tool calls to look at/, "0");
  await valid(/^Repeats that count as stuck/, "0");
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  // The second save: the last PUT is this one, not the first.
  await expect
    .poll(() => requests.filter((r) => r.method === "PUT").length)
    .toBe(2);
  const body = requests.filter((r) => r.method === "PUT").at(-1).body
    .model.auto_route;
  expect(body.boundaries).toEqual({
    simple_medium: 0.005,
    medium_complex: 0.3456,
    complex_reasoning: 0.7891,
  });
  expect(body.classifier).toMatchObject({
    boundary_margin: 0.0555,
    timeout_ms: 101,
  });
  expect(body.stall_escalation).toEqual({ window: 0, repeat_threshold: 0 });
});

test("auto routing saves modality routing, score tuning and the input an alias takes", async ({
  page,
}) => {
  const requests = await mockRouting(page, { auto: true });
  await navigate(page, "Model catalog");
  await editModel(page);
  await openModelFold(page, "Context and inputs");
  // A plain alias declares the input its models take.
  const input = page.getByRole("group", { name: "Input the alias takes" });
  await input.getByLabel("text", { exact: true }).check();
  await input.getByLabel("image", { exact: true }).check();
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  await expect.poll(() => requests.some((r) => r.method === "PUT")).toBe(true);
  expect(
    requests.find((r) => r.method === "PUT").body.model.input_modalities,
  ).toEqual(["text", "image"]);
  await openModelFold(page, "Auto routing");
  const group = page.getByRole("group", { name: "Auto routing", exact: true });
  await group
    .getByLabel("Route by prompt meaning instead of fixed targets")
    .check();
  // A router does not declare input of its own.
  await expect(input).toHaveCount(0);
  await group
    .getByRole("combobox", { name: "Strategy", exact: true })
    .selectOption("complexity");
  await group
    .getByLabel(/^Send image, audio and file input only to aliases/)
    .check();
  const tuning = group.getByRole("group", {
    name: "Complexity score tuning",
  });
  await tuning.getByLabel("Code", { exact: true }).fill("0.4");
  await tuning.getByLabel(/^Short below/).fill("20");
  await tuning
    .getByLabel(/^Technical terms \(one per line/)
    .fill("kafka\ndebezium\n");
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  await expect
    .poll(() => requests.filter((r) => r.method === "PUT").length)
    .toBe(2);
  const body = requests.filter((r) => r.method === "PUT").at(-1).body
    .model.auto_route;
  expect(body.modality_routing).toBe(true);
  expect(body.complexity).toEqual({
    weights: { code: 0.4 },
    token_thresholds: { simple: 20 },
    keywords: { technical: ["kafka", "debezium"] },
  });
});
