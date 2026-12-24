import { fixtures } from "./fixtures.mjs";
import { test, expect } from "./audited.mjs";
import { setupQuotas } from "./quota-fixture.mjs";

test("team projects are edited with their current version and alerts are still actionable", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 960 });
  await setupQuotas(page);
  const requests = [];
  const team = fixtures.teams[0];
  let project = {
    id: "research",
    team_id: team.id,
    name: "Research",
    version: 4,
    disabled: false,
    source: "console",
  };
  let acknowledged = false;
  await page.route(
    /\/api\/v1\/admin\/(projects|quota-alerts)(\/|\?|$)/,
    async (route) => {
      const req = route.request();
      const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
      if (req.method() === "PUT") {
        requests.push({ path, body: req.postDataJSON() });
        project = {
          ...project,
          ...req.postDataJSON(),
          version: project.version + 1,
        };
        return route.fulfill({ json: project });
      }
      if (path === "/projects")
        return route.fulfill({ json: { items: [project] } });
      if (path.endsWith("/ack")) {
        acknowledged = true;
        return route.fulfill({ status: 204 });
      }
      return route.fulfill({
        json: {
          items: [
            {
              id: "qalert_synthetic",
              policy_id: "soft_limit",
              subject: "project",
              subject_id: `${team.id}/research`,
              threshold: 80,
              committed_usd: "8.000000000001",
              budget_usd: "10",
              basis: "reservation",
              request_id: "synthetic-request",
              trace_id: "a".repeat(32),
              created_at: "2026-10-24T12:00:00Z",
              ...(acknowledged
                ? { acknowledged_at: "2026-10-24T12:01:00Z" }
                : {}),
            },
          ],
        },
      });
    },
  );
  await page
    .getByRole("tab", { name: "Projects & alerts", exact: true })
    .click();
  await page.getByRole("button", { name: "Manage Research" }).click();
  await page
    .getByRole("group", { name: "Manage Research" })
    .getByRole("button", { name: "Edit" })
    .click();
  const dialog = page.getByRole("dialog", { name: "Edit project" });
  await expect(dialog.getByLabel("Team")).toBeDisabled();
  await expect(dialog.getByLabel("Project ID")).toBeDisabled();
  await dialog.getByLabel("Name").fill("Research platform");
  await dialog.getByRole("button", { name: "Save project" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(
    page.getByRole("cell", { name: "Research platform", exact: true }),
  ).toBeVisible();
  expect(requests).toEqual([
    {
      path: `/projects/${team.id}/research`,
      body: {
        id: "research",
        team_id: team.id,
        name: "Research platform",
        disabled: false,
        version: 4,
      },
    },
  ]);
  await page
    .getByRole("button", { name: "Acknowledge alert soft_limit" })
    .click();
  await expect(page.getByText(/^Acknowledged /)).toBeVisible();
});
