import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The public hub lists MCP servers, agents and skills next to models,
// and the console AI hub publishes them item by item.
const server = {
  id: "docs",
  title: "Documentation search",
  description: "Search the product documentation.",
  tags: ["search"],
  transport: "streamable_http",
  tools_path: "/v1/mcp/servers/docs/tools",
  call_path: "/v1/mcp/servers/docs/tools/call",
};
const agent = {
  id: "helper",
  title: "Helper",
  description: "Answers questions",
  tags: [],
  endpoint: "/a2a/helper",
  card_path: "/a2a/helper/.well-known/agent-card.json",
};
const skill = {
  id: "release-notes",
  title: "Release notes",
  description: "Writes release notes",
  tags: ["writing"],
  revision: 2,
  files_sha256: "a".repeat(64),
  files: ["SKILL.md"],
  bundle_path: "/api/v1/admin/skills/release-notes/bundle",
};

async function noOverflow(page) {
  const layout = await page.evaluate(() => ({
    width: document.documentElement.clientWidth,
    body: document.documentElement.scrollWidth,
  }));
  expect(layout.body).toBeLessThanOrEqual(layout.width);
}

for (const width of [1440, 390])
  test(`public hub tabs list published kinds without private fields at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await page.context().clearCookies();
    const admin = [];
    await page.route("**/hub", async (route) =>
      route.fulfill({ response: await page.request.get("/ui") }),
    );
    await page.route("**/api/v1/admin/**", async (route) => {
      admin.push(route.request().url());
      await route.fulfill({ status: 401, json: {} });
    });
    await page.route("**/v1/hub/models", (route) =>
      route.fulfill({ json: { data: [] } }),
    );
    await page.route("**/v1/hub/mcp-servers", (route) =>
      route.fulfill({
        json: {
          data: [
            {
              ...server,
              url: "https://internal.example/mcp",
              teams: ["secret-team"],
            },
          ],
        },
      }),
    );
    await page.route("**/v1/hub/agents", (route) =>
      route.fulfill({ json: { data: [agent] } }),
    );
    // A disabled kind answers 404: its tab must not appear.
    await page.route("**/v1/hub/skills", (route) =>
      route.fulfill({
        status: 404,
        json: { error: { code: "feature_disabled" } },
      }),
    );
    await page.goto("/hub");
    const tabs = page.getByRole("tablist", { name: "Hub sections" });
    await expect(tabs.getByRole("tab", { name: "MCP servers" })).toBeVisible();
    await expect(tabs.getByRole("tab", { name: "Agents" })).toBeVisible();
    await expect(tabs.getByRole("tab", { name: "Skills" })).toHaveCount(0);
    await expect(
      page.getByRole("heading", { name: "Find your next model." }),
    ).toBeVisible();
    await tabs.getByRole("tab", { name: "MCP servers" }).click();
    await expect(
      page.getByRole("heading", { name: "Documentation search" }),
    ).toBeVisible();
    await expect(
      page.getByText("GET /v1/mcp/servers/docs/tools"),
    ).toBeVisible();
    await expect(page.getByText("internal.example")).toHaveCount(0);
    await expect(page.getByText("secret-team")).toHaveCount(0);
    await noOverflow(page);
    await tabs.getByRole("tab", { name: "Agents" }).click();
    await expect(page.getByRole("heading", { name: "Helper" })).toBeVisible();
    await expect(page.getByText("POST /a2a/helper")).toBeVisible();
    await page.getByLabel("Search published agents").fill("nothing-like-this");
    await expect(
      page.getByRole("heading", { name: "No matching published agents" }),
    ).toBeVisible();
    await noOverflow(page);
    expect(admin).toEqual([]);
  });

function hubView(listings) {
  const published = (kind, id) =>
    listings[kind].some((l) => l.id === id && l.published);
  return {
    version: 7,
    source: "console",
    listings,
    declared: { mcp_servers: [], agents: [], skills: [] },
    features: { mcp_servers: true, agents: true, skills: false },
    candidates: {
      mcp_servers: [{ id: "docs", name: "Docs search", status: "active" }],
      agents: [{ id: "helper", name: "Helper", status: "active" }],
      skills: [
        { id: "release-notes", name: "Release notes", status: "published" },
      ],
    },
    preview: {
      mcp_servers: published("mcp_servers", "docs") ? [server] : [],
      agents: published("agents", "helper") ? [agent] : [],
      skills: [],
    },
    restart_required: false,
  };
}

for (const width of [1440, 390])
  test(`console AI hub toggles one listing with the reviewed version at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const config = structuredClone(fixtures.config);
    config.features.public_model_hub = true;
    config.permissions = [
      ...new Set([...config.permissions, "config:read", "models:manage"]),
    ];
    let listings = {
      mcp_servers: [
        { id: "docs", published: false, title: "Kept title", tags: ["kept"] },
      ],
      agents: [{ id: "helper", published: true }],
      skills: [{ id: "release-notes", published: true }],
    };
    const writes = [];
    await page.route("**/v1/hub/models", (route) =>
      route.fulfill({
        json: {
          data: [
            {
              id: "chat",
              title: "Chat",
              description: "",
              tags: [],
              capabilities: ["chat"],
            },
          ],
        },
      }),
    );
    await page.route("**/api/v1/admin/**", async (route) => {
      const req = route.request(),
        path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
      if (path === "/hub/listings" && req.method() === "PUT") {
        writes.push({
          body: req.postDataJSON(),
          csrf: req.headers()["x-csrf-token"],
        });
        listings = req.postDataJSON().listings;
        return route.fulfill({ json: { version: 8 } });
      }
      if (path === "/hub/listings")
        return route.fulfill({ json: hubView(listings) });
      if (path === "/config") return route.fulfill({ json: config });
      if (path === "/session")
        return route.fulfill({ json: { csrf_token: "ai-hub-test" } });
      if (path === "/features")
        return route.fulfill({
          json: { version: config.version, features: config.feature_states },
        });
      return route.fulfill({ json: { data: [], items: [] } });
    });
    await page.goto("/ui#/ai_hub");
    await expect(page.getByRole("heading", { name: "AI hub" })).toBeVisible();
    const open = page.getByRole("link", { name: "Open public hub" });
    await expect(open).toHaveAttribute("href", "/hub");
    await expect(open).toHaveAttribute("target", "_blank");
    await expect(page.getByText("Chat", { exact: true })).toBeVisible();
    const sections = page.getByRole("tablist", { name: "AI hub sections" });
    await sections.getByRole("tab", { name: "MCP servers" }).click();
    await expect(page.getByText("Public listing on")).toBeVisible();
    const row = page
      .locator(".identity-row")
      .filter({ has: page.getByRole("button", { name: "Manage docs" }) });
    await expect(row).toContainText("Private");
    await noOverflow(page);
    await row.getByRole("button", { name: "Manage docs" }).click();
    await page.getByRole("button", { name: "Publish", exact: true }).click();
    await expect.poll(() => writes.length).toBe(1);
    await expect(row).toContainText("Listed publicly");
    // Only the toggled item changes; its reviewed text and the others stay.
    expect(writes[0].csrf).toBe("ai-hub-test");
    expect(writes[0].body).toEqual({
      version: 7,
      listings: {
        mcp_servers: [
          { id: "docs", published: true, title: "Kept title", tags: ["kept"] },
        ],
        agents: [{ id: "helper", published: true }],
        skills: [{ id: "release-notes", published: true }],
      },
    });
    await page.getByText("Public preview", { exact: true }).click();
    await expect(
      page.getByRole("heading", { name: "Documentation search" }),
    ).toBeVisible();
    await sections.getByRole("tab", { name: "Skills" }).click();
    await expect(page.getByText("Public listing off")).toBeVisible();
    await expect(
      page.getByText("Published; flag off, not listed"),
    ).toBeVisible();
    await noOverflow(page);
  });

test("console AI hub is read-only without models:manage", async ({ page }) => {
  const config = structuredClone(fixtures.config);
  config.features.public_model_hub = true;
  config.permissions = config.permissions.filter((p) => p !== "models:manage");
  await page.route("**/v1/hub/models", (route) =>
    route.fulfill({ json: { data: [] } }),
  );
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (path === "/hub/listings")
      return route.fulfill({
        json: hubView({ mcp_servers: [], agents: [], skills: [] }),
      });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "ai-hub-test" } });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.goto("/ui#/ai_hub");
  await page
    .getByRole("tablist", { name: "AI hub sections" })
    .getByRole("tab", { name: "Agents" })
    .click();
  await expect(page.getByRole("button", { name: "Manage helper" })).toHaveCount(
    0,
  );
});

test("console AI hub explains unreadable, truncated and non-executable candidates", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.public_model_hub = true;
  const view = hubView({ mcp_servers: [], agents: [], skills: [] });
  view.candidates.mcp_servers[0].status = "not_executable";
  view.candidate_notes = {
    mcp_servers: { reason: "", total: 1, truncated: false },
    agents: { reason: "", total: 1, truncated: false },
    skills: { reason: "", total: 250, truncated: true },
  };
  let reason = "";
  await page.route("**/v1/hub/models", (route) =>
    route.fulfill({ json: { data: [] } }),
  );
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (path === "/hub/listings") {
      const next = structuredClone(view);
      if (reason) {
        next.candidates.skills = [];
        next.candidate_notes.skills = { reason, total: 0, truncated: false };
      }
      return route.fulfill({ json: next });
    }
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "ai-hub-test" } });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.goto("/ui#/ai_hub");
  const sections = page.getByRole("tablist", { name: "AI hub sections" });
  await sections.getByRole("tab", { name: "Skills" }).click();
  await expect(
    page.getByText("Showing the first 1 of 250 skills."),
  ).toBeVisible();
  await sections.getByRole("tab", { name: "MCP servers" }).click();
  await expect(page.getByText("not_executable")).toBeVisible();
  reason = "skills_unreadable_for_role";
  await page.reload();
  await page
    .getByRole("tablist", { name: "AI hub sections" })
    .getByRole("tab", { name: "Skills" })
    .click();
  await expect(
    page.getByText("Your role cannot read the skill registry"),
  ).toBeVisible();
});

test("published hub text with markup renders inert", async ({ page }) => {
  await page.context().clearCookies();
  await page.route("**/hub", async (route) =>
    route.fulfill({ response: await page.request.get("/ui") }),
  );
  await page.route("**/api/v1/admin/**", (route) =>
    route.fulfill({ status: 401, json: {} }),
  );
  const payload = `<script>window.__hubPwned=1</script><img src=x onerror="window.__hubPwned=2">`;
  await page.route("**/v1/hub/models", (route) =>
    route.fulfill({ json: { data: [] } }),
  );
  await page.route("**/v1/hub/agents", (route) =>
    route.fulfill({
      json: {
        data: [
          {
            ...agent,
            title: payload.slice(0, 128),
            description: "[click](javascript:alert(1)) " + payload,
            tags: ["<b>bold</b>"],
          },
        ],
      },
    }),
  );
  await page.goto("/hub");
  await page
    .getByRole("tablist", { name: "Hub sections" })
    .getByRole("tab", { name: "Agents" })
    .click();
  await expect(
    page.getByText("[click](javascript:alert(1))", { exact: false }),
  ).toBeVisible();
  const state = await page.evaluate(() => ({
    pwned: window.__hubPwned,
    scripts: document.querySelectorAll(
      ".public-hub-card script, .public-hub-card img",
    ).length,
    links: [...document.querySelectorAll(".public-hub-card a")].map((a) =>
      a.getAttribute("href"),
    ),
    bold: document.querySelectorAll(".public-hub-card b").length,
  }));
  expect(state).toEqual({ pwned: undefined, scripts: 0, links: [], bold: 0 });
});

for (const width of [1440, 390])
  test(`hub cache policy preserves listings, CSRF and conflict draft at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1100 });
    const config = structuredClone(fixtures.config);
    config.features.public_model_hub = true;
    const writes = [];
    let version = 7;
    let listings = {
      mcp_servers: [],
      agents: [{ id: "helper", published: true }],
      skills: [],
      cache: {
        ttl: width === 390 ? "" : "45s",
        error_ttl: "1s",
        read_timeout: "3s",
      },
    };
    await page.route("**/v1/hub/models", (route) =>
      route.fulfill({ json: { data: [] } }),
    );
    await page.route("**/api/v1/admin/**", async (route) => {
      const req = route.request();
      const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
      if (path === "/hub/listings" && req.method() === "PUT") {
        writes.push({
          body: req.postDataJSON(),
          csrf: req.headers()["x-csrf-token"],
        });
        if (writes.length === 1) {
          version = 8;
          return route.fulfill({
            status: 409,
            json: {
              error: { code: "version_conflict", message: "Changed elsewhere" },
            },
          });
        }
        listings = req.postDataJSON().listings;
        return route.fulfill({ status: 204 });
      }
      if (path === "/hub/listings")
        return route.fulfill({
          json: {
            ...hubView(listings),
            version,
            cache_defaults: { ttl: "30s", error_ttl: "5s", read_timeout: "5s" },
          },
        });
      if (path === "/config") return route.fulfill({ json: config });
      if (path === "/session")
        return route.fulfill({ json: { csrf_token: "ai-hub-test" } });
      if (path === "/features")
        return route.fulfill({
          json: { version: config.version, features: config.feature_states },
        });
      return route.fulfill({ json: { data: [], items: [] } });
    });
    await page.goto("/ui#/ai_hub");
    await page.getByText("Hub settings and links", { exact: true }).click();
    const panel = page.getByRole("region", {
      name: "Skill listing cache policy",
    });
    const ttl = panel.getByLabel("Cache TTL", { exact: true });
    await expect(ttl).toHaveValue(width === 390 ? "30s" : "45s");
    const spacing = await panel.evaluate((node) => {
      const card = node.getBoundingClientRect();
      const fields = [...node.querySelectorAll("input")];
      const field = fields[0].getBoundingClientRect();
      const last = fields.at(-1).getBoundingClientRect();
      const previous = node.previousElementSibling?.getBoundingClientRect();
      return {
        left: field.left - card.left,
        right: card.right - last.right,
        gap: previous ? card.top - previous.bottom : 20,
      };
    });
    expect(spacing.left).toBeGreaterThanOrEqual(16);
    expect(spacing.right).toBeGreaterThanOrEqual(16);
    expect(spacing.gap).toBeGreaterThanOrEqual(16);
    await ttl.fill("2m");
    await panel.getByRole("button", { name: "Save cache policy" }).click();
    await expect.poll(() => writes.length).toBe(1);
    await expect(page.getByRole("alert")).toContainText(
      "Configuration changed elsewhere",
    );
    await expect(ttl).toHaveValue("2m");
    await panel.getByRole("button", { name: "Save cache policy" }).click();
    await expect.poll(() => writes.length).toBe(2);
    expect(writes[1].csrf).toBe("ai-hub-test");
    expect(writes[1].body).toEqual({
      version: 8,
      listings: {
        mcp_servers: [],
        agents: [{ id: "helper", published: true }],
        skills: [],
        cache: { ttl: "2m", error_ttl: "1s", read_timeout: "3s" },
      },
    });
    await expect(ttl).toHaveValue("2m");
    await noOverflow(page);
  });

test("leaving the hub cancels a pending policy mutation without a late reload", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.public_model_hub = true;
  let reads = 0;
  let release;
  const pending = new Promise((resolve) => {
    release = resolve;
  });
  let mutationStarted;
  const started = new Promise((resolve) => {
    mutationStarted = resolve;
  });
  await page.route("**/v1/hub/models", (route) =>
    route.fulfill({ json: { data: [] } }),
  );
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (path === "/hub/listings" && req.method() === "PUT") {
      mutationStarted();
      await pending;
      await route.fulfill({ status: 204 }).catch(() => {});
      return;
    }
    if (path === "/hub/listings") {
      reads++;
      return route.fulfill({
        json: {
          ...hubView({ mcp_servers: [], agents: [], skills: [] }),
          cache_defaults: { ttl: "30s", error_ttl: "5s", read_timeout: "5s" },
        },
      });
    }
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "ai-hub-test" } });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.goto("/ui#/ai_hub");
  await page.getByText("Hub settings and links", { exact: true }).click();
  const panel = page.getByRole("region", {
    name: "Skill listing cache policy",
  });
  await panel.getByLabel("Cache TTL", { exact: true }).fill("1m");
  await panel.getByRole("button", { name: "Save cache policy" }).click();
  await started;
  const aborted = page.waitForEvent(
    "requestfailed",
    (request) =>
      request.method() === "PUT" && request.url().includes("/hub/listings"),
  );
  await page
    .getByRole("button", { name: "API reference", exact: true })
    .click();
  await expect(panel).toHaveCount(0);
  await aborted;
  release();
  await expect(
    page
      .getByRole("status")
      .filter({ hasText: "Skill listing cache policy saved" }),
  ).toHaveCount(0);
  expect(reads).toBe(1);
});
