import { test, expect } from "./audited.mjs";
import { fixtures, openSettingsGroup, controlHeight } from "./fixtures.mjs";
import { mfaCatalog } from "../federatedMFAFixtures.mjs";
import { scrollBelow } from "./page-scroll.mjs";
async function open(
  page,
  { mode = "success", viewer = false, drift = false } = {},
) {
  const config = structuredClone(fixtures.config);
  config.version = 7;
  config.features.federated_mfa = false;
  config.features.saml_management = false;
  config.permissions.push("federated_mfa:manage");
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (p) => p !== "federated_mfa:manage",
    );
  }
  let state = mfaCatalog(),
    held = null;
  if (drift) {
    state.base_mismatch = true;
    state.stored_base_fingerprint = "b".repeat(64);
  }
  const calls = [],
    writes = [],
    errors = [];
  page.on("pageerror", (e) => errors.push(e.name));
  await page.route("**/api/v1/admin/**", async (route) => {
    const r = route.request(),
      path = new URL(r.url()).pathname.replace("/api/v1/admin", "");
    calls.push({ path, method: r.method() });
    if (path === "/security/federated-mfa" && r.method() === "GET")
      return route.fulfill({ json: state });
    if (path.startsWith("/security/federated-mfa") && r.method() !== "GET") {
      writes.push({
        path,
        method: r.method(),
        body: r.postDataJSON(),
        csrf: r.headers()["x-csrf-token"],
      });
      if (mode === "held") {
        held = route;
        return;
      }
      if (mode === "conflict" || mode === "denied")
        return route.fulfill({
          status: mode === "conflict" ? 409 : 403,
          json: {
            error: {
              message:
                mode === "conflict"
                  ? "Reviewed MFA conflict"
                  : "MFA authority revoked",
            },
          },
        });
      if (r.method() === "PUT") {
        state.override = r.postDataJSON().federated_mfa;
        state.effective = structuredClone(state.override);
        state.source = "console";
      } else if (r.method() === "DELETE") {
        state.override = null;
        state.effective = structuredClone(state.declared);
        state.source = "yaml";
      } else {
        state.base_mismatch = false;
        state.stored_base_fingerprint = state.base_fingerprint;
      }
      state.version++;
      return route.fulfill({ status: 204 });
    }
    if (path === "/price-book")
      return route.fulfill({
        json: {
          version: config.version,
          source: "yaml",
          prices: config.price_book ?? [],
        },
      });
    const json =
      path === "/session"
        ? { csrf_token: "synthetic-mfa-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/users"
              ? { data: [] }
              : path === "/teams"
                ? { data: fixtures.teams }
                : { data: [], items: [], providers: [] };
    return route.fulfill({ json });
  });
  await page.goto("/ui/#/configuration");
  await openSettingsGroup(page, "Access control");
  await openSettingsGroup(page, "Cost attribution");
  await expect(
    page.getByRole("heading", { name: "Settings & sources", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", {
      name: "Manual price book revisions",
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page.getByRole("alert").filter({ hasText: "This page failed to render" }),
  ).toHaveCount(0);
  return {
    calls,
    writes,
    errors,
    held: () => held,
    release: () => held.fulfill({ status: 204 }).catch(() => {}),
  };
}
const panel = (p) =>
  p.getByRole("region", { name: "Federated MFA proof", exact: true });
for (const width of [1440, 390])
  test(`federated MFA typed editor at ${width} stages exact proof and zero age with enforcement off`, async ({
    page,
  }, info) => {
    await page.setViewportSize({ width, height: 1100 });
    const f = await open(page),
      p = panel(page);
    await expect(p).toContainText(
      "A provider with a configured requirement cannot sign in",
    );
    await p
      .getByRole("button", { name: "Review MFA requirements", exact: true })
      .click();
    const row = p.getByRole("region", {
      name: "MFA requirement work",
      exact: true,
    });
    await row
      .getByRole("combobox", { name: "Signed context claim", exact: true })
      .selectOption("acrs");
    await row
      .getByRole("textbox", {
        name: "Accepted OIDC contexts (any exact value)",
        exact: true,
      })
      .fill("c1\nc2");
    await row
      .getByRole("textbox", {
        name: "Required AMR methods (all exact values)",
        exact: true,
      })
      .fill("otp\nhwk");
    await row
      .getByRole("spinbutton", {
        name: "Maximum authentication age (seconds; blank means no age requirement)",
        exact: true,
      })
      .fill("0");
    await expect(row).toContainText(
      "a context must be bound to an enforced Conditional Access",
    );
    const styles = await row
      .locator("input,textarea,select")
      .evaluateAll((ns) =>
        ns.map((n) => {
          const b = n.getBoundingClientRect(),
            s = getComputedStyle(n);
          return {
            left: b.left,
            right: b.right,
            height: b.height,
            background: s.backgroundColor,
            box: s.boxSizing,
          };
        }),
      );
    for (const s of styles) {
      expect(s.left).toBeGreaterThanOrEqual(0);
      expect(s.right).toBeLessThanOrEqual(width + 1);
      expect(s.height).toBeGreaterThanOrEqual(await controlHeight(page));
      expect(s.background).not.toBe("rgb(255, 255, 255)");
      expect(s.box).toBe("border-box");
    }
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await row.evaluate(scrollBelow, 90);
    await page.screenshot({ path: info.outputPath(`mfa-editor-${width}.png`) });
    await p
      .getByRole("button", { name: "Save MFA requirements", exact: true })
      .click();
    await expect(
      p.getByRole("button", { name: "Review MFA requirements", exact: true }),
    ).toBeVisible();
    expect(f.writes).toHaveLength(1);
    expect(f.writes[0].body.version).toBe(7);
    expect(f.writes[0].body.expected_base_fingerprint).toBe("a".repeat(64));
    expect(f.writes[0].csrf).toBe("synthetic-mfa-csrf");
    const work = f.writes[0].body.federated_mfa.find(
      (v) => v.provider_id === "work",
    );
    expect(work).toEqual({
      provider_id: "work",
      oidc: {
        context_claim: "acrs",
        allowed_acr: ["c1", "c2"],
        required_amr: ["otp", "hwk"],
        max_auth_age_seconds: 0,
      },
    });
    expect(
      f.writes[0].body.federated_mfa.find((v) => v.provider_id === "saml").saml
        .max_auth_age_seconds,
    ).toBeNull();
    expect(f.errors).toEqual([]);
  });
test("MFA invalid proof does not mutate and conflict retains the reviewed CAS and draft", async ({
  page,
}) => {
  const f = await open(page, { mode: "conflict" }),
    p = panel(page);
  await p
    .getByRole("button", { name: "Review MFA requirements", exact: true })
    .click();
  const row = p.getByRole("region", {
    name: "MFA requirement work",
    exact: true,
  });
  await row
    .getByRole("textbox", {
      name: "Accepted OIDC contexts (any exact value)",
      exact: true,
    })
    .fill("");
  await row
    .getByRole("textbox", {
      name: "Required AMR methods (all exact values)",
      exact: true,
    })
    .fill("");
  await expect(
    p.getByRole("button", { name: "Save MFA requirements", exact: true }),
  ).toBeDisabled();
  expect(f.writes).toHaveLength(0);
  await row
    .getByRole("textbox", {
      name: "Required AMR methods (all exact values)",
      exact: true,
    })
    .fill("otp");
  await p
    .getByRole("button", { name: "Save MFA requirements", exact: true })
    .click();
  await expect(
    p.getByRole("alert").filter({ hasText: "Reviewed MFA conflict" }),
  ).toBeVisible();
  await expect(
    row.getByRole("textbox", {
      name: "Required AMR methods (all exact values)",
      exact: true,
    }),
  ).toHaveValue("otp");
  await p
    .getByRole("button", { name: "Save MFA requirements", exact: true })
    .click();
  await expect.poll(() => f.writes.length).toBe(2);
  expect(f.writes.map((v) => v.body.version)).toEqual([7, 7]);
});
test("MFA denial discards drafts and a same-config remount cannot renew write authority", async ({
  page,
}) => {
  const f = await open(page, { mode: "denied" }),
    p = panel(page);
  await p
    .getByRole("button", { name: "Review MFA requirements", exact: true })
    .click();
  await p
    .getByRole("button", { name: "Save MFA requirements", exact: true })
    .click();
  await expect(p).toContainText(
    "Access changed. Recheck permissions and reload the console",
  );
  await expect(
    p.getByRole("form", { name: "Federated MFA policy editor", exact: true }),
  ).toHaveCount(0);
  await page.evaluate(() => (location.hash = "#/access"));
  await expect(
    page.getByRole("heading", { name: "API reference", exact: true }),
  ).toBeVisible();
  await page.evaluate(() => (location.hash = "#/configuration"));
  await openSettingsGroup(page, "Access control");
  await expect(
    p.getByRole("button", { name: "Review MFA requirements", exact: true }),
  ).toBeDisabled();
  expect(f.writes).toHaveLength(1);
});
test("closing MFA review aborts a late committed response without restoring the editor", async ({
  page,
}) => {
  const f = await open(page, { mode: "held" }),
    p = panel(page);
  await p
    .getByRole("button", { name: "Review MFA requirements", exact: true })
    .click();
  await p
    .getByRole("button", { name: "Save MFA requirements", exact: true })
    .click();
  await expect.poll(() => !!f.held()).toBe(true);
  await p
    .getByRole("button", { name: "Close MFA review", exact: true })
    .click();
  await f.release();
  await expect(
    p.getByRole("form", { name: "Federated MFA policy editor", exact: true }),
  ).toHaveCount(0);
  expect(
    f.calls.filter(
      (r) => r.path === "/security/federated-mfa" && r.method === "GET",
    ),
  ).toHaveLength(1);
});
test("global readers without the dedicated MFA permission do not fetch this policy", async ({
  page,
}) => {
  const f = await open(page, { viewer: true });
  await expect(panel(page)).toHaveCount(0);
  expect(
    f.calls.filter((r) => r.path.includes("/security/federated-mfa")),
  ).toEqual([]);
});
