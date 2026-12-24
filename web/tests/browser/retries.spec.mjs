import { revealHelp } from "./fixtures.mjs";
import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

async function openEditor(
  page,
  {
    enabled = true,
    existing = false,
    viewer = false,
    capabilities = ["embeddings", "moderations"],
    extraTarget = false,
    gemini = false,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.features.inference_retries = enabled;
  config.features.gemini_retries = gemini;
  config.models[0].capabilities = capabilities;
  if (extraTarget)
    config.models[0].targets.push({
      provider: "openai",
      model: "synthetic-second-target",
    });
  if (existing)
    config.models[0].retry = {
      max_attempts: 3,
      initial_backoff: "100ms",
      max_backoff: "2s",
    };
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (p) => !p.endsWith(":manage"),
    );
  }
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({
        path,
        body: req.postDataJSON(),
        csrf: req.headers()["x-csrf-token"],
      });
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
  if (!viewer) {
    await editModel(page);
    await openFold(
      formDialog(page, /^(Create model|Edit .+)$/),
      "Timeouts and retries",
    );
  }
  return writes;
}
for (const width of [1440, 390])
  test(`retry policy preserves payload and conflict at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await openEditor(page);
    const policy = page.getByRole("group", { name: "Inference retry policy" });
    await policy.getByLabel("Configure inference retry policy").check();
    await policy.getByLabel("Total attempts").fill("3");
    await policy.getByLabel("Initial retry backoff").fill("200ms");
    await policy.getByLabel("Maximum retry backoff").fill("3s");
    await page.getByRole("button", { name: /Save/ }).last().click();
    await expect(
      page.getByRole("alert").or(page.locator(".form-error")),
    ).toContainText("Synthetic conflict");
    expect(writes).toHaveLength(1);
    expect(writes[0].body.model.retry).toEqual({
      max_attempts: 3,
      initial_backoff: "200ms",
      max_backoff: "3s",
    });
    expect(writes[0].csrf).toBe("synthetic-csrf");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });
test("retry flag off keeps latent policy visible and removable", async ({
  page,
}) => {
  const writes = await openEditor(page, { enabled: false, existing: true });
  const policy = page.getByRole("group", { name: "Inference retry policy" });
  await expect(
    policy.getByText(/Global inference retries disabled/),
  ).toBeVisible();
  await expect(policy.getByLabel("Total attempts")).toHaveValue("3");
  await policy.getByLabel("Configure inference retry policy").uncheck();
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes).toHaveLength(1);
  expect(writes[0].body.model.retry).toBeUndefined();
});
test("viewer cannot open retry mutation editor", async ({ page }) => {
  const writes = await openEditor(page, { viewer: true, existing: true });
  await expect(
    page.getByRole("button", { name: "Edit routing", exact: true }),
  ).toHaveCount(0);
  expect(writes).toHaveLength(0);
});
// Chat, messages and responses aliases take a retry policy, with any
// number of targets (each target gets its own attempts).
test("chat alias with two targets configures a retry policy", async ({
  page,
}) => {
  const writes = await openEditor(page, {
    capabilities: ["chat", "responses"],
    extraTarget: true,
  });
  const policy = page.getByRole("group", { name: "Inference retry policy" });
  await expect(
    await revealHelp(policy, /Each\s+target gets these attempts/),
  ).toBeVisible();
  await expect(policy.getByRole("alert")).toHaveCount(0);
  await policy.getByLabel("Configure inference retry policy").check();
  await policy.getByLabel("Total attempts").fill("2");
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes).toHaveLength(1);
  expect(writes[0].body.model.targets).toHaveLength(2);
  expect(writes[0].body.model.retry).toEqual({
    max_attempts: 2,
    initial_backoff: "100ms",
    max_backoff: "2s",
  });
});
test("alias without a retry capability hides the policy", async ({ page }) => {
  await openEditor(page, { capabilities: ["images"] });
  await expect(
    page.getByRole("group", { name: "Inference retry policy" }),
  ).toHaveCount(0);
});

test("a Gemini generateContent alias offers retries only with gemini_retries", async ({
  page,
}) => {
  await openEditor(page, { capabilities: ["generate_content"] });
  await expect(
    page.getByRole("group", { name: "Inference retry policy" }),
  ).toHaveCount(0);
  await page.unrouteAll({ behavior: "ignoreErrors" });
  await openEditor(page, { capabilities: ["generate_content"], gemini: true });
  const policy = page.getByRole("group", { name: "Inference retry policy" });
  await expect(policy).toContainText("native Gemini generateContent");
});
