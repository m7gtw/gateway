import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { skillFixture } from "./skill-fixture.mjs";

// Member submission form and reviewer queue. Synthetic API only.
const skill = {
  id: "member-skill",
  team: "team_reader",
  name: "Member skill",
  description: "Proposed by a member",
  disabled: false,
  published: false,
  allowed_teams: ["team_reader"],
  files: [
    { path: "SKILL.md", content: "# Member skill\nCheck the request.\n" },
  ],
};
const base = {
  skill_id: "member-skill",
  team: "team_reader",
  name: "Member skill",
  submitted_by: "user_member",
  version: 1,
  content_hash: "c".repeat(64),
  files_sha256: "d".repeat(64),
  published_revision: null,
  created_at: "2026-11-14T00:00:00Z",
  scanned_at: "2026-11-14T00:00:00Z",
};
const pending = {
  ...base,
  id: "sub_" + "a".repeat(24),
  status: "pending",
  own: false,
  scan: { scanner: "builtin-v1", passed: true, findings: [], truncated: false },
};
const failed = {
  ...base,
  id: "sub_" + "b".repeat(24),
  skill_id: "member-bad",
  name: "Bad skill",
  status: "scan_failed",
  own: false,
  scan: {
    scanner: "builtin-v1",
    passed: false,
    findings: [{ rule: "remote_code_execution", path: "SKILL.md", line: 2 }],
    truncated: false,
  },
};
async function setup(page, { role }) {
  const config = structuredClone(fixtures.config),
    scoped = role !== "admin",
    skills = skillFixture({ scoped });
  config.admin_role = role;
  config.can_manage = role === "admin";
  config.viewer_team_ids = scoped ? ["team_reader"] : [];
  config.features.skill_registry = true;
  config.features.skill_management = true;
  config.features.skill_submissions = true;
  config.permissions = [
    ...config.permissions.filter((p) => !p.startsWith("skills:")),
    "skills:read",
    ...(role === "admin"
      ? ["skills:manage", "skills:review", "skills:submit"]
      : ["skills:submit"]),
  ];
  const own = (item) => ({ ...item, own: scoped });
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url()),
      path = url.pathname.replace("/api/v1/admin", ""),
      method = route.request().method();
    if (method === "POST") {
      writes.push({ path, body: route.request().postDataJSON() });
      if (path === "/skill-submissions")
        return route.fulfill({
          status: 201,
          json: { ...own(pending), skill },
        });
      return route.fulfill({
        json: {
          ...pending,
          status: "approved",
          version: 2,
          published_revision: 1,
        },
      });
    }
    const json =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/skills"
              ? skills.page
              : path === "/skill-submissions"
                ? {
                    items: [own(pending), own(failed)],
                    total: 2,
                    limit: 50,
                    offset: 0,
                    truncated: false,
                    reviewer: role === "admin",
                  }
                : path === `/skill-submissions/${pending.id}`
                  ? { ...own(pending), skill }
                  : path === `/skill-submissions/${failed.id}`
                    ? {
                        ...own(failed),
                        skill: {
                          ...skill,
                          id: "member-bad",
                          name: "Bad skill",
                        },
                      }
                    : { data: [], items: [] };
    return route.fulfill({ json });
  });
  await page.goto("/ui/");
  if (page.viewportSize().width < 800)
    await page
      .getByRole("button", { name: "Open navigation", exact: true })
      .click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Skill registry", exact: true })
    .click();
  return writes;
}

for (const width of [1440, 390])
  test(`member submits a skill and sees scan findings at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await setup(page, { role: "user" });
    await page.getByText("Submission review", { exact: true }).click();
    const panel = page.getByRole("region", { name: "Skill submissions" });
    await expect(
      panel.getByRole("heading", { name: "Skill submissions", exact: true }),
    ).toBeVisible();
    await expect(panel.getByText("1 finding", { exact: true })).toBeVisible();
    await panel
      .getByRole("button", { name: "Open submission member-bad", exact: true })
      .click();
    await expect(
      page.getByRole("list", { name: "Scan findings" }),
    ).toContainText("Downloads and runs remote code · SKILL.md line 2");
    await expect(
      page.getByRole("button", { name: "Approve and publish", exact: true }),
    ).toHaveCount(0);
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width + 1);
    await panel
      .getByRole("button", { name: "Submit a skill", exact: true })
      .click();
    await page
      .getByRole("textbox", { name: "Skill ID", exact: true })
      .fill("member-skill");
    await page
      .getByRole("textbox", { name: "Skill name", exact: true })
      .fill("Member skill");
    await page
      .getByRole("button", { name: "Submit for review", exact: true })
      .click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0].path).toBe("/skill-submissions");
    expect(Object.keys(writes[0].body)).toEqual(["skill"]);
    expect(writes[0].body.skill).toMatchObject({
      id: "member-skill",
      team: "team_reader",
      allowed_teams: ["team_reader"],
      published: false,
      disabled: false,
    });
    await expect(page.getByTestId("submission-detail")).toContainText(
      "Member skill · Pending review",
    );
  });

for (const width of [1440, 390])
  test(`reviewer approves a pending submission and must give a reason to reject at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await setup(page, { role: "admin" });
    await page.getByText("Submission review", { exact: true }).click();
    const panel = page.getByRole("region", { name: "Skill submissions" });
    await expect(
      panel.getByRole("heading", { name: "Skill review queue", exact: true }),
    ).toBeVisible();
    await panel
      .getByRole("button", { name: "Open submission member-bad", exact: true })
      .click();
    await expect(
      page.getByRole("button", { name: "Approve and publish", exact: true }),
    ).toBeDisabled();
    const reject = page.getByRole("button", {
      name: "Reject submission",
      exact: true,
    });
    await expect(reject).toBeDisabled();
    await page
      .getByRole("textbox", { name: "Rejection reason", exact: true })
      .fill("Pipes a remote script into a shell");
    await reject.click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0]).toEqual({
      path: `/skill-submissions/${failed.id}/reject`,
      body: { version: 1, reason: "Pipes a remote script into a shell" },
    });
    await panel
      .getByRole("button", {
        name: "Open submission member-skill",
        exact: true,
      })
      .click();
    page.once("dialog", (d) => d.accept());
    await page
      .getByRole("button", { name: "Approve and publish", exact: true })
      .click();
    await expect.poll(() => writes.length).toBe(2);
    expect(writes[1]).toEqual({
      path: `/skill-submissions/${pending.id}/approve`,
      body: { version: 1 },
    });
    if (process.env.SKILL_SHOT_DIR)
      await page.screenshot({
        path: `${process.env.SKILL_SHOT_DIR}/review-${width}.png`,
        fullPage: true,
      });
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width + 1);
  });
