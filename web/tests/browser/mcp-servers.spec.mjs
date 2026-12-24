import { formDialog } from "./form-dialog.mjs";
import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const team = fixtures.teams[0];
const servers = [
  {
    id: "weather",
    name: "Weather",
    endpoint_url: "https://weather.example.com/mcp",
    auth: "none",
    status: "active",
    drift_pending: true,
    source: "console",
    submitted_by: "admin",
    reviewed_by: "admin",
    version: 4,
    approvals: [
      {
        name: "lookup",
        schema_sha256: "a".repeat(64),
        allowed_team_ids: [team.id],
      },
      {
        name: "retired_tool",
        schema_sha256: "e".repeat(64),
        allowed_team_ids: [team.id],
      },
    ],
    latest_snapshot: {
      id: 9,
      captured_at: "2026-10-25T12:00:00Z",
      tools: [
        { name: "lookup", schema_sha256: "b".repeat(64) },
        { name: "admin_reset", schema_sha256: "c".repeat(64) },
        { name: "ask", schema_sha256: "d".repeat(64), unsupported: true },
      ],
    },
  },
  {
    id: "remote-docs",
    name: "Remote Docs",
    endpoint_url: "https://docs.example.com/mcp",
    auth: "none",
    status: "draft",
    drift_pending: false,
    source: "import",
    submitted_by: "admin",
    version: 0,
    approvals: [],
  },
];

async function mock(
  page,
  { manage = true, catalog = false, poisoned = false, history = false } = {},
) {
  const writes = [];
  const catalogQueries = [];
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(parameterCatalog),
  };
  if (poisoned)
    config.infrastructure.parameter_catalog.parameters[98].values.push("sse");
  config.features.mcp_connect = true;
  config.features.mcp_catalog = catalog;
  config.features.mcp_discovery_history = history;
  config.permissions = [
    ...(config.permissions || []).filter((p) => p !== "mcp_connect:manage"),
    "mcp_connect:read",
    ...(manage ? ["mcp_connect:manage"] : []),
  ];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON() });
      if (path.endsWith("/import"))
        return route.fulfill({
          json: {
            imported: [{ name: "docs", id: "docs" }],
            skipped: [{ name: "fs", reason: "stdio" }],
            errors: [],
          },
        });
      return route.fulfill({ json: servers[0] });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/mcp/managed-servers") data = { data: servers };
    else if (path === "/mcp/managed-servers/weather/snapshots/diff")
      data = {
        from: 7,
        to: 9,
        unchanged: 0,
        changes: [
          { name: "admin_reset", change: "added" },
          { name: "lookup", change: "schema_changed" },
          { name: "retired_tool", change: "removed" },
        ],
        affected_approvals: ["lookup", "retired_tool"],
      };
    else if (path === "/mcp/managed-servers/weather/snapshots")
      data = {
        data: [
          {
            id: 9,
            captured_at: "2026-10-25T12:00:00Z",
            source: "drift",
            parent_id: 7,
            tools: 2,
            unsupported: 1,
            approved: false,
          },
          {
            id: 7,
            captured_at: "2026-10-20T12:00:00Z",
            source: "test",
            tools: 2,
            unsupported: 0,
            approved: true,
          },
        ],
      };
    else if (path === "/mcp/managed-servers/weather/grant-revisions")
      data = {
        data: [
          {
            revision: 1,
            snapshot_id: 7,
            approvals: [{ name: "lookup", allowed_team_ids: [team.id] }],
            previous: [],
            actor: "admin",
            created_at: "2026-10-20T12:05:00Z",
          },
        ],
      };
    else if (path === "/mcp/catalog") {
      const q = new URL(req.url()).searchParams;
      catalogQueries.push(q.toString());
      data = {
        source: "registry.modelcontextprotocol.io",
        next_cursor: q.get("cursor") ? "" : "page-2",
        servers: q.get("cursor")
          ? [
              {
                name: "io.github.acme/second",
                title: "second",
                description: "Second page",
                version: "1.0.0",
                remotes: [
                  {
                    transport: "sse",
                    url: "https://second.acme.dev/sse",
                    headers: [],
                  },
                ],
                packages: [],
                local_only: false,
              },
            ]
          : [
              {
                name: "io.github.acme/tickets",
                title: "tickets",
                description: "Tickets for Acme",
                version: "2.0.0",
                remotes: [
                  {
                    transport: "streamable_http",
                    url: "https://mcp.acme.dev/mcp",
                    headers: [
                      { name: "Authorization", required: true, secret: true },
                    ],
                  },
                ],
                packages: [],
                local_only: false,
              },
              {
                name: "io.github.acme/files",
                title: "Acme Files",
                description: "",
                version: "0.1.0",
                remotes: [],
                packages: ["npm:@acme/files-mcp"],
                local_only: true,
              },
            ],
      };
    } else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "MCP servers", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName("MCP servers");
  return { writes, catalogQueries };
}

test("review flags schema drift and approves tools per team", async ({
  page,
}) => {
  const { writes } = await mock(page);
  const list = page.locator('[aria-label="MCP server results"]');
  await expect(list).toContainText("tools changed, review needed");
  await expect(list).toContainText("imported");
  await page
    .getByRole("button", { name: "Manage weather", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Review weather", exact: true })
    .click();
  const review = formDialog(page, /^Review .+$/);
  await expect(review).toContainText("Schema changed");
  // The previously approved team is preselected; the new tool is unchecked.
  await expect(
    page.getByLabel(`Allow ${team.name} to call lookup`),
  ).toBeChecked();
  await expect(
    page.getByLabel(`Allow ${team.name} to call admin_reset`),
  ).not.toBeChecked();
  await expect(review).toContainText(
    "Not offered: its input schema uses constructs",
  );
  await expect(page.getByLabel(`Allow ${team.name} to call ask`)).toHaveCount(
    0,
  );
  // The badge carries a sentence; unwrapped it pushed a phone page sideways.
  await page.setViewportSize({ width: 375, height: 812 });
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          document.documentElement.scrollWidth -
          document.documentElement.clientWidth,
      ),
    )
    .toBe(0);
  await review.getByLabel("Review notes").fill("schema reviewed");
  await page.getByRole("button", { name: "Approve" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0]).toEqual({
    method: "POST",
    path: "/mcp/managed-servers/weather/approve",
    body: {
      snapshot_id: 9,
      version: 4,
      notes: "schema reviewed",
      tools: [
        {
          name: "lookup",
          schema_sha256: "b".repeat(64),
          allowed_team_ids: [team.id],
        },
      ],
    },
  });
});

test("import sends mcp.json and reports refused local commands", async ({
  page,
}) => {
  const { writes } = await mock(page);
  await page.getByText("Import and discover servers", { exact: true }).click();
  await page.getByRole("button", { name: "Import mcp.json" }).click();
  await page
    .getByRole("dialog", { name: "Import mcp.json", exact: true })
    .locator("textarea")
    .fill(
      '{"mcpServers":{"docs":{"url":"https://docs.example.com/mcp"},"fs":{"command":"npx"}}}',
    );
  await page.getByRole("button", { name: "Import as drafts" }).click();
  await expect(page.getByRole("status")).toContainText(
    "Imported 1 as draft(s); skipped fs (local command)",
  );
  expect(writes[0].body.mcpServers.fs.command).toBe("npx");
});

test("viewers see the queue without review controls", async ({ page }) => {
  await mock(page, { manage: false });
  await expect(
    page.getByRole("button", { name: "Review weather" }),
  ).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Add server" })).toHaveCount(0);
});

// Discover reads the registry through the gateway and fills the form.
test("discover a registry server and draft it", async ({ page }) => {
  const { writes, catalogQueries } = await mock(page, { catalog: true });
  await page.getByText("Import and discover servers", { exact: true }).click();
  await page.getByRole("button", { name: "Discover" }).click();
  const results = page.locator('[aria-label="MCP catalog results"]');
  await expect(results).toContainText("needs Authorization (secret)");
  await expect(results).toContainText(
    "Runs locally only (npm:@acme/files-mcp)",
  );
  await expect(
    page.getByRole("button", { name: "Use io.github.acme/files" }),
  ).toHaveCount(0);
  await page.getByRole("button", { name: "More", exact: true }).click();
  await expect(results).toContainText("Second page");
  await page.getByLabel("Search the MCP registry").fill("tickets");
  await page.getByLabel("Search the MCP registry").press("Enter");
  await expect
    .poll(() => catalogQueries.at(-1))
    .toBe("limit=20&search=tickets");
  await page
    .getByRole("button", { name: "Use io.github.acme/tickets" })
    .click();
  const form = formDialog(page, "New MCP server");
  await expect(form.getByLabel("ID")).toHaveValue("tickets");
  await expect(form.getByLabel("Endpoint URL")).toHaveValue(
    "https://mcp.acme.dev/mcp",
  );
  await expect(form).toContainText("Authorization (required), a secret");
  await form.getByRole("button", { name: "Save draft" }).click();
  await expect
    .poll(() => writes.at(-1)?.body)
    .toEqual({
      id: "tickets",
      name: "tickets",
      endpoint_url: "https://mcp.acme.dev/mcp",
      auth: "none",
    });
});

test("no Discover without the catalog flag", async ({ page }) => {
  await mock(page);
  await expect(page.getByRole("button", { name: "Discover" })).toHaveCount(0);
});

test("V11 malformed registry transport never enables its existing writer", async ({
  page,
}) => {
  const { writes } = await mock(page, { poisoned: true });
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "MCP registry", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveText("MCP registry");
  await expect(
    page.getByRole("button", { name: "Add server", exact: true }),
  ).toHaveCount(0);
  expect(writes).toHaveLength(0);
});

test("discovery history shows the diff and approves against the reviewed base", async ({
  page,
}) => {
  servers[0].approved_snapshot = 7;
  try {
    const { writes } = await mock(page, { history: true });
    await page
      .getByRole("button", { name: "Manage weather", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Review weather", exact: true })
      .click();
    const history = page.getByRole("region", { name: "Discovery history" });
    await expect(history).toContainText("Changes since approved snapshot #7");
    await expect(history).toContainText(
      "lookup · Schema changed · approved tool, quarantined until re-approved",
    );
    await expect(history).toContainText("retired_tool · Removed");
    await history.getByText("Snapshot lineage (2)").click();
    await expect(history).toContainText("#9");
    await expect(history).toContainText("drift from #7");
    await history.getByText("Grant revisions (1)").click();
    await expect(history).toContainText("Revision 1");
    await page.setViewportSize({ width: 375, height: 812 });
    await expect
      .poll(() =>
        page.evaluate(
          () =>
            document.documentElement.scrollWidth -
            document.documentElement.clientWidth,
        ),
      )
      .toBe(0);
    await page.getByRole("button", { name: "Approve" }).click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0].body.base_snapshot_id).toBe(7);
  } finally {
    delete servers[0].approved_snapshot;
  }
});

test("without discovery history the approval sends no base", async ({
  page,
}) => {
  servers[0].approved_snapshot = 7;
  try {
    const { writes } = await mock(page);
    await page
      .getByRole("button", { name: "Manage weather", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Review weather", exact: true })
      .click();
    await expect(
      page.getByRole("region", { name: "Discovery history" }),
    ).toHaveCount(0);
    await page.getByRole("button", { name: "Approve" }).click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0].body.base_snapshot_id).toBeUndefined();
  } finally {
    delete servers[0].approved_snapshot;
  }
});
