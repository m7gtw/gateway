import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

for (const lateFailure of [false, true])
  test(`prompt inspection ignores older ${lateFailure ? "failure" : "revision"} after a newer selection`, async ({
    page,
  }) => {
    const config = structuredClone(fixtures.config);
    config.admin_role = "admin";
    Object.assign(config.features, {
      prompt_registry: true,
      prompt_management: true,
      prompt_render: true,
    });
    config.permissions.push("prompts:read", "prompts:manage", "prompts:render");
    const entry = {
      id: "review-synthetic",
      team: "synthetic-team",
      name: "Review synthetic",
      description: "Synthetic only",
      version: 3,
      current_revision: 2,
      published_revision: 1,
      revision_count: 2,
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
      description: entry.description,
      disabled: false,
      schema_profile: "flat_strings_v1",
      messages: [{ role: "user", content: "Synthetic template {{name}}" }],
      variables: { name: { required: true, max_length: 20 } },
    };
    const revision = (number) => ({
      revision: number,
      content_hash: String(number).repeat(64),
      base_fingerprint: "",
      source: "console",
      created_at: "2026-10-23T12:00:00Z",
      actor: "synthetic-admin",
      request_id: "synthetic-review",
    });
    let releaseFirst, enteredFirst, finishedFirst;
    const hold = new Promise((resolve) => {
      releaseFirst = resolve;
    });
    const entered = new Promise((resolve) => {
      enteredFirst = resolve;
    });
    const finished = new Promise((resolve) => {
      finishedFirst = resolve;
    });
    let writes = 0;
    // The published preview reads revision 1 too; hold only the inspection read.
    let inspecting = false;
    await page.route("**/api/v1/admin/**", async (route) => {
      const path = new URL(route.request().url()).pathname.replace(
        "/api/v1/admin",
        "",
      );
      if (route.request().method() !== "GET") {
        writes++;
        return route.fulfill({
          status: 405,
          json: { error: { message: "No writes in review fixture" } },
        });
      }
      if (path.endsWith("/versions/1") && !inspecting)
        return route.fulfill({ json: { ...revision(1), prompt } });
      if (path.endsWith("/versions/1")) {
        enteredFirst();
        await hold;
        try {
          await route.fulfill(
            lateFailure
              ? {
                  status: 503,
                  json: {
                    error: { message: "Synthetic late inspection failure" },
                  },
                }
              : {
                  json: {
                    ...revision(1),
                    prompt: { ...prompt, name: "Older revision response" },
                  },
                },
          );
        } catch {
          /* Cancellation is the desired transport behavior. */
        }
        finishedFirst();
        return;
      }
      const value =
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/prompts"
                ? { items: [entry], has_more: false, next_offset: 0 }
                : path === `/prompts/${entry.id}`
                  ? { entry, prompt, published_revision: 1 }
                  : path.endsWith("/versions/2")
                    ? {
                        ...revision(2),
                        prompt: { ...prompt, name: "Latest selected revision" },
                      }
                    : path.endsWith("/versions")
                      ? { items: [revision(2), revision(1)], entry }
                      : { items: [] };
      return route.fulfill({ json: value });
    });
    try {
      await page.goto("/ui/");
      await page
        .locator(".sidebar nav")
        .getByRole("button", { name: "Prompt registry", exact: true })
        .click();
      await page.locator(".prompt-rows .identity-row > div > button").click();
      const preview = page.getByRole("region", {
        name: "Local prompt preview",
        exact: true,
      });
      await expect(
        preview.getByRole("button", {
          name: "Render published prompt",
          exact: true,
        }),
      ).toBeVisible();
      inspecting = true;
      await page
        .getByRole("button", { name: "Inspect revision 1", exact: true })
        .click();
      await entered;
      await page
        .getByRole("button", { name: "Inspect revision 2", exact: true })
        .click();
      await expect(
        page.getByRole("heading", { name: "Reviewed revision 2", exact: true }),
      ).toBeVisible();
      await expect(page.locator(".prompt-inspected pre")).toContainText(
        "Latest selected revision",
      );
      releaseFirst();
      await finished;
      await page.evaluate(
        () =>
          new Promise((resolve) =>
            requestAnimationFrame(() => requestAnimationFrame(resolve)),
          ),
      );
      await expect(
        page.getByRole("heading", { name: "Reviewed revision 2", exact: true }),
      ).toBeVisible();
      await expect(
        page.getByRole("heading", { name: "Reviewed revision 1", exact: true }),
      ).toHaveCount(0);
      await expect(page.locator(".prompt-inspected pre")).not.toContainText(
        "Older revision response",
      );
      await expect(
        page.getByText("Synthetic late inspection failure", { exact: false }),
      ).toHaveCount(0);
      await expect(preview.getByRole("alert")).toHaveCount(0);
      expect(writes).toBe(0);
    } finally {
      releaseFirst();
    }
  });
