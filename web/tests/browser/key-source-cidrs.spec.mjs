import {
  chooseKeyModel,
  fillKeyPrincipal,
  newKeyDialog,
} from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { keySetting, openKeySettings } from "./row-menu.mjs";
import { fixtures, openFold } from "./fixtures.mjs";
import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { scrollBelow } from "./page-scroll.mjs";

async function open(
  page,
  {
    width = 1440,
    role = "admin",
    source = "console",
    malformed = false,
    paginated = false,
    declaredID = "Bootstrap.Key",
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const c = structuredClone(fixtures.config);
  c.infrastructure = { parameter_catalog: structuredClone(parameterCatalog) };
  c.features.identity_inventory = paginated;
  c.features.identity_ownership = false;
  c.features.attribution_requirements = false;
  c.features.source_ip_controls = false;
  c.admin_role = role;
  c.can_manage = role === "admin";
  c.can_manage_keys = role === "admin" || role === "team_admin";
  if (role !== "admin")
    c.permissions = c.permissions.filter((p) => !p.endsWith(":manage"));
  const key = {
    ...fixtures.keys[0],
    id: source === "yaml" ? declaredID : "vk_source",
    alias: "Network application",
    source,
    allowed_source_cidrs: ["192.0.2.0/24"],
    source_cidr_version: 0,
  };
  if (paginated && source === "yaml") c.keys = [key];
  let version = 0,
    cidrs = ["192.0.2.0/24"],
    status = 200,
    held = null,
    hold = false,
    writeStatus = 200;
  const writes = [],
    errors = [],
    requests = [];
  page.on("pageerror", (e) => errors.push(e.message));
  const state = () => ({
    id: key.id,
    source,
    allowed_source_cidrs: cidrs,
    version,
    enabled: c.features.source_ip_controls,
  });
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    requests.push(path);
    if (path === `/keys/${key.id}/source-cidrs`) {
      if (req.method() === "GET")
        return route.fulfill({
          status,
          json:
            status === 200
              ? malformed
                ? { ...state(), private_secret: "PRIVATE_SOURCE_POLICY" }
                : state()
              : { error: { message: "PRIVATE_ERROR" } },
        });
      const body = req.postDataJSON();
      writes.push({
        path,
        method: req.method(),
        body,
        csrf: req.headers()["x-csrf-token"],
      });
      if (hold) {
        hold = false;
        await new Promise((resolve) => {
          held = { release: resolve };
        });
      }
      if (writeStatus !== 200)
        return route
          .fulfill({
            status: writeStatus,
            json: { error: { message: "PRIVATE_ERROR" } },
          })
          .catch(() => {});
      expect(body.version).toBe(version);
      version++;
      cidrs = body.allowed_source_cidrs;
      return route.fulfill({ json: state() }).catch(() => {});
    }
    if (path === "/keys" && req.method() === "POST") {
      writes.push({ path, method: "POST", body: req.postDataJSON() });
      return route.fulfill({
        status: 201,
        json: {
          key: {
            ...key,
            allowed_source_cidrs: req.postDataJSON().allowed_source_cidrs,
          },
          secret: "synthetic-new-key",
        },
      });
    }
    if (path === "/keys/page")
      return route.fulfill({
        json: {
          items: source === "yaml" ? [] : [key],
          total: source === "yaml" ? 0 : 1,
          limit: 25,
          offset: 0,
          truncated: false,
        },
      });
    if (path === "/teams/page")
      return route.fulfill({
        json: {
          items: fixtures.teams.map((t) => ({ ...t, status: "active" })),
          total: fixtures.teams.length,
          limit: 25,
          offset: 0,
          truncated: false,
        },
      });
    if (
      path === "/keys" &&
      new URL(req.url()).searchParams.get("source") === "yaml"
    )
      return route.fulfill({ json: { data: [key] } });
    if (req.method() !== "GET") return route.fulfill({ status: 403, json: {} });
    return route.fulfill({
      json:
        path === "/config"
          ? c
          : path === "/session"
            ? { csrf_token: "synthetic-csrf" }
            : path === "/analytics"
              ? fixtures.report
              : path === "/keys"
                ? { data: [key] }
                : path === "/teams"
                  ? { data: fixtures.teams }
                  : path === "/price-book"
                    ? { version: 4, source: "yaml", prices: [] }
                    : { data: [], items: [] },
    });
  });
  await page.goto("/ui/#/keys");
  await page.locator(".app-shell").waitFor();
  if (source === "yaml" && paginated) {
    await openFold(page.locator(".keys-settings"), "Key settings");
    const bootstrap = page.getByRole("region", {
      name: "Declarative bootstrap keys",
      exact: true,
    });
    await expect(bootstrap).toContainText("1 source CIDR restriction");
    await bootstrap.getByRole("button", { name: key.id, exact: true }).click();
  }
  await keySetting(await openKeySettings(page, key.alias), "Source networks")
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  return {
    panel: page.getByRole("region", {
      name: "Key source restrictions",
      exact: true,
    }),
    writes,
    errors,
    requests,
    conflict() {
      version++;
      writeStatus = 409;
    },
    allow() {
      writeStatus = 200;
    },
    deny() {
      writeStatus = 403;
    },
    hold() {
      hold = true;
    },
    held() {
      return held;
    },
    readDeny() {
      status = 403;
    },
  };
}

for (const width of [1440, 390])
  test(`key source policy staging and clearing at ${width}`, async ({
    page,
  }, info) => {
    const { panel, writes, errors } = await open(page, { width });
    await expect(
      panel.getByLabel("Allowed source CIDRs", { exact: true }),
    ).toHaveValue("192.0.2.0/24");
    await expect(panel).toContainText("Enforcement disabled; policy is staged");
    await panel
      .getByLabel("Allowed source CIDRs", { exact: true })
      .fill("2001:db8::f/64");
    await panel
      .getByRole("button", { name: "Save source restrictions", exact: true })
      .click();
    await expect(
      panel.getByLabel("Allowed source CIDRs", { exact: true }),
    ).toHaveValue("2001:db8::/64");
    expect(writes[0].body).toEqual({
      version: 0,
      allowed_source_cidrs: ["2001:db8::/64"],
    });
    expect(writes[0].csrf).toBe("synthetic-csrf");
    await panel.evaluate(scrollBelow, 88);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.screenshot({
      path: info.outputPath(`key-source-${width}-viewport.png`),
    });
    await panel.getByLabel("Allowed source CIDRs", { exact: true }).fill("");
    await panel
      .getByRole("button", { name: "Save source restrictions", exact: true })
      .click();
    await expect.poll(() => writes.length).toBe(2);
    expect(writes[1].body).toEqual({ version: 1, allowed_source_cidrs: [] });
    expect(errors).toEqual([]);
  });
test("source policy conflict retains original guard until explicit reviewed adoption", async ({
  page,
}) => {
  const { panel, writes, conflict, allow } = await open(page);
  const field = panel.getByLabel("Allowed source CIDRs", { exact: true });
  await expect(field).toHaveValue("192.0.2.0/24");
  await field.fill("203.0.113.0/24");
  conflict();
  await panel
    .getByRole("button", { name: "Save source restrictions", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toContainText("original version");
  await panel
    .getByRole("button", { name: "Reload source restrictions", exact: true })
    .click();
  await expect(panel.getByRole("status")).toContainText(
    "Draft version 0; current version 1",
  );
  await expect(field).toHaveValue("203.0.113.0/24");
  await panel
    .getByRole("button", {
      name: "Keep draft with reviewed source version",
      exact: true,
    })
    .click();
  allow();
  await panel
    .getByRole("button", { name: "Save source restrictions", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(2);
  expect(writes.map((w) => w.body.version)).toEqual([0, 1]);
});
for (const options of [{ role: "viewer" }, { source: "yaml" }])
  test(`source policy reads without writes for ${JSON.stringify(options)}`, async ({
    page,
  }) => {
    const { panel, writes } = await open(page, options);
    await expect(panel).toContainText("192.0.2.0/24");
    await expect(panel.locator("textarea")).toHaveCount(0);
    expect(writes).toEqual([]);
  });
test("invalid source CIDRs never send and observed denial cannot renew editing", async ({
  page,
}) => {
  const { panel, writes, deny, allow } = await open(page);
  const field = panel.getByLabel("Allowed source CIDRs", { exact: true });
  await expect(field).toHaveValue("192.0.2.0/24");
  for (const value of [
    "example.com/24",
    "192.0.2.1/24\n192.0.2.0/24",
    "::ffff:192.0.2.1/128",
  ]) {
    await field.fill(value);
    await expect(
      panel.getByRole("button", {
        name: "Save source restrictions",
        exact: true,
      }),
    ).toBeDisabled();
  }
  expect(writes).toEqual([]);
  await field.fill("198.51.100.0/24");
  deny();
  await panel
    .getByRole("button", { name: "Save source restrictions", exact: true })
    .click();
  await expect(panel.locator("textarea")).toHaveCount(0);
  await panel
    .getByRole("button", { name: "Reload source restrictions", exact: true })
    .click();
  await expect(panel).toContainText("read only");
  await expect(panel.locator("textarea")).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("PRIVATE_ERROR");
  await expect(panel).toContainText(
    "Reload the console to recheck permissions",
  );
  await panel
    .getByRole("button", { name: "Close source restrictions", exact: true })
    .click();
  await keySetting(
    await openKeySettings(page, "Network application"),
    "Source networks",
  )
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  await expect(panel).toContainText("read only");
  await expect(panel.locator("textarea")).toHaveCount(0);
  allow();
  await page.reload();
  await keySetting(
    await openKeySettings(page, "Network application"),
    "Source networks",
  )
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  await expect(
    panel.getByLabel("Allowed source CIDRs", { exact: true }),
  ).toHaveValue("192.0.2.0/24");
  expect(writes).toHaveLength(1);
});
test("closing source policy aborts a late mutation and discards its private draft", async ({
  page,
}) => {
  const { panel, hold, held, errors } = await open(page);
  await expect(
    panel.getByLabel("Allowed source CIDRs", { exact: true }),
  ).toHaveValue("192.0.2.0/24");
  await panel
    .getByLabel("Allowed source CIDRs", { exact: true })
    .fill("198.51.100.0/24");
  hold();
  await panel
    .getByRole("button", { name: "Save source restrictions", exact: true })
    .click();
  await expect.poll(() => !!held()).toBe(true);
  await panel
    .getByRole("button", { name: "Close source restrictions", exact: true })
    .click();
  held().release();
  await expect(panel).toHaveCount(0);
  expect(errors).toEqual([]);
});
test("malformed source policy never exposes private diagnostics or editable state", async ({
  page,
}) => {
  const { panel } = await open(page, { malformed: true });
  await expect(panel.getByRole("alert")).toContainText("unavailable");
  await expect(panel.locator("textarea")).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("PRIVATE_SOURCE_POLICY");
});

test("key creation sends canonical source CIDRs while enforcement is staged", async ({
  page,
}) => {
  const { panel, writes } = await open(page);
  await panel
    .getByRole("button", { name: "Close source restrictions", exact: true })
    .click();
  await page
    .locator(".key-detail")
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await newKeyDialog(page)
    .getByRole("textbox", { name: "Name", exact: true })
    .fill("Scoped creation");
  await fillKeyPrincipal(newKeyDialog(page), "source-app");
  await newKeyDialog(page)
    .getByRole("combobox", { name: "Team", exact: true })
    .selectOption(fixtures.teams[0].id);
  await chooseKeyModel(newKeyDialog(page), fixtures.config.models[0].id);
  await openFold(newKeyDialog(page), "Restrictions");
  await newKeyDialog(page)
    .getByLabel("Allowed source CIDRs", { exact: true })
    .fill("198.51.100.15/24");
  await newKeyDialog(page)
    .getByRole("button", { name: "Create key", exact: true })
    .click();
  await expect
    .poll(() => writes.filter((w) => w.method === "POST").length)
    .toBe(1);
  expect(
    writes.find((w) => w.method === "POST").body.allowed_source_cidrs,
  ).toEqual(["198.51.100.0/24"]);
});

test("paginated inventory preserves the declared-key source policy inspector", async ({
  page,
}) => {
  const { panel, writes } = await open(page, {
    source: "yaml",
    paginated: true,
  });
  await expect(panel).toContainText("192.0.2.0/24");
  await expect(panel).toContainText("managed in YAML");
  await expect(panel.locator("textarea")).toHaveCount(0);
  expect(writes).toEqual([]);
});

test("dot-only declared key uses authorized snapshot without a normalized policy URL", async ({
  page,
}) => {
  const { panel, writes, requests, errors } = await open(page, {
    source: "yaml",
    paginated: true,
    declaredID: ".",
  });
  await expect(panel).toContainText("192.0.2.0/24");
  await expect(panel).toContainText("Declared startup snapshot");
  await expect(panel.locator("textarea")).toHaveCount(0);
  await expect(
    panel.getByRole("button", {
      name: "Reload source restrictions",
      exact: true,
    }),
  ).toHaveCount(0);
  expect(requests.filter((path) => path.includes("source-cidrs"))).toEqual([]);
  expect(writes).toEqual([]);
  expect(errors).toEqual([]);
});
