import { formDialog } from "./form-dialog.mjs";
import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

async function open(page, { enabled = true, window = 128000 } = {}) {
  const config = structuredClone(fixtures.config);
  if (config.infrastructure)
    config.infrastructure = {
      ...config.infrastructure,
      parameter_catalog: structuredClone(catalog),
    };
  config.features.context_overflow = enabled;
  config.features.context_window_check = true;
  config.models[0].targets = config.models[0].targets.map((t) => ({
    ...t,
    ...(window ? { max_input_tokens: window } : {}),
  }));
  config.models.push({
    id: "summary-chat",
    capabilities: ["chat"],
    targets: [
      { provider: config.models[0].targets[0].provider, model: "cheap" },
    ],
  });
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    requests.push({ path, method: req.method(), body: req.postDataJSON() });
    if (req.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Synthetic writes are blocked" } },
      });
    const data =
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
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  await page
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  await editModel(page);
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Context and inputs",
  );
  return requests;
}

for (const width of [1440, 390])
  test(`context overflow policy editor at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const requests = await open(page);
    const fields = page.getByRole("group", {
      name: "Context overflow policy",
      exact: true,
    });
    await expect(
      fields.getByRole("checkbox", {
        name: "Decide oversized requests for this alias",
      }),
    ).toBeEnabled();
    await fields
      .getByLabel("Decide oversized requests for this alias", { exact: true })
      .check();
    await fields.getByLabel("Drop the oldest turns", { exact: true }).check();
    await fields
      .getByLabel("Summarize model", { exact: true })
      .selectOption("summary-chat");
    await fields.getByLabel("Summary size (tokens)").fill("10");
    await expect(fields.getByRole("alert")).toContainText(
      "Summary size must be from 64 to 4096 tokens.",
    );
    await fields.getByLabel("Summary size (tokens)").fill("256");
    await fields
      .getByLabel("Move to a larger target that fits", { exact: true })
      .uncheck();
    await fields.getByLabel("Window share after compression (%)").fill("70");
    await expect(fields.getByRole("alert")).toHaveCount(0);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(
      page.getByText("Synthetic writes are blocked", { exact: true }),
    ).toBeVisible();
    const write = requests.find(
      (r) => r.method === "PUT" && r.path.startsWith("/models/"),
    );
    expect(write.body.model.context_overflow).toEqual({
      escalate: false,
      truncate: true,
      summarize_model: "summary-chat",
      summary_max_tokens: 256,
      target_percent: 70,
    });
    expect(errors).toEqual([]);
  });

test("context overflow needs declared windows and is off without the flag", async ({
  page,
}) => {
  await open(page, { enabled: false, window: 0 });
  const fields = page.getByRole("group", {
    name: "Context overflow policy",
    exact: true,
  });
  await expect(fields).toHaveCount(0);
});

test("context overflow refuses a policy without max_input_tokens", async ({
  page,
}) => {
  const requests = await open(page, { window: 0 });
  const fields = page.getByRole("group", {
    name: "Context overflow policy",
    exact: true,
  });
  await fields
    .getByLabel("Decide oversized requests for this alias", { exact: true })
    .check();
  await expect(fields.getByRole("alert")).toContainText(
    "Context overflow needs max_input_tokens on the targets.",
  );
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  expect(requests.some((r) => r.method === "PUT")).toBe(false);
});
