import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const team = fixtures.teams[0];

async function open(
  page,
  {
    width = 1440,
    role = "team_admin",
    submissions = true,
    sessions = true,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.mcp_submissions = submissions;
  config.features.mcp_session_management = sessions;
  config.admin_role = role;
  config.viewer_team_ids = [team.id];
  config.permissions = [
    ...(config.permissions || []).filter(
      (p) => !p.startsWith("mcp_sessions") && p !== "mcp_submissions:submit",
    ),
    "mcp_sessions:read",
    ...(role === "team_admin"
      ? ["mcp_sessions:manage", "mcp_submissions:submit"]
      : []),
  ];
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON() });
      return route.fulfill({
        status: path.startsWith("/mcp/submissions/") ? 204 : 200,
        json: {},
      });
    }
    let json = { items: [], has_more: false, next_offset: 0 };
    if (path === "/session") json = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") json = config;
    else if (path === "/analytics") json = fixtures.report;
    else if (path === "/teams") json = { data: fixtures.teams };
    else if (path === "/mcp/submissions")
      json = {
        data: [
          {
            id: "tickets",
            name: "Tickets",
            endpoint_url: "https://tickets.example.com/mcp",
            status: "pending_review",
            submitted_team: team.id,
            submitted_by: "u1",
            created_at: "2026-11-14T10:00:00Z",
            version: 0,
            team_tools: [],
          },
          {
            id: "weather",
            name: "Weather",
            endpoint_url: "https://weather.example.com/mcp",
            status: "active",
            submitted_team: team.id,
            submitted_by: "u1",
            created_at: "2026-11-13T10:00:00Z",
            version: 3,
            team_tools: ["lookup"],
          },
        ],
      };
    else if (path === "/mcp/sessions")
      json = {
        data: [
          {
            id: "mcs_0123456789abcdef01234567",
            key_id: "key-1",
            team_id: team.id,
            server_id: "weather",
            client_name: "claude-code",
            client_version: "2.1",
            created_at: "2026-11-14T10:00:00Z",
            last_seen_at: "2026-11-14T10:05:00Z",
            expires_at: "2026-11-14T11:05:00Z",
          },
        ],
      };
    await route.fulfill({ json });
  });
  await page.goto("/ui/#/mcp_team");
  await page.locator(".app-shell").waitFor();
  return writes;
}

for (const width of [1440, 390])
  test(`team MCP proposes servers and ends sessions at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const writes = await open(page, { width });
    await expect(page.locator(".content h1")).toHaveAccessibleName("Team MCP");
    const subs = page.getByRole("region", { name: "MCP submissions" });
    await expect(subs.getByRole("table")).toContainText("Waiting for review");
    await expect(subs.getByRole("table")).toContainText("lookup");
    await expect(
      subs.getByRole("button", { name: "Withdraw weather" }),
    ).toHaveCount(0);
    await expect(subs.getByLabel("Server ID")).toHaveCount(0);
    await page
      .getByRole("button", { name: "Propose a server", exact: true })
      .click();
    await subs.getByLabel("Server ID").fill("docs");
    await subs.getByLabel("Name").fill("Docs");
    await subs.getByLabel("Endpoint URL").fill("https://docs.example.com/mcp");
    await subs.getByText("Reviewer notes", { exact: true }).click();
    await subs.getByLabel("Notes for the reviewer").fill("search our docs");
    await subs.getByRole("button", { name: "Submit for review" }).click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0]).toEqual({
      method: "POST",
      path: "/mcp/submissions",
      body: {
        id: "docs",
        name: "Docs",
        endpoint_url: "https://docs.example.com/mcp",
        team_id: team.id,
        notes: "search our docs",
      },
    });
    await page
      .getByRole("button", { name: "Manage tickets", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Withdraw tickets", exact: true })
      .click();
    await expect.poll(() => writes.length).toBe(2);
    expect(writes[1]).toEqual({
      method: "DELETE",
      path: "/mcp/submissions/tickets",
      body: { version: 0 },
    });
    const sessions = page.getByRole("region", { name: "MCP sessions" });
    await expect(sessions).toContainText("claude-code 2.1");
    await page
      .getByRole("button", {
        name: "Manage mcs_0123456789abcdef01234567",
        exact: true,
      })
      .click();
    await page
      .getByRole("button", {
        name: "End mcs_0123456789abcdef01234567",
        exact: true,
      })
      .click();
    await expect.poll(() => writes.length).toBe(3);
    expect(writes[2].path).toBe(
      "/mcp/sessions/mcs_0123456789abcdef01234567/terminate",
    );
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });

test("team viewers read sessions without proposal or end controls", async ({
  page,
}) => {
  await open(page, { role: "team_viewer" });
  await expect(
    page.getByRole("region", { name: "MCP submissions" }),
  ).toHaveCount(0);
  const sessions = page.getByRole("region", { name: "MCP sessions" });
  await expect(sessions).toContainText("mcs_0123456789abcdef01234567");
  await expect(sessions.getByRole("button")).toHaveCount(0);
});
