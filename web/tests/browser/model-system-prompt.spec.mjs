import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";
import { trustedParameterCatalog } from "../../src/parameterCatalog.ts";
async function patchConfig(page, patch) {
  await page.evaluate((patch) => {
    const node = document.querySelector(".content"),
      key = Object.keys(node).find((k) => k.startsWith("__reactFiber$"));
    let fiber = node[key];
    while (fiber) {
      let hook = fiber.memoizedState;
      while (hook && typeof hook === "object") {
        const v = hook.memoizedState;
        if (
          v?.features?.admin_model_editor !== undefined &&
          v?.permissions &&
          hook.queue?.dispatch
        ) {
          hook.queue.dispatch({ ...v, ...patch });
          return;
        }
        hook = hook.next;
      }
      fiber = fiber.return;
    }
    throw Error("Config fixture missing");
  }, patch);
  await page.evaluate(
    () =>
      new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))),
  );
}
async function open(
  page,
  { width = 1440, operator = false, held = false } = {},
) {
  await page.setViewportSize({ width, height: 1100 });
  const config = structuredClone(fixtures.config);
  config.infrastructure = { parameter_catalog: trustedParameterCatalog(20) };
  config.features.system_prompt = true;
  config.features.prompt_registry = true;
  config.target_condition_access = { write: true };
  config.system_prompt_access = { write: !operator };
  if (operator) config.admin_role = "operator";
  config.permissions.push("prompts:read");
  config.models[0].system_prompt = {
    prompt_id: "policy.static",
    owner_team: fixtures.teams[0].id,
    revision: 1,
  };
  const writes = [],
    reads = [],
    errors = [];
  let release, finish;
  const settled = new Promise((r) => (finish = r));
  page.on("pageerror", (e) => errors.push(e.message));
  const entry = {
    id: "policy.published",
    team: fixtures.teams[0].id,
    name: "Private picker title",
    description: "",
    version: 3,
    current_revision: 2,
    published_revision: 2,
    revision_count: 2,
    source: "console",
    declared: false,
    base_changed: false,
    base_fingerprint: "",
    disabled: false,
    deleted: false,
    owner_active: true,
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      u = new URL(req.url()),
      path = u.pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push(req.postDataJSON());
      return route.fulfill({
        status: 409,
        json: { error: { message: "Synthetic conflict" } },
      });
    }
    reads.push(path);
    const delayed = path === "/prompts" && held;
    if (delayed) {
      held = false;
      await new Promise((r) => (release = r));
    }
    const data =
      path === "/config"
        ? config
        : path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/catalog/models"
            ? fixtures.catalog
            : path === "/teams"
              ? { data: fixtures.teams }
              : path === "/analytics"
                ? fixtures.report
                : path === "/prompts"
                  ? { items: [entry], has_more: false, next_offset: 0 }
                  : { items: [] };
    return route
      .fulfill({ json: data })
      .catch(() => {})
      .finally(() => {
        if (delayed) finish();
      });
  });
  await page.goto("/ui/#/models");
  await page.locator(".app-shell").waitFor();
  await editModel(page);
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Prompt and passthrough",
  );
  return {
    config,
    writes,
    reads,
    errors,
    release: async () => {
      release?.();
      await settled;
    },
  };
}
for (const width of [1440, 390])
  test(`mandatory prompt picker preserves complete reference at ${width}px`, async ({
    page,
  }) => {
    const s = await open(page, { width });
    const group = page.getByRole("group", {
      name: "Mandatory system prompt",
      exact: true,
    });
    await expect(
      group
        .getByRole("combobox", {
          name: "Published registry prompt",
          exact: true,
        })
        .locator("option"),
    ).toHaveCount(2);
    await group
      .getByRole("combobox", { name: "Published registry prompt", exact: true })
      .selectOption("policy.published");
    await group
      .getByRole("combobox", { name: "Instruction position", exact: true })
      .selectOption("prepend");
    const box = await group.getByRole("checkbox").boundingBox();
    expect(box.width).toBeGreaterThanOrEqual(12);
    expect(box.width).toBeLessThanOrEqual(24);
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(page.locator(".form-error")).toContainText(
      "Synthetic conflict",
    );
    expect(s.writes[0].model.system_prompt).toEqual({
      prompt_id: "policy.published",
      owner_team: fixtures.teams[0].id,
      revision: 2,
      position: "prepend",
    });
    expect(s.reads.some((p) => p.startsWith("/prompts/"))).toBe(false);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    expect(s.errors).toEqual([]);
  });
test("operator preserves an unchanged binding without fetching any prompt inventory or content", async ({
  page,
}) => {
  const s = await open(page, { operator: true });
  await expect(
    page.getByRole("textbox", { name: "Prompt ID", exact: true }),
  ).toBeDisabled();
  await expect(
    page.getByRole("button", { name: "Save model", exact: true }),
  ).toBeEnabled();
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Timeouts and retries",
  );
  await page
    .getByRole("textbox", { name: "Upstream request timeout", exact: true })
    .fill("15s");
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  await expect(page.locator(".form-error")).toContainText("Synthetic conflict");
  expect(s.writes[0].model.system_prompt).toEqual(
    s.config.models[0].system_prompt,
  );
  expect(s.reads.filter((p) => p.startsWith("/prompts"))).toEqual([]);
});
test("late private inventory cannot reappear after authority is revoked", async ({
  page,
}) => {
  const s = await open(page, { held: true });
  await expect
    .poll(() => s.reads.filter((p) => p === "/prompts").length)
    .toBe(1);
  await patchConfig(page, {
    admin_role: "operator",
    system_prompt_access: { write: false },
  });
  await expect(
    page.getByRole("group", { name: "Mandatory system prompt", exact: true }),
  ).toHaveCount(0);
  await s.release();
  await page.evaluate(
    () =>
      new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))),
  );
  await expect(
    page.getByRole("option", { name: /Private picker title/ }),
  ).toHaveCount(0);
  expect(s.writes).toEqual([]);
  expect(s.errors).toEqual([]);
});
test("cancelling a pending inventory discards its editor before another draft opens", async ({
  page,
}) => {
  const s = await open(page, { held: true });
  await expect
    .poll(() => s.reads.filter((p) => p === "/prompts").length)
    .toBe(1);
  await page.getByRole("button", { name: "Cancel", exact: true }).click();
  await editModel(page);
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Prompt and passthrough",
  );
  await page
    .getByRole("textbox", { name: "Prompt ID", exact: true })
    .fill("fresh.draft");
  await s.release();
  await page.evaluate(
    () =>
      new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))),
  );
  await expect(
    page.getByRole("textbox", { name: "Prompt ID", exact: true }),
  ).toHaveValue("fresh.draft");
  expect(s.writes).toEqual([]);
});
