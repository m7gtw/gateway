import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { trustedParameterCatalog } from "../../src/parameterCatalog.ts";
async function open(
  page,
  {
    width = 1440,
    write = true,
    flag = true,
    hold = false,
    code = 409,
    condition = true,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.infrastructure = { parameter_catalog: trustedParameterCatalog(19) };
  config.target_condition_access = { write };
  config.features.conditional_routing = flag;
  config.models[0].targets = [
    {
      provider: "openai",
      model: "exact",
      when: {
        key_ids: ["foo/bar"],
        team_ids: ["team_platform"],
        tags: { region: ["EU", "US"] },
      },
    },
  ];
  if (!condition) delete config.models[0].targets[0].when;
  const writes = [],
    errors = [],
    gets = [];
  let release = null,
    finish;
  const settled = new Promise((r) => (finish = r));
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push(req.postDataJSON());
      if (hold) {
        hold = false;
        await new Promise((r) => (release = r));
      }
      return route
        .fulfill({
          status: code,
          json:
            code === 200
              ? { version: config.version + 1 }
              : {
                  error: {
                    message: code === 403 ? "Denied" : "Synthetic conflict",
                  },
                },
        })
        .catch(() => {})
        .finally(() => finish());
    }
    gets.push(path);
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
                : { items: [] };
    return route.fulfill({ json: data }).catch(() => {});
  });
  await page.goto("/ui/#/models");
  await page.locator(".app-shell").waitFor();
  await page
    .getByRole("button", { name: "Edit routing", exact: true })
    .first()
    .click();
  return {
    writes,
    errors,
    gets,
    release: async () => {
      release?.();
      await settled;
    },
    config,
  };
}
for (const width of [1440, 390])
  test(`target conditions preserve exact IDs and reviewed version on conflict at ${width}px`, async ({
    page,
  }, testInfo) => {
    const state = await open(page, { width, flag: false });
    const group = page.getByRole("group", {
      name: "Target eligibility",
      exact: true,
    });
    await expect(group).toContainText("returns 503");
    await expect(group.getByRole("checkbox")).toHaveCSS("width", "16px");
    await group.scrollIntoViewIfNeeded();
    await page.screenshot({
      path: testInfo.outputPath(`target-when-${width}.png`),
    });
    await group
      .getByRole("textbox", { name: "Allowed key IDs", exact: true })
      .fill("foo/bar\nBootstrap.Key");
    await group
      .getByRole("textbox", { name: "Admitted tag: region", exact: true })
      .fill("EU\nUS");
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(page.locator(".form-error")).toContainText(
      "Synthetic conflict",
    );
    expect(state.writes).toHaveLength(1);
    expect(state.writes[0].version).toBe(state.config.version);
    expect(state.writes[0].model.targets[0].when).toEqual({
      key_ids: ["foo/bar", "Bootstrap.Key"],
      team_ids: ["team_platform"],
      tags: { region: ["EU", "US"] },
    });
    await expect(
      group.getByRole("textbox", { name: "Allowed key IDs", exact: true }),
    ).toHaveValue("foo/bar\nBootstrap.Key");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    expect(state.errors).toEqual([]);
  });
test("read-only conditional model retains inspection and disables mutation", async ({
  page,
}) => {
  await open(page, { write: false });
  await expect(
    page.getByRole("button", { name: "Save model", exact: true }),
  ).toBeDisabled();
  await expect(
    page.getByRole("textbox", { name: "Allowed key IDs", exact: true }),
  ).toHaveValue("foo/bar");
  await expect(
    page.getByRole("textbox", { name: "Allowed key IDs", exact: true }),
  ).toBeDisabled();
});
test("a cancelled held save cannot overwrite or close a new editor with the same authority", async ({
  page,
}) => {
  const state = await open(page, { hold: true, code: 200 });
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  await expect.poll(() => state.writes.length).toBe(1);
  await page.getByRole("button", { name: "Cancel", exact: true }).click();
  await page
    .getByRole("button", { name: "Edit routing", exact: true })
    .first()
    .click();
  const group = page.getByRole("group", {
    name: "Target eligibility",
    exact: true,
  });
  await group
    .getByRole("textbox", { name: "Allowed key IDs", exact: true })
    .fill("reviewed_new_key");
  const reads = state.gets.length;
  await state.release();
  await page.evaluate(
    () =>
      new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))),
  );
  await expect(
    group.getByRole("textbox", { name: "Allowed key IDs", exact: true }),
  ).toHaveValue("reviewed_new_key");
  expect(state.gets.length).toBe(reads);
  expect(state.errors).toEqual([]);
});

for (const dimension of ["team", "tag"])
  test(`a new ${dimension}-only condition never invents an empty key dimension`, async ({
    page,
  }) => {
    const state = await open(page, { condition: false });
    const group = page.getByRole("group", {
      name: "Target eligibility",
      exact: true,
    });
    await group
      .getByRole("checkbox", {
        name: "Restrict this target by server identity or admitted tags",
        exact: true,
      })
      .check();
    if (dimension === "team")
      await group
        .getByRole("textbox", { name: "Allowed team IDs", exact: true })
        .fill("team_platform");
    else {
      await group
        .getByRole("textbox", { name: "New admitted tag name", exact: true })
        .fill("region");
      await group
        .getByRole("button", { name: "Add tag condition", exact: true })
        .click();
      await group
        .getByRole("textbox", { name: "Admitted tag: region", exact: true })
        .fill("EU");
    }
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(page.locator(".form-error")).toContainText(
      "Synthetic conflict",
    );
    expect(state.writes).toHaveLength(1);
    expect(state.writes[0].model.targets[0].when).toEqual(
      dimension === "team"
        ? { team_ids: ["team_platform"] }
        : { tags: { region: ["EU"] } },
    );
  });
