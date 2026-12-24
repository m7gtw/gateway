import { test, expect } from "./audited.mjs";
import { fixtures, openSettingsGroup } from "./fixtures.mjs";
for (const width of [1440, 390])
  for (const mode of ["denied", "malformed"])
    test(`license safe status activation and ${mode} ${width}`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 1000 });
      const config = structuredClone(fixtures.config);
      config.features = {
        ui: true,
        enterprise_license: true,
        license_management: true,
      };
      config.features.enterprise_license = true;
      config.features.license_management = true;
      config.permissions.push("entitlements:manage");
      let fail = false;
      const snapshot = {
        version: 0,
        license: {
          status: "absent",
          source: "default",
          expires_at: null,
          enterprise_available: false,
        },
      };
      await page.route("**/api/v1/admin/**", async (route) => {
        const path = new URL(route.request().url()).pathname.replace(
          "/api/v1/admin",
          "",
        );
        if (path === "/session")
          return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
        if (path === "/config") return route.fulfill({ json: config });
        if (path === "/license") {
          if (route.request().method() !== "GET") {
            expect(route.request().postDataJSON()).toEqual({
              version: 0,
              key: "synthetic-signed-license",
            });
            fail = true;
            if (mode === "malformed")
              return route.fulfill({
                json: { ...snapshot, canary: "must-never-render" },
              });
            return route.fulfill({
              status: 403,
              json: { error: { message: "Denied" } },
            });
          }
          return route.fulfill({ json: snapshot });
        }
        return route.fulfill({ json: { items: [], data: [] } });
      });
      await page.goto("/ui/");
      const nav = page.getByRole("button", {
        name: "Open navigation",
        exact: true,
      });
      // isVisible does not wait: under load the shell may not be painted yet,
      // and the narrow-layout menu would stay closed.
      await page.locator(".app-shell").waitFor();
      if (await nav.isVisible()) await nav.click();
      await page
        .getByRole("button", { name: "Settings & sources", exact: true })
        .click();
      await openSettingsGroup(page, "Settings");
      if (await nav.isVisible()) {
        await expect(nav).toHaveAttribute("aria-expanded", "false");
        await expect
          .poll(() =>
            page
              .locator(".sidebar")
              .evaluate((el) => el.getBoundingClientRect().right),
          )
          .toBeLessThanOrEqual(1);
      }
      const panel = page.getByRole("region", { name: "Enterprise license" });
      await expect(panel).toBeVisible();
      await expect(panel).toContainText("Status: absent");
      await panel
        .getByLabel("Enterprise license key")
        .fill("synthetic-signed-license");
      await panel.screenshot({
        path: `test-results/license-panel-${width}.png`,
      });
      const controls = await panel
        .locator("input,button")
        .evaluateAll((nodes) =>
          nodes.map((n) => ({
            left: n.getBoundingClientRect().left,
            right: n.getBoundingClientRect().right,
            background: getComputedStyle(n).backgroundColor,
          })),
        );
      for (const control of controls) {
        expect(control.left).toBeGreaterThanOrEqual(0);
        expect(control.right).toBeLessThanOrEqual(width);
        expect(control.background).not.toBe("rgb(255, 255, 255)");
      }
      await page.screenshot({
        path: `test-results/license-${width}.png`,
        fullPage: true,
      });
      await panel
        .getByRole("button", { name: "Activate license", exact: true })
        .click();
      if (mode === "denied") await expect(panel).toHaveCount(0);
      else {
        await expect(panel).toContainText(
          "License metadata unavailable; reload configuration",
        );
        await expect(panel.getByLabel("Enterprise license key")).toHaveCount(0);
      }
      await page.reload();
      const toggle = page.getByRole("button", {
        name: "Open navigation",
        exact: true,
      });
      await page.locator(".app-shell").waitFor();
      if (await toggle.isVisible()) await toggle.click();
      await page
        .locator(".sidebar nav")
        .getByRole("button", { name: "Settings & sources", exact: true })
        .click();
      await openSettingsGroup(page, "Settings");
      await expect(page.getByLabel("Enterprise license key")).toHaveValue("");
      expect(fail).toBe(true);
    });

for (const width of [1440, 390])
  for (const role of ["admin", "viewer"])
    test(`license read-only YAML summary without private calls ${role} ${width}`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 1000 });
      const config = structuredClone(fixtures.config);
      config.features = {
        ui: true,
        enterprise_license: true,
        license_management: role === "viewer",
      };
      config.admin_role = role;
      config.can_manage = role === "admin";
      config.license = {
        status: "valid",
        source: "yaml",
        expires_at: null,
        enterprise_available: true,
        fingerprint: "a".repeat(64),
        license_id: "synthetic",
      };
      let privateCalls = 0;
      await page.route("**/api/v1/admin/**", async (route) => {
        const path = new URL(route.request().url()).pathname.replace(
          "/api/v1/admin",
          "",
        );
        if (path === "/license") {
          privateCalls++;
          return route.fulfill({
            status: 403,
            json: { error: { message: "Denied" } },
          });
        }
        return route.fulfill({
          json:
            path === "/config"
              ? config
              : path === "/session"
                ? { csrf_token: "synthetic-csrf" }
                : path === "/analytics"
                  ? fixtures.report
                  : { items: [], data: [] },
        });
      });
      await page.goto("/ui/");
      const nav = page.getByRole("button", {
        name: "Open navigation",
        exact: true,
      });
      // isVisible does not wait: under load the shell may not be painted yet,
      // and the narrow-layout menu would stay closed.
      await page.locator(".app-shell").waitFor();
      if (await nav.isVisible()) await nav.click();
      await page
        .locator(".sidebar nav")
        .getByRole("button", { name: "Settings & sources", exact: true })
        .click();
      await openSettingsGroup(page, "Settings");
      const panel = page.getByRole("region", { name: "Enterprise license" });
      await expect(panel).toContainText("Status: valid · Source: yaml");
      await expect(panel).toContainText("Read only");
      await expect(panel.locator("input,button")).toHaveCount(0);
      expect(privateCalls).toBe(0);
    });

for (const width of [1440, 390])
  for (const status of ["valid", "expired", "clock_rollback"])
    test(`license trial ${status} renewal remains available ${width}`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 1000 });
      const config = structuredClone(fixtures.config);
      config.features = {
        ui: true,
        enterprise_license: true,
        enterprise_trial: true,
        license_management: true,
      };
      config.permissions.push("entitlements:manage");
      let current = {
        version: 2,
        license: {
          kind: "trial",
          status,
          source: "console",
          license_id: "synthetic-trial",
          fingerprint: "a".repeat(64),
          activated_at: 1893456000,
          expires_at: 1894665600,
          enterprise_available: status === "valid",
          ...(status !== "valid" ? { configuration_read_only: true } : {}),
        },
      };
      let saves = 0;
      await page.route("**/api/v1/admin/**", async (route) => {
        const path = new URL(route.request().url()).pathname.replace(
          "/api/v1/admin",
          "",
        );
        if (path === "/session")
          return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
        if (path === "/config") return route.fulfill({ json: config });
        if (path === "/license") {
          if (route.request().method() === "PUT") {
            expect(route.request().postDataJSON()).toEqual({
              version: 2,
              key: "synthetic-renewal-license",
            });
            saves++;
            current = {
              version: 3,
              license: {
                status: "valid",
                source: "console",
                license_id: "synthetic-renewed",
                fingerprint: "b".repeat(64),
                expires_at: null,
                enterprise_available: true,
              },
            };
          }
          return route.fulfill({ json: current });
        }
        return route.fulfill({ json: { items: [], data: [] } });
      });
      await page.goto("/ui/");
      const nav = page.getByRole("button", {
        name: "Open navigation",
        exact: true,
      });
      // isVisible does not wait: under load the shell may not be painted yet,
      // and the narrow-layout menu would stay closed.
      await page.locator(".app-shell").waitFor();
      if (await nav.isVisible()) await nav.click();
      await page
        .locator(".sidebar nav")
        .getByRole("button", { name: "Settings & sources", exact: true })
        .click();
      await openSettingsGroup(page, "Settings");
      if (await nav.isVisible()) {
        await expect(nav).toHaveAttribute("aria-expanded", "false");
        await expect
          .poll(() =>
            page
              .locator(".sidebar")
              .evaluate((el) => el.getBoundingClientRect().right),
          )
          .toBeLessThanOrEqual(1);
      }
      const panel = page.getByRole("region", { name: "Enterprise license" });
      await expect(panel).toContainText(`Status: ${status}`);
      await expect(panel).toContainText("Trial (14 days)");
      await expect(panel).toContainText("Activated: 2030-01-01T00:00:00.000Z");
      await expect(panel).toContainText("Expires: 2030-01-15T00:00:00.000Z");
      if (status === "valid")
        await expect(panel).not.toContainText(
          "Enterprise configuration is read only",
        );
      else
        await expect(panel).toContainText(
          "Enterprise configuration is read only",
        );
      if (status === "clock_rollback")
        await expect(panel).toContainText("A clock rollback was detected");
      await expect(
        panel.getByRole("button", {
          name: "Restore YAML license",
          exact: true,
        }),
      ).toBeEnabled();
      const bounds = await panel.evaluate((el) => ({
        left: el.getBoundingClientRect().left,
        right: el.getBoundingClientRect().right,
        scroll: el.scrollWidth,
        width: el.clientWidth,
      }));
      expect(bounds.left).toBeGreaterThanOrEqual(0);
      expect(bounds.right).toBeLessThanOrEqual(width);
      expect(bounds.scroll).toBeLessThanOrEqual(bounds.width + 1);
      await panel.screenshot({
        path: `test-results/license-trial-${status}-${width}.png`,
      });
      await panel
        .getByLabel("Enterprise license key")
        .fill("synthetic-renewal-license");
      await panel
        .getByRole("button", { name: "Activate license", exact: true })
        .click();
      await expect(panel).toContainText("License activation saved");
      await expect(panel.getByLabel("Enterprise license key")).toHaveValue("");
      await expect(panel).not.toContainText("Trial (14 days)");
      await expect(panel).not.toContainText(
        "Enterprise configuration is read only",
      );
      expect(saves).toBe(1);
    });
