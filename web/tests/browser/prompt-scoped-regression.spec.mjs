import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

for (const [role, width] of [
  ["user", 1440],
  ["team_viewer", 390],
  ["team_admin", 1440],
]) {
  test(`scoped prompt reader ${role} never mounts management or retains revoked content`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    const config = structuredClone(fixtures.config);
    Object.assign(config, {
      admin_role: role,
      admin_user_id: "synthetic-reader",
      viewer_team_ids: ["synthetic-team"],
      can_manage: false,
      can_manage_keys: false,
      permissions: ["session:read", "config:read", "prompts:read"],
    });
    Object.assign(config.features, {
      prompt_registry: true,
      prompt_scoped_read: true,
      prompt_management: true,
      prompt_render: true,
    });
    const entry = {
      id: "own-template",
      team: "synthetic-team",
      name: "Own template",
      description: "Scoped synthetic",
      version: 1,
      current_revision: 1,
      published_revision: null,
      revision_count: 1,
      source: "console",
      declared: false,
      base_changed: false,
      base_fingerprint: "",
      disabled: false,
      deleted: false,
      owner_active: true,
    };
    const prompt = {
      id: entry.id,
      team: entry.team,
      name: entry.name,
      disabled: false,
      schema_profile: "flat_strings_v1",
      messages: [{ role: "user", content: "PRIVATE_SCOPED_TEMPLATE {{name}}" }],
      variables: { name: { required: true, max_length: 20 } },
    };
    const revision = {
      revision: 1,
      content_hash: "a".repeat(64),
      base_fingerprint: "",
      source: "console",
      created_at: "2026-10-24T00:00:00Z",
    };
    const requests = [];
    const errors = [];
    let revoked = false;
    page.on("pageerror", (error) => errors.push(error.message));
    await page.route("**/api/v1/admin/**", async (route) => {
      const request = route.request();
      const path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
      requests.push({ method: request.method(), path });
      if (request.method() !== "GET")
        return route.fulfill({
          status: 405,
          json: { error: { message: "Synthetic read-only fixture" } },
        });
      if (revoked && path.startsWith("/prompts"))
        return route.fulfill({
          status: 403,
          json: { error: { message: "Synthetic membership revoked" } },
        });
      const value =
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/prompts"
              ? { items: [entry], has_more: false, next_offset: 1 }
              : path === `/prompts/${entry.id}`
                ? { entry, prompt }
                : path.endsWith("/versions/1")
                  ? { ...revision, prompt }
                  : path.endsWith("/versions")
                    ? { entry, items: [revision] }
                    : { items: [] };
      return route.fulfill({ json: value });
    });
    await page.goto("/ui/");
    await expect(page.locator(".system-card")).toContainText(
      "Team-scoped access",
    );
    await expect(page.locator(".system-card")).not.toContainText("0 models");
    if (width < 600)
      await page.getByRole("button", { name: "Open navigation" }).click();
    await page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Prompt registry", exact: true })
      .click();
    await expect(
      page.getByRole("heading", { name: "Team templates", exact: true }),
    ).toBeVisible();
    await page
      .getByRole("button", { name: /Own template · own-template/ })
      .click();
    await expect(
      page.getByRole("region", { name: "Read-only prompt" }),
    ).toContainText("PRIVATE_SCOPED_TEMPLATE");
    await page
      .getByRole("button", { name: "Inspect revision 1", exact: true })
      .click();
    await expect(
      page.getByRole("heading", { name: "Reviewed revision 1", exact: true }),
    ).toBeVisible();
    await expect(
      page.locator(
        ".scoped-prompts input, .scoped-prompts textarea, .scoped-prompts select",
      ),
    ).toHaveCount(0);
    for (const name of [
      /Save/,
      /Publish reviewed/,
      /Render prompt/,
      /New prompt/,
      /Revert/,
    ])
      await expect(
        page.locator(".scoped-prompts").getByRole("button", { name }),
      ).toHaveCount(0);
    await expect(page.locator(".prompt-history")).toContainText(
      "Administrative actor metadata is not included",
    );
    await expect
      .poll(() =>
        page.evaluate(
          () => document.documentElement.scrollWidth <= window.innerWidth,
        ),
      )
      .toBe(true);
    revoked = true;
    await page
      .getByRole("button", { name: "Refresh prompts", exact: true })
      .click();
    await expect(page.getByRole("alert")).toContainText(
      "Prompt data is unavailable",
    );
    await expect(
      page.getByRole("region", { name: "Read-only prompt" }),
    ).toHaveCount(0);
    await expect(
      page.getByText("PRIVATE_SCOPED_TEMPLATE", { exact: false }),
    ).toHaveCount(0);
    expect(requests.filter((request) => request.method !== "GET")).toEqual([]);
    expect(
      requests.some(
        (request) => request.path === "/users" || request.path === "/teams",
      ),
    ).toBe(false);
    expect(errors).toEqual([]);
  });
}
