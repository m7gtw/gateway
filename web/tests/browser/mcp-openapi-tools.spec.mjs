import { formDialog } from "./form-dialog.mjs";
import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const team = fixtures.teams[0];
const source = {
  id: "pets",
  name: "Pets API",
  endpoint_url: "https://pets.example.com/v1",
  auth: "team_credential",
  kind: "openapi",
  status: "draft",
  drift_pending: false,
  source: "openapi",
  submitted_by: "admin",
  version: 0,
  approvals: [],
  latest_snapshot: {
    id: 3,
    captured_at: "2026-11-14T10:00:00Z",
    tools: [
      {
        name: "listPets",
        description: "List pets",
        schema_sha256: "a".repeat(64),
      },
      {
        name: "createPet",
        description: "POST /pets",
        schema_sha256: "b".repeat(64),
      },
      { name: "patchPet", schema_sha256: "c".repeat(64), unsupported: true },
    ],
  },
};
const mapping = {
  base_url: "https://pets.example.com/v1",
  operations: [
    {
      tool: "listPets",
      method: "GET",
      path: "/pets",
      read_only: true,
      credential: false,
    },
    {
      tool: "createPet",
      method: "POST",
      path: "/pets",
      read_only: false,
      credential: true,
    },
    {
      tool: "patchPet",
      method: "PATCH",
      path: "/pets/{id}",
      read_only: false,
      credential: true,
      unsupported: [
        "request body: schema keyword oneOf is outside the validated subset",
      ],
    },
  ],
};

async function open(page, { enabled = true, width = 1440 } = {}) {
  await page.setViewportSize({ width, height: 1000 });
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(parameterCatalog),
  };
  config.features.mcp_connect = true;
  config.features.mcp_team_credentials = true;
  config.features.mcp_openapi_tools = enabled;
  config.mcp_execution = fixtures.mcpExecution;
  config.permissions = [
    ...(config.permissions || []),
    "mcp_connect:read",
    "mcp_connect:manage",
  ];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON() });
      if (path === "/mcp/openapi-sources")
        return route.fulfill({
          status: 201,
          json: {
            server: source,
            snapshot_id: 3,
            operations: mapping.operations,
            diagnostics: [
              "base_url is not one of the document's servers; the administrator's base_url is used",
            ],
          },
        });
      return route.fulfill({ json: source });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/mcp/managed-servers") data = { data: [source] };
    else if (path === "/mcp/openapi-sources/pets/snapshots/3") data = mapping;
    else if (path === "/teams") data = { data: fixtures.teams };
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
  return writes;
}

for (const width of [1440, 390])
  test(`OpenAPI import sends the document inline and review needs side-effect acknowledgement at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const writes = await open(page, { width });
    const list = page.locator('[aria-label="MCP server results"]');
    await expect(list).toContainText("per-team credential · OpenAPI");
    await expect(page.getByRole("button", { name: "Test pets" })).toHaveCount(
      0,
    );
    await page
      .getByText("Import and discover servers", { exact: true })
      .click();
    await page.getByRole("button", { name: "Import OpenAPI" }).click();
    const form = formDialog(page, "Import OpenAPI document");
    await expect(form.getByLabel("OpenAPI source limits")).toContainText(
      "up to 1048576 bytes and 200 operations",
    );
    await form.getByLabel("Source ID").fill("pets");
    await form.getByLabel("Source name").fill("Pets API");
    await form.getByLabel("API base URL").fill("https://pets.example.com/v1");
    await form.getByLabel("Credential").selectOption("team_credential");
    await form.getByLabel("Security scheme").fill("bearer");
    await form
      .getByLabel(/OpenAPI 3.0 or 3.1 document/)
      .fill("openapi: 3.1.0\npaths: {}\n");
    await form.getByRole("button", { name: "Generate draft tools" }).click();
    await expect(page.getByRole("status")).toContainText(
      "2 of 3 operation(s) generated as draft tools",
    );
    expect(writes[0]).toEqual({
      method: "POST",
      path: "/mcp/openapi-sources",
      body: {
        id: "pets",
        name: "Pets API",
        base_url: "https://pets.example.com/v1",
        auth: "team_credential",
        security_scheme: "bearer",
        spec: "openapi: 3.1.0\npaths: {}\n",
      },
    });
    await page
      .getByRole("button", { name: "Manage pets", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Review pets", exact: true })
      .click();
    const review = formDialog(page, /^Review .+$/);
    await expect(review).toContainText(
      "GET https://pets.example.com/v1/pets · read-only",
    );
    await expect(review).toContainText(
      "POST https://pets.example.com/v1/pets · changes data · sends the team credential",
    );
    await review.getByLabel(`Allow ${team.name} to call listPets`).check();
    const approve = review.getByRole("button", { name: "Approve" });
    await expect(approve).toBeEnabled();
    await review.getByLabel(`Allow ${team.name} to call createPet`).check();
    await expect(approve).toBeDisabled();
    await review
      .getByLabel(/I acknowledge that approved non-GET tools change data/)
      .check();
    await approve.click();
    await expect
      .poll(() =>
        writes.some((w) => w.path === "/mcp/managed-servers/pets/approve"),
      )
      .toBe(true);
    const sent = writes.find(
      (w) => w.path === "/mcp/managed-servers/pets/approve",
    );
    expect(sent.body.acknowledge_side_effects).toBe(true);
    expect(sent.body.tools.map((t) => t.name).sort()).toEqual([
      "createPet",
      "listPets",
    ]);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });

test("OpenAPI import is hidden when the flag is off", async ({ page }) => {
  await open(page, { enabled: false });
  await expect(
    page.getByRole("button", { name: "Import OpenAPI" }),
  ).toHaveCount(0);
});
