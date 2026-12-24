import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { controlHeight, fixtures, editModel, openFold } from "./fixtures.mjs";
import { trustedParameterCatalog } from "../../src/parameterCatalog.ts";
async function open(
  page,
  {
    width = 1440,
    usage = "none",
    access = { write: true, usage_write: true },
    hold = false,
    inheritedAlias = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 1100 });
  const config = structuredClone(fixtures.config);
  config.infrastructure = { parameter_catalog: trustedParameterCatalog(22) };
  config.features.provider_passthrough = true;
  config.features.provider_passthrough_usage = true;
  config.features.prompt_registry = false;
  config.passthrough_access = access;
  config.target_condition_access = { write: true };
  config.system_prompt_access = { write: true };
  config.admin_role = "operator";
  config.models = [
    {
      id: "native-action",
      targets: [{ provider: config.providers[0].id, model: "reported-model" }],
      capabilities: ["passthrough"],
      passthrough: {
        method: "POST",
        upstream_path: "/native/action",
        include_subpath: false,
        usage_profile: usage,
        allowed_query_params: ["page"],
      },
      source: "console",
      declared: false,
    },
  ];
  if (inheritedAlias) {
    config.features.model_aliases = true;
    config.models.push({
      id: "public-action",
      alias_of: "native-action",
      targets: [],
      source: "console",
      declared: false,
    });
  }
  const writes = [],
    errors = [],
    reads = [];
  let release, complete, started;
  const completed = new Promise((r) => (complete = r));
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push(req.postDataJSON());
      if (hold) {
        hold = false;
        started = true;
        await new Promise((r) => (release = r));
      }
      return route
        .fulfill({
          status: 409,
          json: { error: { message: "Reviewed configuration conflict" } },
        })
        .catch(() => {})
        .finally(() => complete());
    }
    reads.push(path);
    return route.fulfill({
      json:
        path === "/config"
          ? config
          : path === "/session"
            ? { csrf_token: "synthetic-csrf" }
            : path === "/catalog/models"
              ? fixtures.catalog
              : path === "/analytics"
                ? fixtures.report
                : { items: [], data: [] },
    });
  });
  await page.goto("/ui/#/models");
  await page.locator(".app-shell").waitFor();
  await editModel(page, "native-action");
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Prompt and passthrough",
  );
  return {
    config,
    writes,
    errors,
    reads,
    held: () => !!started,
    release: async () => {
      release?.();
      await completed;
    },
  };
}
for (const width of [1440, 390])
  test(`native action editor preserves exact policy and themed geometry at ${width}`, async ({
    page,
  }) => {
    const state = await open(page, { width }),
      group = page.getByRole("group", {
        name: "Native provider passthrough",
        exact: true,
      });
    await expect(group).toContainText(
      "complete configured endpoint and opaque request body action",
    );
    await expect(formDialog(page, /^(Create model|Edit .+)$/)).toContainText(
      "No retry, fallback, cache or model rewrite.",
    );
    await expect(
      formDialog(page, /^(Create model|Edit .+)$/),
    ).not.toContainText("Targets use ordered fallback");
    await expect(
      page.getByRole("group", { name: "Mandatory system prompt", exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByRole("textbox", { name: "passthrough path", exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByRole("combobox", { name: "OpenAI API", exact: true }),
    ).toHaveCount(0);
    await expect(
      group.getByRole("combobox", { name: "HTTP method", exact: true }),
    ).toHaveValue("POST");
    await expect(
      group.getByRole("textbox", { name: "Upstream path", exact: true }),
    ).toHaveValue("/native/action");
    const box = await group.getByRole("checkbox").first().boundingBox();
    expect(box.width).toBeGreaterThanOrEqual(12);
    expect(box.width).toBeLessThanOrEqual(24);
    const style = await group
      .getByRole("combobox", { name: "HTTP method", exact: true })
      .evaluate((el) => {
        const c = getComputedStyle(el);
        return {
          background: c.backgroundColor,
          height: el.getBoundingClientRect().height,
          box: c.boxSizing,
        };
      });
    expect(style.background).not.toBe("rgb(255, 255, 255)");
    expect(style.height).toBeGreaterThanOrEqual(await controlHeight(page));
    expect(style.box).toBe("border-box");
    await group
      .getByRole("textbox", { name: "Upstream path", exact: true })
      .fill("/native/reviewed");
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(page.locator(".form-error")).toContainText(
      "Reviewed configuration conflict",
    );
    expect(state.writes[0].model.passthrough).toEqual({
      ...state.config.models[0].passthrough,
      upstream_path: "/native/reviewed",
    });
    expect(state.writes[0].version).toBe(state.config.version);
    await expect(
      group.getByRole("textbox", { name: "Upstream path", exact: true }),
    ).toHaveValue("/native/reviewed");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    expect(state.errors).toEqual([]);
  });
test("usage license loss keeps inherited policy read-only and never fetches prompt content", async ({
  page,
}) => {
  const state = await open(page, {
      usage: "openai_chat",
      inheritedAlias: true,
      access: { write: true, usage_write: false },
    }),
    group = page.getByRole("group", {
      name: "Native provider passthrough",
      exact: true,
    });
  await expect(
    group.getByRole("combobox", { name: "Usage decoder", exact: true }),
  ).toBeDisabled();
  await expect(
    page.getByRole("button", { name: "Save model", exact: true }),
  ).toBeDisabled();
  await expect(
    page.getByRole("button", { name: "Delete alias", exact: true }),
  ).toBeDisabled();
  expect(state.writes).toEqual([]);
  expect(state.reads.filter((p) => p.startsWith("/prompts"))).toEqual([]);
  await page.getByRole("button", { name: "Close", exact: true }).last().click();
  await editModel(page, "public-action");
  await expect(
    formDialog(page, "Edit public-action").getByRole("group", {
      name: "Native provider passthrough",
      exact: true,
    }),
  ).toHaveCount(0);
  await expect(formDialog(page, /^(Create model|Edit .+)$/)).toContainText(
    "No retry, fallback, cache or model rewrite.",
  );
  await expect(formDialog(page, /^(Create model|Edit .+)$/)).not.toContainText(
    "Targets use ordered fallback",
  );
  await expect(
    page.getByRole("button", { name: "Save model", exact: true }),
  ).toBeDisabled();
  expect(state.writes).toEqual([]);
});
test("cancelled native-action save cannot overwrite a newly reviewed draft", async ({
  page,
}) => {
  const state = await open(page, { hold: true }),
    group = page.getByRole("group", {
      name: "Native provider passthrough",
      exact: true,
    });
  await group
    .getByRole("textbox", { name: "Upstream path", exact: true })
    .fill("/old-draft");
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  await expect.poll(state.held).toBe(true);
  await page.getByRole("button", { name: "Close", exact: true }).last().click();
  await editModel(page, "native-action");
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Prompt and passthrough",
  );
  await group
    .getByRole("textbox", { name: "Upstream path", exact: true })
    .fill("/new-draft");
  await state.release();
  await expect(
    group.getByRole("textbox", { name: "Upstream path", exact: true }),
  ).toHaveValue("/new-draft");
  expect(state.writes).toHaveLength(1);
  expect(state.errors).toEqual([]);
});
