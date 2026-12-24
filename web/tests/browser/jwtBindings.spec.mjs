import { test, expect } from "./audited.mjs";
import { openFold, fixtures } from "./fixtures.mjs";

async function openBindings(
  page,
  { role = "admin", disabled = false, conflict = false } = {},
) {
  const config = structuredClone(fixtures.config);
  config.features.jwt_inference = !disabled;
  config.admin_role = role;
  if (!config.permissions.includes("jwt:manage"))
    config.permissions.push("jwt:manage");
  if (role !== "admin") {
    config.permissions = config.permissions.filter(
      (permission) => permission !== "jwt:manage",
    );
    config.can_manage = false;
    config.can_manage_keys = false;
  }
  const fingerprint = "a".repeat(64),
    writes = [],
    reads = [];
  const bindings = new Map([
    [
      "service-a",
      {
        subject: "service-a",
        key_id: fixtures.keys[0].id,
        disabled: false,
        source: "yaml",
        version: 0,
      },
    ],
  ]);
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    if (path === "/jwt-bindings") {
      if (request.method() !== "GET") {
        const body = request.postDataJSON();
        writes.push({
          method: request.method(),
          body,
          csrf: request.headers()["x-csrf-token"],
        });
        if (
          conflict ||
          body.trust_fingerprint !== fingerprint ||
          body.version !== (bindings.get(body.subject)?.version ?? 0)
        )
          return route.fulfill({
            status: 409,
            json: {
              error: { message: "JWT binding changed; reload before saving" },
            },
          });
        bindings.set(
          body.subject,
          request.method() === "DELETE"
            ? {
                ...body,
                key_id: "",
                disabled: true,
                source: "none",
                version: body.version + 1,
              }
            : { ...body, source: "console", version: body.version + 1 },
        );
        return route.fulfill({ status: 204 });
      }
      reads.push(path);
      return route.fulfill({
        json: {
          trust_fingerprint: fingerprint,
          issuer: "https://issuer.example",
          audience: "gateway-inference",
          bindings: [...bindings.values()],
        },
      });
    }
    if (request.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: {
          error: { message: "Only synthetic JWT binding writes are allowed" },
        },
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
              : path === "/keys"
                ? { data: fixtures.keys }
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
    .locator(".sidebar nav")
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
  if (await nav.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((element) => element.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  await openFold(page.locator(".keys-settings"), "Key settings");
  return {
    panel: page.getByRole("region", { name: "Inference JWT bindings" }),
    writes,
    reads,
    fingerprint,
  };
}

for (const width of [1440, 1280, 390])
  test(`JWT binding lifecycle sends explicit trust, identity version and CSRF at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 960 });
    const { panel, writes, fingerprint } = await openBindings(page);
    await panel
      .getByRole("button", { name: "Add subject binding", exact: true })
      .click();
    await panel.getByLabel("Token subject", { exact: true }).fill("service-b");
    await panel
      .getByLabel("Managed key or service account", { exact: true })
      .selectOption(fixtures.keys[0].id);
    const save = panel.getByRole("button", {
      name: "Save binding",
      exact: true,
    });
    // The primary action is the design system's cyan gradient.
    const background = () =>
      save.evaluate((element) => getComputedStyle(element).backgroundImage);
    expect(await background()).toBe(
      "linear-gradient(rgb(134, 232, 244), rgb(63, 203, 223))",
    );
    if (width === 390) {
      await save.evaluate((element) =>
        element.classList.remove("primary-button"),
      );
      expect(await background()).not.toBe(
        "linear-gradient(rgb(134, 232, 244), rgb(63, 203, 223))",
      );
      await save.evaluate((element) => element.classList.add("primary-button"));
      expect(await background()).toBe(
        "linear-gradient(rgb(134, 232, 244), rgb(63, 203, 223))",
      );
    }
    await panel.screenshot({
      path: `test-results/jwt-bindings-form-${width}.png`,
    });
    await panel
      .getByRole("button", { name: "Save binding", exact: true })
      .click();
    await expect(panel.getByText("service-b", { exact: true })).toBeVisible();
    expect(writes[0]).toEqual({
      method: "PUT",
      csrf: "synthetic-csrf",
      body: {
        subject: "service-b",
        key_id: fixtures.keys[0].id,
        disabled: false,
        version: 0,
        trust_fingerprint: fingerprint,
      },
    });
    await panel
      .getByRole("button", { name: "Edit binding", exact: true })
      .last()
      .click();
    await expect(
      panel.getByLabel("Token subject", { exact: true }),
    ).toHaveAttribute("readonly", "");
    await panel
      .getByLabel("Disable subject authentication", { exact: true })
      .check();
    await panel
      .getByRole("button", { name: "Save binding", exact: true })
      .click();
    await expect.poll(() => writes.length).toBe(2);
    expect(writes[1].body).toMatchObject({
      version: 1,
      disabled: true,
      trust_fingerprint: fingerprint,
    });
    await panel
      .getByRole("button", { name: "Edit binding", exact: true })
      .last()
      .click();
    page.once("dialog", (dialog) => dialog.accept());
    await panel
      .getByRole("button", { name: "Revert override", exact: true })
      .click();
    await expect.poll(() => writes.length).toBe(3);
    expect(writes[2]).toMatchObject({
      method: "DELETE",
      body: {
        subject: "service-b",
        version: 2,
        trust_fingerprint: fingerprint,
      },
    });
    await expect(panel.getByText("Unbound", { exact: true })).toBeVisible();
    const size = await page.evaluate(() => ({
      width: innerWidth,
      scroll: document.documentElement.scrollWidth,
    }));
    expect(size.scroll).toBeLessThanOrEqual(size.width);
    await panel.screenshot({ path: `test-results/jwt-bindings-${width}.png` });
  });

test("JWT binding controls fail closed for roles and flag; conflict preserves the reviewed draft", async ({
  page,
}) => {
  for (const options of [
    { role: "team_admin" },
    { role: "viewer" },
    { role: "operator" },
    { disabled: true },
  ]) {
    const { panel, reads } = await openBindings(page, options);
    await expect(panel).toHaveCount(0);
    expect(reads).toHaveLength(0);
    await page.unrouteAll({ behavior: "wait" });
  }
  const { panel, writes } = await openBindings(page, { conflict: true });
  await panel
    .getByRole("button", { name: "Edit binding", exact: true })
    .click();
  await panel
    .getByLabel("Disable subject authentication", { exact: true })
    .check();
  await panel
    .getByRole("button", { name: "Save binding", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toHaveText(
    "JWT binding changed; reload before saving",
  );
  await expect(
    panel.getByLabel("Disable subject authentication", { exact: true }),
  ).toBeChecked();
  expect(writes[0].body.version).toBe(0);
});
