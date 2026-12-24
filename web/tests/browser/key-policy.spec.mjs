import { test, expect } from "./audited.mjs";
import { keySetting, openKeySettings } from "./row-menu.mjs";
import { fixtures, revealHelp } from "./fixtures.mjs";
import {
  keyCatalog,
  keySettings,
  keyPolicyFixture,
  scheduleFixture,
} from "../keyPolicyFixtures.mjs";
async function open(
  page,
  {
    width = 1440,
    scheduled = true,
    pending = false,
    denyTags = false,
    holdPrepare = false,
    malformedPolicy = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config),
    key = { ...fixtures.keys[0], id: "vk_sample" };
  config.features.identity_inventory = false;
  config.infrastructure = { parameter_catalog: keyCatalog() };
  Object.assign(config.features, {
    key_rotation: true,
    key_metadata_tags: true,
    key_policies: false,
    key_expiry_warnings: false,
    scheduled_key_rotation: scheduled,
  });
  config.key_policy_view = { policy: keySettings().key_policy, enabled: false };
  if (malformedPolicy)
    config.key_policy_view = {
      policy: { ...keySettings().key_policy, required_tags: null },
      enabled: true,
    };
  config.key_metadata_access = { write: true };
  config.scheduled_rotation_access = { write: scheduled };
  const writes = [],
    errors = [];
  let schedule = pending
      ? {
          ...scheduleFixture(),
          status: "armed",
          confirmed_at: "2030-01-01T00:00:01Z",
        }
      : null,
    tags = { env: "test" },
    tagVersion = 0,
    release,
    done,
    held = false;
  const complete = new Promise((r) => (done = r));
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      u = new URL(request.url()),
      path = u.pathname.replace("/api/v1/admin", ""),
      method = request.method();
    let data;
    if (method !== "GET") {
      const body = request.postDataJSON();
      writes.push({ path, method, body });
      if (path.endsWith("/tags")) {
        if (denyTags)
          return route.fulfill({
            status: 403,
            json: { error: { message: "Metadata access changed" } },
          });
        tags = body.tags;
        tagVersion++;
        data = {
          key_id: key.id,
          version: tagVersion,
          tags,
          access: { write: true },
        };
      } else if (path.endsWith("/rotation-schedule") && method === "POST") {
        if (holdPrepare) {
          held = true;
          await new Promise((r) => (release = r));
        }
        schedule = {
          ...scheduleFixture(),
          expires_in: body.expires_in || "",
          expires_at: body.expires_at || null,
        };
        data = {
          schedule,
          secret: "gw_" + "a".repeat(64),
          confirmation_nonce: "b".repeat(64),
        };
      } else if (path.endsWith("/rotation-schedule/confirm")) {
        schedule = {
          ...schedule,
          status: "armed",
          version: 2,
          confirmed_at: "2030-01-01T00:00:01Z",
        };
        data = schedule;
      } else if (path.endsWith("/rotation-schedule") && method === "DELETE") {
        schedule = {
          ...schedule,
          status: "cancelled",
          version: 2,
          cancelled_at: "2030-01-01T00:00:02Z",
        };
        data = schedule;
      } else
        return route.fulfill({
          status: 409,
          json: { error: { message: "Reviewed policy conflict" } },
        });
      return route
        .fulfill({
          status: method === "POST" && !path.endsWith("/confirm") ? 201 : 200,
          json: data,
        })
        .catch(() => {})
        .finally(() => done());
    }
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/keys") data = { data: [key] };
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/security/key-policy")
      data = keyPolicyFixture(config.version);
    else if (path.endsWith("/tags"))
      data = {
        key_id: key.id,
        version: tagVersion,
        tags,
        access: { write: true },
      };
    else if (path.endsWith("/rotation-schedule"))
      data = {
        key_id: key.id,
        version: schedule?.version || 0,
        credential_version: 0,
        schedule,
        access: { prepare: scheduled, confirm: scheduled, cancel: true },
      };
    else if (path.endsWith("/credentials"))
      data = {
        key_id: key.id,
        version: 0,
        has_more: false,
        items: [
          {
            id: "cr_initial",
            version: 0,
            created_at: "2030-01-01T00:00:00Z",
            status: "active",
          },
        ],
      };
    else data = { data: [], items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/#/keys");
  await page.locator(".app-shell").waitFor();
  await expect(
    page.getByRole("button", { name: "Create key", exact: true }),
  ).toBeVisible();
  return {
    config,
    key,
    writes,
    errors,
    held: () => held,
    release: async () => {
      release?.();
      await complete;
    },
  };
}
for (const width of [1440, 390])
  test(`Never, duration and explicit scheduled confirmation stay usable at ${width}`, async ({
    page,
  }) => {
    const state = await open(page, { width });
    await keySetting(
      await openKeySettings(page, state.key.alias),
      "Credentials",
    )
      .getByRole("button", { name: "Edit", exact: true })
      .click();
    const manual = page.getByRole("region", {
      name: "Credential rotation",
      exact: true,
    });
    await expect(
      manual.getByRole("combobox", {
        name: "New credential expiration",
        exact: true,
      }),
    ).toHaveValue("never");
    const panel = page.getByRole("region", {
      name: "Scheduled credential rotation",
      exact: true,
    });
    await panel
      .getByLabel("Rotation activation date", { exact: true })
      .fill("2032-01-01T00:00:00.123456789Z");
    await panel
      .getByRole("combobox", {
        name: "Scheduled credential expiration",
        exact: true,
      })
      .selectOption("duration");
    await panel
      .getByLabel("Scheduled credential duration", { exact: true })
      .fill("30d");
    await expect(
      await revealHelp(
        panel,
        /Starts at actual activation using the database clock/,
      ),
    ).toBeVisible();
    await panel
      .getByRole("button", {
        name: "Prepare scheduled credential",
        exact: true,
      })
      .click();
    await expect(
      panel.getByRole("button", {
        name: "Confirm saved and arm rotation",
        exact: true,
      }),
    ).toBeDisabled();
    expect(
      state.writes.filter((x) => x.path.endsWith("/confirm")),
    ).toHaveLength(0);
    expect(state.writes[0].body.expires_in).toBe("30d");
    expect(state.writes[0].body).not.toHaveProperty("expires_at");
    // Do not take screenshots while the one-time secret is shown.
    await panel
      .getByRole("checkbox", {
        name: "I saved the new secret securely",
        exact: true,
      })
      .check();
    await panel
      .getByRole("button", {
        name: "Confirm saved and arm rotation",
        exact: true,
      })
      .click();
    await expect(
      panel.getByText("Schedule: armed", { exact: true }),
    ).toBeVisible();
    await expect(panel.locator(".secret-once")).toHaveCount(0);
    expect(state.writes.at(-1).body.confirmation_nonce).toBe("b".repeat(64));
    expect(
      await page.evaluate(
        () =>
          document.documentElement.scrollWidth <=
          document.documentElement.clientWidth + 1,
      ),
    ).toBe(true);
    await page.screenshot({
      path: test.info().outputPath(`key-policy-${width}.png`),
      fullPage: true,
    });
    expect(state.errors).toEqual([]);
  });
test("staged processing cannot activate, but a scoped pending cancellation remains available", async ({
  page,
}) => {
  const state = await open(page, { scheduled: false, pending: true });
  await keySetting(await openKeySettings(page, state.key.alias), "Credentials")
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  const panel = page.getByRole("region", {
    name: "Scheduled credential rotation",
    exact: true,
  });
  await expect(
    panel.getByText("Schedule: armed", { exact: true }),
  ).toBeVisible();
  await expect(
    panel.getByRole("button", { name: "Cancel pending rotation", exact: true }),
  ).toBeEnabled();
  await panel
    .getByRole("button", { name: "Cancel pending rotation", exact: true })
    .click();
  await expect(
    panel.getByText("Schedule: cancelled", { exact: true }),
  ).toBeVisible();
  expect(state.writes[0].method).toBe("DELETE");
  expect(state.writes[0].body).toEqual({ version: 1 });
});
test("known-denied static metadata loses drafts and cannot rearm on remount", async ({
  page,
}) => {
  const state = await open(page, { denyTags: true });
  await keySetting(
    await openKeySettings(page, state.key.alias),
    "Metadata tags",
  )
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  let panel = page.getByRole("region", {
    name: "Key metadata tags",
    exact: true,
  });
  await panel
    .getByLabel("Key metadata tags", { exact: true })
    .fill("env=private-draft");
  await panel
    .getByRole("button", { name: "Save metadata tags", exact: true })
    .click();
  await expect(
    panel.getByText(/reload the console to restore editing/),
  ).toBeVisible();
  await panel.getByRole("button", { name: "Close metadata tags" }).click();
  await keySetting(
    await openKeySettings(page, state.key.alias),
    "Metadata tags",
  )
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  panel = page.getByRole("region", { name: "Key metadata tags", exact: true });
  await expect(
    panel.getByRole("button", { name: "Save metadata tags", exact: true }),
  ).toBeDisabled();
  await expect(
    panel.getByLabel("Key metadata tags", { exact: true }),
  ).not.toHaveValue("env=private-draft");
  expect(state.writes).toHaveLength(1);
});
test("an abandoned prepare response cannot restore its one-time handoff into a reopened editor", async ({
  page,
}) => {
  const state = await open(page, { holdPrepare: true });
  await keySetting(await openKeySettings(page, state.key.alias), "Credentials")
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  let panel = page.getByRole("region", {
    name: "Scheduled credential rotation",
    exact: true,
  });
  await panel
    .getByLabel("Rotation activation date", { exact: true })
    .fill("2032-01-01T00:00:00Z");
  await panel
    .getByRole("button", { name: "Prepare scheduled credential", exact: true })
    .click();
  await expect.poll(state.held).toBe(true);
  await page
    .getByRole("button", { name: "Close credentials", exact: true })
    .click();
  await state.release();
  await keySetting(await openKeySettings(page, state.key.alias), "Credentials")
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  panel = page.getByRole("region", {
    name: "Scheduled credential rotation",
    exact: true,
  });
  await expect(
    panel.getByText("Schedule: prepared", { exact: true }),
  ).toBeVisible();
  await expect(panel.locator(".secret-once")).toHaveCount(0);
  await expect(
    panel.getByText(/one-time handoff is unavailable/),
  ).toBeVisible();
  expect(state.writes.some((x) => x.path.endsWith("/confirm"))).toBe(false);
});

test("malformed applicable policy keeps basic Never rotation and historical cancellation, but retires new controls", async ({
  page,
}) => {
  const state = await open(page, { malformedPolicy: true, pending: true });
  await expect(page.getByText(/Key policy is unavailable/)).toBeVisible();
  await keySetting(await openKeySettings(page, state.key.alias), "Credentials")
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  const manual = page.getByRole("region", {
    name: "Credential rotation",
    exact: true,
  });
  await expect(
    manual.getByRole("combobox", {
      name: "New credential expiration",
      exact: true,
    }),
  ).toHaveValue("never");
  await expect(
    manual
      .getByRole("combobox", { name: "New credential expiration", exact: true })
      .locator('option[value="duration"]'),
  ).toHaveJSProperty("disabled", true);
  await expect(
    manual.getByRole("button", { name: "Rotate credential", exact: true }),
  ).toBeEnabled();
  const schedule = page.getByRole("region", {
    name: "Scheduled credential rotation",
    exact: true,
  });
  await expect(
    schedule.getByRole("button", {
      name: "Cancel pending rotation",
      exact: true,
    }),
  ).toBeEnabled();
  await page
    .getByRole("button", { name: "Close credentials", exact: true })
    .click();
  await keySetting(
    await openKeySettings(page, state.key.alias),
    "Metadata tags",
  )
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: "Save metadata tags", exact: true }),
  ).toBeDisabled();
  expect(state.errors).toEqual([]);
  expect(state.writes).toEqual([]);
});
