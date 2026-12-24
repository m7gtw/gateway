import { openManage } from "./row-menu.mjs";
import { openFold } from "./fixtures.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const manifest = (over) => ({
  id: "ticket-guard",
  version: "1.0.0",
  name: "Ticket guard",
  kind: "guardrail",
  abi: "m7gtw-ext-v1",
  host_functions: ["http_call"],
  egress: ["https://api.example.com"],
  secrets: ["API_TOKEN"],
  limits: { memory_pages: 512, timeout_ms: 200, max_output_bytes: 65536 },
  ...over,
});
const version = (over) => ({
  extension_id: "ticket-guard",
  version: "1.0.0",
  manifest: manifest({}),
  module_sha256: "ab".repeat(32),
  module_bytes: 5 << 20,
  status: "approved",
  source: "admin",
  submitted_by: "admin",
  signature_key_id: "release",
  signature_verdict: "verified",
  load_status: "loaded",
  created_at: "2026-11-15T01:00:00Z",
  ...over,
});

async function open(
  page,
  { width = 1440, enabled = true, role = "admin" } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.extensions = enabled;
  config.features.extension_submissions = true;
  const base = (config.permissions || []).filter(
    (p) => !p.startsWith("extensions:"),
  );
  config.permissions = [
    ...base,
    "extensions:read",
    ...(role === "admin" ? ["extensions:manage", "extensions:bind"] : []),
    ...(role === "team_admin" ? ["extensions:submit", "extensions:bind"] : []),
  ];
  config.viewer_team_ids = ["blue"];
  const calls = [];
  let plugins = [
    {
      id: "ticket-guard",
      kind: "guardrail",
      active_version: "2.0.0",
      previous_version: "1.0.0",
      revision: 3,
      versions: [
        version({ version: "2.0.0" }),
        version({ load_status: "not_loaded" }),
      ],
      bindings: [
        {
          extension_id: "ticket-guard",
          team_id: "blue",
          enabled: true,
          egress: ["https://api.example.com"],
          secrets: ["API_TOKEN"],
        },
      ],
    },
    {
      id: "js-guard",
      kind: "guardrail",
      active_version: "1.0.0",
      revision: 1,
      versions: [
        version({
          extension_id: "js-guard",
          manifest: manifest({
            id: "js-guard",
            runtime: "javascript",
            host_functions: [],
            egress: [],
            secrets: [],
          }),
          module_bytes: 900,
        }),
      ],
      bindings: [],
    },
    {
      id: "blue-guard",
      kind: "guardrail",
      owner_team: "blue",
      revision: 1,
      versions: [
        version({
          extension_id: "blue-guard",
          status: "pending_review",
          source: "submission",
          submitted_team: "blue",
          signature_key_id: "",
          signature_verdict: "unsigned",
          load_status: "not_loaded",
        }),
      ],
      bindings: [],
    },
  ];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const u = new URL(req.url());
    const path = u.pathname.replace("/api/v1/admin", "");
    if (path.startsWith("/extensions")) {
      calls.push({
        method: req.method(),
        path,
        body: req.postData() ? JSON.parse(req.postData()) : undefined,
        csrf: req.headers()["x-csrf-token"],
      });
    }
    if (path === "/extensions" && req.method() === "GET") {
      await route.fulfill({
        json: {
          data: plugins,
          trusted_keys: [{ id: "release", fingerprint: "0123456789abcdef" }],
          extensions: {
            max_module_bytes: 16777216,
            max_memory_pages: 1024,
            max_timeout_ms: 1000,
            max_input_bytes: 1048576,
            max_output_bytes: 1048576,
            max_concurrency: 32,
            team_max_concurrency: 4,
            audit_retention_days: 30,
            http: {
              max_calls: 4,
              timeout_ms: 2000,
              max_response_bytes: 262144,
            },
            code_mode: {
              max_program_bytes: 16384,
              max_steps: 25,
              timeout_ms: 15000,
              step_timeout_ms: 10000,
              max_result_bytes: 65536,
              max_step_bytes: 262144,
              memory_pages: 1024,
              heap_bytes: 33554432,
              search_limit: 10,
              team_concurrency: 2,
            },
          },
          counters: { ok: 41, timeout: 1, refused_team_concurrency: 2 },
          abi: "m7gtw-ext-v1",
          host_functions: ["http_call"],
          features: {
            guardrails: true,
            submissions: true,
            javascript: false,
            code_mode: false,
          },
        },
      });
      return;
    }
    if (path === "/extensions/executions") {
      await route.fulfill({
        json: {
          data: [
            {
              id: "xe_" + "1".repeat(32),
              runtime: "javascript",
              hook: "guardrail_input",
              extension_id: "js-guard",
              version: "1.0.0",
              team_id: "blue",
              outcome: "program_error",
              duration_ms: 2,
              http_calls: 0,
              http_denied: 0,
              output_bytes: 0,
              created_at: "2026-11-15T03:01:00Z",
            },
            {
              id: "xe_" + "0".repeat(32),
              runtime: "wasm",
              hook: "guardrail_input",
              extension_id: "ticket-guard",
              version: "2.0.0",
              team_id: "blue",
              outcome: "ok",
              verdict: "redact",
              duration_ms: 3,
              http_calls: 1,
              http_denied: 0,
              output_bytes: 80,
              created_at: "2026-11-15T03:00:00Z",
            },
          ],
        },
      });
      return;
    }
    if (path === "/extensions/ticket-guard/rollback") {
      plugins[0] = {
        ...plugins[0],
        active_version: "1.0.0",
        previous_version: "2.0.0",
      };
      await route.fulfill({ json: plugins[0] });
      return;
    }
    if (path.endsWith("/approve")) {
      plugins[2].versions[0] = {
        ...plugins[2].versions[0],
        status: "approved",
        signature_verdict: "verified",
        signature_key_id: "release",
      };
      await route.fulfill({ json: plugins[2].versions[0] });
      return;
    }
    if (path.startsWith("/extensions/")) {
      await route.fulfill({
        status:
          req.method() === "PUT" && path.includes("/secrets/") ? 204 : 200,
        body: req.method() === "PUT" && path.includes("/secrets/") ? "" : "{}",
      });
      return;
    }
    await route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/teams"
                ? { data: fixtures.teams }
                : { items: [], has_more: false, next_offset: 0 },
    });
  });
  await page.goto("/ui/");
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  return {
    calls,
    nav: page.getByRole("button", { name: "Extensions", exact: true }),
  };
}

for (const width of [1440, 390])
  test(`extensions inventory, rollback, review and bindings at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const { calls, nav } = await open(page, { width });
    await nav.click();
    await openFold(page, "Runtime and limits");
    await expect(page.getByLabel("Runtime")).toContainText(
      "release (0123456789abcdef)",
    );
    await expect(page.getByLabel("Extension limits")).toContainText(
      "http_call: 4 calls of 2000 ms",
    );
    await expect(page.getByLabel("Code mode limits")).toContainText(
      "program up to 16384 bytes, 25 steps",
    );
    await expect(page.getByLabel("Outcome counters")).toContainText(
      "refused_team_concurrency 2",
    );
    await showPlugin(page, "ticket-guard");
    const versions = page.getByRole("table", {
      name: "Versions of ticket-guard",
    });
    await expect(versions).toContainText("verified (release)");
    await expect(versions).toContainText("loaded");
    await expect(
      page.getByRole("list", { name: "Bindings of ticket-guard" }),
    ).toContainText("secrets API_TOKEN");
    await page
      .getByRole("button", { name: "Manage ticket-guard", exact: true })
      .click();
    await page.getByRole("button", { name: "Roll back to 1.0.0" }).click();
    await expect(page.getByRole("status")).toContainText(
      "rolled back to 1.0.0",
    );
    // Approval needs the reviewer's trusted signature.
    await showPlugin(page, "blue-guard");
    const approve = page.getByRole("button", {
      name: "Approve blue-guard 1.0.0",
    });
    await openManage(page, "blue-guard 1.0.0");
    await expect(approve).toBeDisabled();
    await page.keyboard.press("Escape");
    await page
      .getByLabel("Approval signature", { exact: true })
      .fill('{"key_id":"release","value":"c2ln"}');
    await openManage(page, "blue-guard 1.0.0");
    await approve.click();
    await expect(page.getByRole("status")).toContainText("approved");
    // A secret is write-only: the field clears after saving.
    await showPlugin(page, "ticket-guard");
    const secret = page.getByLabel("Secret API_TOKEN for ticket-guard");
    await secret.fill("team-secret-value");
    await page.getByRole("button", { name: "Save secret" }).first().click();
    await expect(page.getByRole("status")).toContainText(
      "Secret API_TOKEN stored",
    );
    await expect(secret).toHaveValue("");
    await openFold(page, "Recent executions");
    await expect(
      page.getByRole("table", { name: "Execution audit" }),
    ).toContainText("redact");
    const rollback = calls.find((c) => c.path.endsWith("/rollback"));
    expect(rollback.method).toBe("POST");
    expect(rollback.csrf).toBe("synthetic-csrf");
    expect(calls.find((c) => c.path.endsWith("/approve")).body).toEqual({
      signature: { key_id: "release", value: "c2ln" },
    });
    expect(calls.find((c) => c.path.includes("/secrets/")).body).toEqual({
      value: "team-secret-value",
    });
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });

async function showPlugin(page, id) {
  const menu = await openManage(page, id);
  await menu
    .getByRole("button", { name: "View versions and bindings", exact: true })
    .click();
}

test("extensions: team administrator submits but cannot review; viewer sees no actions; flag off hides the page", async ({
  page,
}) => {
  const team = await open(page, { role: "team_admin" });
  await team.nav.click();
  await page
    .getByRole("button", { name: "Submit a version", exact: true })
    .click();
  await expect(page.getByRole("button", { name: /^Approve / })).toHaveCount(0);
  await expect(page.getByRole("button", { name: /Roll back/ })).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Submit for review" }),
  ).toBeVisible();
  await expect(page.getByLabel("Submission team")).toHaveValue("blue");
  const viewer = await open(page, { role: "viewer" });
  await viewer.nav.click();
  await showPlugin(page, "ticket-guard");
  await expect(
    page.getByRole("table", { name: "Versions of ticket-guard" }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", {
      name: /Submit|Upload|Activate|Save secret|Remove/,
    }),
  ).toHaveCount(0);
  const off = await open(page, { enabled: false });
  await expect(off.nav).toHaveCount(0);
});

test("extensions: JavaScript plugins show their runtime and upload their source as text", async ({
  page,
}) => {
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  const { calls, nav } = await open(page);
  await nav.click();
  await showPlugin(page, "js-guard");
  await expect(
    page.getByRole("table", { name: "Versions of js-guard" }),
  ).toContainText("JavaScript");
  await showPlugin(page, "ticket-guard");
  await expect(
    page.getByRole("table", { name: "Versions of ticket-guard" }),
  ).toContainText("WebAssembly");
  await page
    .locator("summary")
    .filter({ hasText: /^Recent executions$/ })
    .click();
  await expect(
    page.getByRole("table", { name: "Execution audit" }),
  ).toContainText("program_error");
  const source =
    'function guardrail(request) { return { action: "allow" }; }\n';
  const jsManifest = manifest({
    id: "js-guard",
    version: "2.0.0",
    runtime: "javascript",
    host_functions: [],
    egress: [],
    secrets: [],
  });
  await page.getByRole("button", { name: "Add version", exact: true }).click();
  await page.getByLabel("Manifest").fill(JSON.stringify(jsManifest));
  await page.getByLabel("Module file").setInputFiles({
    name: "plugin.js",
    mimeType: "text/javascript",
    buffer: Buffer.from(source),
  });
  await page
    .getByLabel("Signature", { exact: true })
    .fill('{"key_id":"release","value":"c2ln"}');
  await page.getByRole("button", { name: "Upload and activate" }).click();
  await expect(page.getByRole("status")).toContainText(
    "Version uploaded and activated",
  );
  const upload = calls.find(
    (c) => c.method === "POST" && c.path === "/extensions",
  );
  expect(upload.body).toEqual({
    manifest: jsManifest,
    source,
    signature: { key_id: "release", value: "c2ln" },
    activate: true,
  });
  expect(upload.csrf).toBe("synthetic-csrf");
  expect(errors).toEqual([]);
});
