import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { openModelFold, fixtures, editModel, openFold } from "./fixtures.mjs";

async function openEditor(
  page,
  { enabled = true, existing = false, twoTargets = false, claude = false } = {},
) {
  const config = structuredClone(fixtures.config);
  config.features.request_parameter_policy = enabled;
  if (claude) {
    // A Claude target, with attempt timeouts on.
    config.features.attempt_timeouts = true;
    config.providers[0].protocol = "anthropic";
  }
  if (existing) {
    config.models[0].unsupported_parameters = "drop";
    config.models[0].targets[0].request_overrides = { store: false };
    config.models[0].targets[0].max_output_tokens = 512;
  }
  if (twoTargets) {
    config.models[0].targets = [
      { provider: "openai", model: "first", drop_parameters: ["logit_bias"] },
      { provider: "deepinfra", model: "second", drop_parameters: ["user"] },
    ];
  }
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ path, body: req.postDataJSON() });
      return route.fulfill({
        status: 409,
        json: { error: { message: "Synthetic conflict" } },
      });
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/catalog/models"
            ? fixtures.catalog
            : path === "/teams"
              ? { data: fixtures.teams }
              : path === "/analytics"
                ? fixtures.report
                : { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const open = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await open.isVisible()) await open.click();
  await page
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  await editModel(page);
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Request and streaming",
  );
  return writes;
}

for (const width of [1440, 390])
  test(`request parameter policy saves defaults, overrides, ceiling and drops at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await openEditor(page);
    const policy = page
      .getByRole("group", { name: "Target request parameter policy" })
      .first();
    await expect(
      policy.getByRole("button", { name: "+ Add default", exact: true }),
    ).toBeVisible();
    const defaults = policy.getByRole("group", { name: "Defaults" });
    await defaults.getByRole("button", { name: "+ Add default" }).click();
    await defaults.getByLabel("Parameter").selectOption("reasoning_effort");
    await defaults.getByRole("textbox", { name: "Effort" }).fill("high");
    await defaults.getByLabel(/Reasoning summary/).selectOption("auto");
    await defaults.getByRole("button", { name: "+ Add default" }).click();
    await defaults.getByLabel("Parameter").nth(1).selectOption("service_tier");
    await defaults.getByLabel("service_tier value").fill("flex");
    const overrides = policy.getByRole("group", { name: "Overrides" });
    await overrides.getByRole("button", { name: "+ Add override" }).click();
    await overrides.getByLabel("Parameter").selectOption("store");
    await overrides.getByLabel("store value").selectOption("false");
    await policy.getByLabel("Maximum output tokens").fill("2048");
    await policy.getByLabel(/Drop parameters/).fill("logit_bias, user");
    await page
      .getByRole("group", { name: "Unsupported request parameters" })
      .getByLabel("Unsupported parameters")
      .selectOption("drop");
    await page.getByRole("button", { name: /Save/ }).last().click();
    await expect(
      page.getByRole("alert").or(page.locator(".form-error")),
    ).toContainText("Synthetic conflict");
    expect(writes).toHaveLength(1);
    const model = writes[0].body.model;
    expect(model.unsupported_parameters).toBe("drop");
    expect(model.targets[0].request_defaults).toEqual({
      reasoning_effort: { effort: "high", summary: "auto" },
      service_tier: "flex",
    });
    expect(model.targets[0].request_overrides).toEqual({ store: false });
    expect(model.targets[0].max_output_tokens).toBe(2048);
    expect(model.targets[0].drop_parameters).toEqual(["logit_bias", "user"]);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });

for (const width of [1440, 390])
  test(`paths, sampling preset, reasoning summary, thinking mode and attempt timeout at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await openEditor(page, { claude: true });
    await openModelFold(page, "Timeouts and retries");
    const attempt = page.getByLabel("Attempt timeout", { exact: true });
    await expect(attempt).toBeVisible();
    await attempt.fill("20s");
    await page
      .getByLabel("Claude thinking mode")
      .first()
      .selectOption("adaptive");
    const policy = page
      .getByRole("group", { name: "Target request parameter policy" })
      .first();
    const defaults = policy.getByRole("group", { name: "Defaults" });
    await defaults.getByRole("button", { name: "+ Add default" }).click();
    await defaults.getByLabel("Parameter").selectOption("reasoning_summary");
    await defaults.getByLabel("reasoning_summary value").fill("auto");
    await policy
      .getByLabel(/Drop parameters/)
      .fill("tools[*].input_examples, metadata.user_id");
    await policy.getByLabel(/Drop sampling parameters/).check();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.getByRole("button", { name: /Save/ }).last().click();
    await expect(
      page.getByRole("alert").or(page.locator(".form-error")),
    ).toContainText("Synthetic conflict");
    expect(writes).toHaveLength(1);
    const model = writes[0].body.model;
    expect(model.attempt_timeout).toBe("20s");
    expect(model.targets[0].thinking_mode).toBe("adaptive");
    expect(model.targets[0].request_defaults).toEqual({
      reasoning_summary: "auto",
    });
    expect(model.targets[0].drop_parameters).toEqual([
      "tools[*].input_examples",
      "metadata.user_id",
    ]);
    expect(model.targets[0].drop_presets).toEqual(["sampling"]);
  });

test("an attempt timeout outside its range is refused before saving", async ({
  page,
}) => {
  const writes = await openEditor(page, { claude: true });
  await openModelFold(page, "Timeouts and retries");
  await page.getByLabel("Attempt timeout", { exact: true }).fill("50ms");
  await page.getByRole("button", { name: /Save/ }).last().click();
  expect(writes).toHaveLength(0);
});

test("with attempt timeouts off and no stored value the field is hidden", async ({
  page,
}) => {
  const config = await openEditor(page);
  await expect(page.getByLabel("Attempt timeout", { exact: true })).toHaveCount(
    0,
  );
  await expect(page.getByLabel("Claude thinking mode")).toHaveCount(0);
  expect(config).toHaveLength(0);
});

test("flag off keeps a stored policy visible and removable", async ({
  page,
}) => {
  const writes = await openEditor(page, { enabled: false, existing: true });
  const policy = page
    .getByRole("group", { name: "Target request parameter policy" })
    .first();
  await expect(
    policy.getByText(/Request parameter policy disabled/),
  ).toBeVisible();
  await expect(policy.getByLabel("Maximum output tokens")).toHaveValue("512");
  await policy.getByRole("button", { name: "Remove store" }).click();
  await policy.getByLabel("Maximum output tokens").fill("");
  await page
    .getByRole("group", { name: "Unsupported request parameters" })
    .getByLabel("Unsupported parameters")
    .selectOption("refuse");
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes).toHaveLength(1);
  const model = writes[0].body.model;
  expect(model.unsupported_parameters).toBeUndefined();
  expect(model.targets[0].request_overrides).toBeUndefined();
  expect(model.targets[0].max_output_tokens).toBeUndefined();
});

test("removing an earlier target keeps each drop list with its target", async ({
  page,
}) => {
  const writes = await openEditor(page, { twoTargets: true });
  const policies = page.getByRole("group", {
    name: "Target request parameter policy",
  });
  // Typing in the first target gives its editor a local draft.
  await policies
    .first()
    .getByLabel(/Drop parameters/)
    .fill("logit_bias, n");
  await page
    .getByRole("button", { name: "Remove target", exact: true })
    .first()
    .click();
  await expect(policies).toHaveCount(1);
  await expect(policies.first().getByLabel(/Drop parameters/)).toHaveValue(
    "user",
  );
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes).toHaveLength(1);
  expect(writes[0].body.model.targets).toHaveLength(1);
  expect(writes[0].body.model.targets[0].model).toBe("second");
  expect(writes[0].body.model.targets[0].drop_parameters).toEqual(["user"]);
});

test("flag off without a policy shows no request parameter fields", async ({
  page,
}) => {
  await openEditor(page, { enabled: false });
  await expect(
    page.getByRole("group", { name: "Target request parameter policy" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("group", { name: "Unsupported request parameters" }),
  ).toHaveCount(0);
});

test("response models are saved on the target and cleared when emptied", async ({
  page,
}) => {
  const writes = await openEditor(page);
  const field = page.getByLabel("Response models").first();
  await expect(field).toBeVisible();
  await field.fill("gpt-4o-mini-2024-07-18, gpt-4o-mini-2024-12-01");
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.model.targets[0].response_models).toEqual([
    "gpt-4o-mini-2024-07-18",
    "gpt-4o-mini-2024-12-01",
  ]);
  await field.fill("");
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(2);
  expect("response_models" in writes[1].body.model.targets[0]).toBe(false);
});
