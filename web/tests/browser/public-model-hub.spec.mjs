import { formDialog } from "./form-dialog.mjs";
import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

const entry = {
  id: "shared-chat",
  title: "Shared chat",
  description: "A published assistant for support and research.",
  tags: ["support", "research"],
  capabilities: ["chat", "responses"],
};
async function publicPage(
  page,
  { status = 200, body = { data: [entry] }, hold = false } = {},
) {
  const admin = [];
  let release, entered;
  const waiting = new Promise((r) => (release = r)),
    ready = new Promise((r) => (entered = r));
  await page.context().clearCookies();
  // Baseline preview exposes /ui; the native validator separately verifies
  // the new Go /hub route. Serve the identical embedded index under its URL.
  await page.route("**/hub", async (route) =>
    route.fulfill({ response: await page.request.get("/ui") }),
  );
  await page.route("**/api/v1/admin/**", async (route) => {
    admin.push(route.request().url());
    await route.fulfill({ status: 401, json: {} });
  });
  await page.route("**/v1/hub/models", async (route) => {
    entered();
    if (hold) await waiting;
    try {
      await route.fulfill({ status, json: body });
    } catch {}
  });
  await page.goto("/hub");
  return { admin, release, ready };
}
for (const width of [1440, 390])
  test(`public model hub is anonymous, scoped and aligned at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { admin } = await publicPage(page, {
      body: {
        data: [
          {
            ...entry,
            provider: "private-origin",
            upstream: "private-upstream",
          },
          {
            ...entry,
            id: "image-model",
            title: "Image model",
            description: "Published image generation",
            tags: ["design"],
            capabilities: ["images"],
          },
        ],
      },
    });
    await expect(
      page.getByRole("heading", { name: "Find your next model." }),
    ).toBeVisible();
    await expect(
      page.getByRole("heading", { name: "Shared chat", exact: true }),
    ).toBeVisible();
    await expect(page.getByText("private-origin")).toHaveCount(0);
    expect(admin).toEqual([]);
    await page.getByLabel("Search published models").fill("RESEARCH");
    await expect(page.locator(".public-hub-card")).toHaveCount(1);
    await page.getByLabel("Search published models").fill("");
    await page.getByLabel("Published capability").selectOption("images");
    await expect(
      page.getByRole("heading", { name: "Image model", exact: true }),
    ).toBeVisible();
    await expect(page.locator(".public-hub-card")).toHaveCount(1);
    const layout = await page.evaluate(() => ({
      body: document.documentElement.scrollWidth,
      width: innerWidth,
      card: getComputedStyle(document.querySelector(".public-hub-card"))
        .minWidth,
    }));
    expect(layout.body).toBeLessThanOrEqual(layout.width);
    expect(layout.card).toBe("0px");
    await page.getByLabel("Published capability").selectOption("");
    await page.screenshot({
      path: `test-results/public-model-hub-${width}.png`,
      fullPage: true,
    });
    await page
      .locator(".public-hub-card")
      .first()
      .evaluate((element) =>
        element.style.setProperty("min-width", "1600px", "important"),
      );
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeGreaterThan(width);
    await page
      .locator(".public-hub-card")
      .first()
      .evaluate((element) => element.style.removeProperty("min-width"));
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width);
  });
test("public hub handles empty, disabled and malformed data without admin discovery", async ({
  page,
}) => {
  const { admin } = await publicPage(page, { body: { data: [] } });
  await expect(
    page.getByRole("heading", { name: "No models published yet" }),
  ).toBeVisible();
  await page.unroute("**/v1/hub/models");
  await page.route("**/v1/hub/models", (route) =>
    route.fulfill({
      status: 404,
      json: { error: { message: "private implementation detail" } },
    }),
  );
  await page.getByRole("button", { name: "Reload", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText("disabled");
  await expect(page.getByText("private implementation detail")).toHaveCount(0);
  await page.unroute("**/v1/hub/models");
  await page.route("**/v1/hub/models", (route) =>
    route.fulfill({ json: { data: [{ ...entry, tags: null }] } }),
  );
  await page.getByRole("button", { name: "Reload", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText("unavailable");
  await expect(page.locator(".public-hub-card")).toHaveCount(0);
  expect(admin).toEqual([]);
});
test("held public result cannot repopulate console after navigation", async ({
  page,
}) => {
  const state = await publicPage(page, { hold: true });
  await state.ready;
  await page.goto("/ui");
  state.release();
  await expect(
    page.getByRole("heading", { name: "Find your next model." }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("heading", { name: "Shared chat", exact: true }),
  ).toHaveCount(0);
});
async function editor(page, { enabled = true, hub = undefined } = {}) {
  const config = structuredClone(fixtures.config);
  config.features.public_model_hub = enabled;
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(catalog),
  };
  config.features.external_model_catalog = false;
  config.models[0].hub = hub;
  let saved;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() === "PUT" && path.startsWith("/models/")) {
      saved = req.postDataJSON().model;
      return route.fulfill({ json: { version: config.version + 1 } });
    }
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "public-hub-test" } });
    if (path === "/features")
      return route.fulfill({
        json: { version: config.version, features: config.feature_states },
      });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.goto("/ui#/models");
  await editModel(page);
  await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Advanced");
  return { config, saved: () => saved };
}
test("publication editor preserves dormant metadata on unrelated save", async ({
  page,
}) => {
  const hub = {
    published: true,
    title: "Saved title",
    description: "Saved description",
    tags: ["retained"],
  };
  const state = await editor(page, { enabled: false, hub });
  await expect(page.getByLabel("Public title", { exact: true })).toHaveValue(
    "Saved title",
  );
  await expect(page.getByLabel("Public title", { exact: true })).toBeDisabled();
  await page.getByLabel("Disable this alias in the data plane").check();
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  await expect.poll(() => state.saved()).toBeTruthy();
  expect(state.saved().hub).toEqual(hub);
  expect(state.saved().disabled).toBe(true);
});
for (const width of [1440, 390])
  test(`publication editor uses rune bounds and explicit publish at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const state = await editor(page);
    await page.getByLabel("Publish this model's metadata").check();
    await page
      .getByLabel("Public title", { exact: true })
      .fill("🌍".repeat(128));
    await page
      .getByLabel("Public description", { exact: true })
      .fill("Visible to everyone");
    const textStyle = await page
      .getByLabel("Public description", { exact: true })
      .evaluate((element) => ({
        background: getComputedStyle(element).backgroundColor,
        color: getComputedStyle(element).color,
      }));
    expect(textStyle.background).toBe("rgb(12, 24, 35)");
    expect(textStyle.color).toBe("rgb(226, 236, 242)");
    await page.getByLabel("Public tags", { exact: false }).fill("team, shared");
    await page.locator(".publication-fields").screenshot({
      path: `test-results/public-model-publication-${width}.png`,
    });
    expect(
      await formDialog(page, /^(Create model|Edit .+)$/).evaluate(
        (element) => element.scrollWidth <= element.clientWidth,
      ),
    ).toBe(true);
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect.poll(() => state.saved()).toBeTruthy();
    expect(state.saved().hub).toEqual({
      published: true,
      title: "🌍".repeat(128),
      description: "Visible to everyone",
      tags: ["team", "shared"],
    });
  });

test("explicit unpublish uses only reviewed version and refuses conflicts without full save", async ({
  page,
}) => {
  const state = await editor(page, {
    hub: { published: true, title: "Published", description: "", tags: [] },
  });
  const requests = [];
  let conflict = true;
  await page.route("**/api/v1/admin/models/*/unpublish", async (route) => {
    requests.push({
      method: route.request().method(),
      body: route.request().postDataJSON(),
    });
    return conflict
      ? route.fulfill({
          status: 409,
          json: { error: { message: "Synthetic conflict" } },
        })
      : route.fulfill({ json: { version: state.config.version + 1 } });
  });
  await page
    .getByLabel("Public title", { exact: true })
    .fill("Unsaved not published");
  await page
    .getByRole("button", { name: "Unpublish metadata", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Confirm unpublish", exact: true })
    .click();
  await expect(
    page.getByText("Synthetic conflict", { exact: true }),
  ).toBeVisible();
  expect(requests).toEqual([
    { method: "POST", body: { version: state.config.version } },
  ]);
  expect(state.saved()).toBeUndefined();
  await expect(page.getByLabel("Public title", { exact: true })).toHaveValue(
    "Unsaved not published",
  );
  conflict = false;
  state.config.version += 1;
  await page.reload();
  await editModel(page);
  await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Advanced");
  await expect(page.getByLabel("Public title", { exact: true })).toHaveValue(
    "Published",
  );
  await page
    .getByRole("button", { name: "Unpublish metadata", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Confirm unpublish", exact: true })
    .click();
  await expect(
    page.getByRole("heading", { name: "Edit chat-default", exact: true }),
  ).toHaveCount(0);
  expect(requests).toHaveLength(2);
  expect(requests[1].body).toEqual({ version: state.config.version });
  expect(state.saved()).toBeUndefined();
});
