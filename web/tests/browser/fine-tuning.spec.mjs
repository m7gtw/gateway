import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const job = (id, team, status, extra = {}) => ({
  id,
  team_id: team,
  key_id: "key_production_0123456789abcdef",
  provider_id: "openai",
  model: "tunable-mini",
  upstream_model: "gpt-4o-mini-2024-07-18",
  training_file_id: "file-0123456789ab",
  status,
  request_id: "req-synthetic",
  created_at: "2026-10-23T15:00:00Z",
  updated_at: "2026-10-23T15:05:00Z",
  provider_files_deleted: false,
  ...extra,
});

async function mockFineTuning(
  page,
  { viewer = false, more = false, teamsOff = false } = {},
) {
  const config = structuredClone(fixtures.config);
  config.features.fine_tuning = true;
  config.permissions.push("fine_tuning:read");
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (p) => !p.endsWith(":manage"),
    );
  } else {
    config.permissions.push("fine_tuning:manage");
  }
  let jobs = [
    job("ftjob-running", fixtures.teams[0].id, "running"),
    job("ftjob-done", fixtures.teams[1].id, "succeeded", {
      fine_tuned_model: "ft:gpt-4o-mini-2024-07-18:org::abc123",
      trained_tokens: 12345,
      provider_files_deleted: true,
    }),
    job("ftjob-broken", fixtures.teams[0].id, "failed", {
      error: "Training file has fewer than 10 examples",
    }),
  ];
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    requests.push({
      path,
      search: url.search,
      method: req.method(),
      headers: req.headers(),
    });
    if (path === "/fine-tuning/jobs") {
      await route.fulfill({ json: { data: jobs, has_more: more } });
      return;
    }
    if (path === "/teams" && teamsOff) {
      await route.fulfill({
        status: 404,
        json: {
          error: { code: "feature_disabled", message: "Feature is disabled" },
        },
      });
      return;
    }
    if (path === "/fine-tuning/jobs/ftjob-running/cancel") {
      jobs = jobs.map((j) =>
        j.id === "ftjob-running" ? { ...j, status: "cancelled" } : j,
      );
      await route.fulfill({ json: jobs[0] });
      return;
    }
    if (req.method() !== "GET") {
      await route.fulfill({
        status: 405,
        json: { error: { message: "Synthetic writes are blocked" } },
      });
      return;
    }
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
                  : path === "/users"
                    ? { data: fixtures.users }
                    : path === "/routing-status"
                      ? {
                          scope: "process",
                          process_instance_id: "synthetic-routing",
                          aliases: [],
                          destinations: [],
                          totals: { in_flight: 0, queued: 0 },
                        }
                      : { items: [] };
    await route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return requests;
}

async function navigate(page, label) {
  const open = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await open.isVisible()) await open.click();
  await page.getByRole("button", { name: label, exact: true }).click();
}

for (const width of [1440, 390]) {
  test(`fine-tuning jobs are listed per team and cancellable at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const requests = await mockFineTuning(page, { more: true });
    await navigate(page, "Fine-tuning");
    const list = page.getByRole("region", { name: "Fine-tuning jobs" });
    await expect(
      page.getByRole("heading", { name: "Fine-tuning" }),
    ).toBeVisible();
    await expect(list.getByText("ftjob-running")).toBeVisible();
    await expect(
      list
        .getByText(
          /Platform engineering · key .* · tunable-mini → openai\/gpt-4o-mini-2024-07-18/,
        )
        .first(),
    ).toBeVisible();
    await expect(
      list.getByText("ft:gpt-4o-mini-2024-07-18:org::abc123"),
    ).toBeVisible();
    await expect(
      list.getByText("12,345 trained tokens (provider-reported)"),
    ).toBeVisible();
    await expect(
      list.getByText("Training file has fewer than 10 examples"),
    ).toBeVisible();
    await expect(page.getByText(/Showing the newest 100 jobs/)).toBeVisible();
    // Only jobs that can still change offer cancellation.
    await expect(list.getByRole("button", { name: /^Manage / })).toHaveCount(1);
    await list.getByRole("button", { name: "Manage ftjob-running" }).click();
    await page
      .getByRole("button", { name: "Cancel fine-tuning job ftjob-running" })
      .click();
    await expect(list.getByRole("button", { name: /^Manage / })).toHaveCount(0);
    const cancel = requests.find(
      (r) => r.path === "/fine-tuning/jobs/ftjob-running/cancel",
    );
    expect(cancel.method).toBe("POST");
    expect(cancel.headers["x-csrf-token"]).toBe("synthetic-csrf");
    expect(requests.find((r) => r.path === "/fine-tuning/jobs").search).toBe(
      "?limit=100",
    );
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(0);
  });
}

test("a read-only viewer sees fine-tuning jobs without cancel", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await mockFineTuning(page, { viewer: true });
  await navigate(page, "Fine-tuning");
  const list = page.getByRole("region", { name: "Fine-tuning jobs" });
  await expect(list.getByText("ftjob-running")).toBeVisible();
  await expect(list.getByRole("button", { name: /^Manage / })).toHaveCount(0);
  await expect(page.getByText(/Showing the newest 100 jobs/)).toHaveCount(0);
});

// Found on the real gateway: without team_management, /teams is 404 and
// the whole list used to fail with "Feature is disabled".
test("jobs stay listed when team names are unavailable", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await mockFineTuning(page, { teamsOff: true });
  await navigate(page, "Fine-tuning");
  const list = page.getByRole("region", { name: "Fine-tuning jobs" });
  await expect(list.getByText("ftjob-running")).toBeVisible();
  await expect(
    list.getByText(new RegExp(`^${fixtures.teams[0].id} · key`)).first(),
  ).toBeVisible();
  await expect(page.getByText("Feature is disabled")).toHaveCount(0);
});
