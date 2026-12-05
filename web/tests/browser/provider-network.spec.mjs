import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
const refs = {
  ca_file_env: ["GLOBAL_CA", "OWN_CA"],
  client_cert_file_env: ["OWN_CERT"],
  client_key_file_env: ["OWN_KEY"],
  proxy_url_env: ["GLOBAL_PROXY"],
};
const globals = {
  ca_file_env: ["GLOBAL_CA"],
  client_cert_file_env: [],
  client_key_file_env: [],
  proxy_url_env: ["GLOBAL_PROXY"],
};
async function open(
  page,
  { write = true, role = "admin", denied = false, spares = [] } = {},
) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    parameter_catalog: structuredClone(parameterCatalog),
  };
  config.features.provider_network = true;
  config.features.provider_presets = false;
  config.features.provider_management = true;
  config.features.provider_catalog = true;
  config.admin_role = role;
  config.provider_network_access = write
    ? { write: true, global_references: globals }
    : { write: false };
  config.providers = [
    {
      id: "network",
      protocol: "openai",
      base_url: "https://api.example.invalid/v1",
      source: "console",
      auth_type: "bearer",
      credential_configured: true,
      network_policy: {
        configured: true,
        source: "console",
        inherits_global: false,
        ca_configured: true,
        mtls_configured: false,
        proxy_configured: false,
        no_proxy_rules: 0,
        operational_enabled: true,
      },
      ...(write
        ? { network: { ca_file_env: "OWN_CA" }, network_references: refs }
        : {}),
    },
  ];
  for (const id of spares)
    config.providers.push({
      id,
      protocol: "openai",
      base_url: `https://${id}.example.invalid/v1`,
      source: "console",
      auth_type: "none",
      credential_configured: false,
      auth: { type: "none" },
    });
  const removals = [];
  const writes = [];
  let completed = 0;
  let held,
    hold = false;
  await page.route("**/api/v1/admin/**", async (route) => {
    const r = route.request(),
      path = new URL(r.url()).pathname.replace("/api/v1/admin", "");
    if (r.method() !== "GET") {
      if (path === "/providers/network") {
        writes.push(r.postDataJSON());
        if (hold) {
          hold = false;
          await new Promise((resolve) => (held = resolve));
        }
        return route
          .fulfill({
            status: denied ? 403 : 200,
            json: denied
              ? { error: { message: "Denied" } }
              : { version: config.version + 1 },
          })
          .catch(() => {})
          .finally(() => {
            completed++;
          });
      }
      const spare = /^\/providers\/(spare[0-9]*)$/.exec(path)?.[1];
      if (r.method() === "DELETE" && spare) {
        // The removal may also change the edited connection's references.
        removals.shift()?.(config);
        config.providers = config.providers.filter((p) => p.id !== spare);
        config.version++;
        return route.fulfill({ json: { version: config.version } });
      }
      return route.fulfill({ json: {} });
    }
    return route.fulfill({
      json:
        path === "/config"
          ? config
          : path === "/session"
            ? { csrf_token: "synthetic-csrf" }
            : path === "/analytics"
              ? fixtures.report
              : { data: [], items: [] },
    });
  });
  await page.goto("/ui/#/providers");
  await page.locator(".app-shell").waitFor();
  const card = page.locator(".catalog-card").filter({
    has: page.getByRole("heading", { name: "network", exact: true }),
  });
  await card.getByRole("button", { name: "Edit", exact: true }).click();
  return {
    writes,
    config,
    removals,
    card,
    form: page.locator("form.identity-form"),
    hold() {
      hold = true;
    },
    release() {
      held?.();
    },
    held: () => held,
    completed: () => completed,
  };
}
test("provider network complete replacement, inherited clear and untouched omission are distinct", async ({
  page,
}) => {
  const state = await open(page, { role: "operator" }),
    f = state.form,
    n = f.getByRole("group", { name: "Provider network", exact: true });
  await expect(
    n.getByRole("combobox", { name: "CA certificate reference", exact: true }),
  ).toHaveValue("OWN_CA");
  await expect(n).toContainText("complete provider profile replaces");
  await expect(
    n
      .getByRole("combobox", { name: "CA certificate reference", exact: true })
      .locator("option"),
  ).toHaveText(["System CA roots", "GLOBAL_CA", "OWN_CA"]);
  await f.getByRole("button", { name: "Save provider", exact: true }).click();
  await expect.poll(() => state.writes.length).toBe(1);
  expect(Object.hasOwn(state.writes[0].provider, "network")).toBe(false);
  await state.card.getByRole("button", { name: "Edit", exact: true }).click();
  await n
    .getByRole("combobox", { name: "Network policy", exact: true })
    .selectOption("inherit");
  await f.getByRole("button", { name: "Save provider", exact: true }).click();
  await expect.poll(() => state.writes.length).toBe(2);
  expect(state.writes[1].provider.network).toBeNull();
  await state.card.getByRole("button", { name: "Edit", exact: true }).click();
  await n
    .getByRole("combobox", { name: "Network policy", exact: true })
    .selectOption("inherit");
  await n
    .getByRole("combobox", { name: "Network policy", exact: true })
    .selectOption("replace");
  await f.getByRole("button", { name: "Save provider", exact: true }).click();
  await expect.poll(() => state.writes.length).toBe(3);
  expect(state.writes[2].provider.network).toEqual({});
});
test("readonly profile reveals no references and cannot write or revert", async ({
  page,
}) => {
  const state = await open(page, { write: false });
  await expect(state.form).toContainText("read-only network profile");
  await expect(
    state.form.getByRole("button", { name: "Save provider", exact: true }),
  ).toBeDisabled();
  await expect(
    state.form.getByRole("combobox", {
      name: "CA certificate reference",
      exact: true,
    }),
  ).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("OWN_CA");
  await state.form.getByRole("button", { name: "Cancel", exact: true }).click();
  await expect(
    state.card.getByRole("button", { name: "Remove", exact: true }),
  ).toBeDisabled();
  expect(state.writes).toHaveLength(0);
});
test("cancelled late replies cannot overwrite a new draft, and observed denial retires reviewed authority", async ({
  page,
}) => {
  const state = await open(page, { denied: true });
  state.hold();
  await state.form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect.poll(() => !!state.held()).toBe(true);
  await state.form.getByRole("button", { name: "Cancel", exact: true }).click();
  await state.card.getByRole("button", { name: "Edit", exact: true }).click();
  const policy = state.form.getByRole("combobox", {
    name: "Network policy",
    exact: true,
  });
  await policy.selectOption("inherit");
  state.release();
  await expect.poll(() => state.completed()).toBe(1);
  await expect(policy).toHaveValue("inherit");
  await state.form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("Denied");
  await expect(state.form).toHaveCount(0);
  await expect(
    state.card.getByRole("button", { name: "Edit", exact: true }),
  ).toHaveCount(0);
  expect(state.writes).toHaveLength(2);
});

test("provider network controls retain the adjacent field theme and readable geometry at desktop and narrow widths", async ({
  page,
}) => {
  const state = await open(page),
    form = state.form,
    panel = form.getByRole("group", { name: "Provider network", exact: true });
  const inspect = () =>
    form.evaluate((form) => {
      const referenceInput = form.querySelector("input[type=url]");
      const reference = getComputedStyle(referenceInput),
        referenceLabel = getComputedStyle(referenceInput.closest("label"));
      const fields = [
        ...form.querySelectorAll(
          ".provider-network-fields select,.provider-network-fields textarea",
        ),
      ];
      return fields.map((el) => {
        const css = getComputedStyle(el),
          bounds = el.getBoundingClientRect(),
          label = getComputedStyle(el.closest("label"));
        return {
          background: css.backgroundColor,
          color: css.color,
          border: css.borderColor,
          expectedBackground: reference.backgroundColor,
          expectedColor: reference.color,
          expectedBorder: reference.borderColor,
          minimum: parseFloat(css.minHeight),
          height: bounds.height,
          boxSizing: css.boxSizing,
          labelColor: label.color,
          labelSize: label.fontSize,
          labelWeight: label.fontWeight,
          expectedLabelColor: referenceLabel.color,
          expectedLabelSize: referenceLabel.fontSize,
          expectedLabelWeight: referenceLabel.fontWeight,
        };
      });
    });
  for (const width of [1440, 390]) {
    await page.setViewportSize({ width, height: 1100 });
    const rows = await inspect();
    expect(rows).toHaveLength(6);
    for (const row of rows) {
      expect(row.background).toBe(row.expectedBackground);
      expect(row.color).toBe(row.expectedColor);
      expect(row.border).toBe(row.expectedBorder);
      expect(row.background).not.toBe("rgb(255, 255, 255)");
      expect(row.minimum).toBeGreaterThanOrEqual(40);
      expect(row.height).toBeGreaterThanOrEqual(row.minimum);
      expect(row.boxSizing).toBe("border-box");
      expect(row.labelColor).toBe(row.expectedLabelColor);
      expect(row.labelSize).toBe(row.expectedLabelSize);
      expect(row.labelWeight).toBe(row.expectedLabelWeight);
    }
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  }
  const control = panel.getByRole("combobox", {
    name: "Network policy",
    exact: true,
  });
  await control.evaluate((el) => {
    el.style.backgroundColor = "white";
    el.closest("label").style.fontWeight = "400";
  });
  const inverse = await inspect();
  expect(inverse[0].background).not.toBe(inverse[0].expectedBackground);
  expect(inverse[0].labelWeight).not.toBe(inverse[0].expectedLabelWeight);
  await control.evaluate((el) => {
    el.style.removeProperty("background-color");
    el.closest("label").style.removeProperty("font-weight");
  });
  const restored = await inspect();
  expect(restored[0].background).toBe(restored[0].expectedBackground);
  expect(restored[0].labelWeight).toBe(restored[0].expectedLabelWeight);
});

test("another connection's removal keeps an open draft; a change to its own references closes it", async ({
  page,
}) => {
  const state = await open(page, { spares: ["spare1", "spare2"] }),
    f = state.form;
  await f.getByLabel("Base URL").fill("https://draft.example.invalid/v1");
  const remove = async (id) => {
    page.once("dialog", (dialog) => dialog.accept());
    await page
      .locator(".catalog-card", {
        has: page.getByRole("heading", { name: id, exact: true }),
      })
      .getByRole("button", { name: "Remove", exact: true })
      .click();
  };
  state.removals.push(() => {});
  await remove("spare1");
  await expect(page.locator(".sidebar")).toContainText("Configuration v5");
  await expect(f.getByLabel("Base URL")).toHaveValue(
    "https://draft.example.invalid/v1",
  );
  state.removals.push((config) => {
    config.providers[0].network_references = {
      ...refs,
      ca_file_env: ["GLOBAL_CA"],
    };
  });
  await remove("spare2");
  await expect(page.locator(".sidebar")).toContainText("Configuration v6");
  await expect(f).toHaveCount(0);
  expect(state.writes).toEqual([]);
});

test("a concurrent removal of the edited connection closes its editor", async ({
  page,
}) => {
  // Without network write the connection carries no references to compare.
  const state = await open(page, { write: false, spares: ["spare1"] }),
    f = state.form;
  await expect(f.getByLabel("Base URL")).toBeVisible();
  state.removals.push((config) => {
    config.providers = config.providers.filter((p) => p.id !== "network");
  });
  page.once("dialog", (dialog) => dialog.accept());
  await page
    .locator(".catalog-card", {
      has: page.getByRole("heading", { name: "spare1", exact: true }),
    })
    .getByRole("button", { name: "Remove", exact: true })
    .click();
  await expect(page.locator(".sidebar")).toContainText("Configuration v5");
  await expect(f).toHaveCount(0);
  expect(state.writes).toEqual([]);
});
