import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const [owner, reader] = fixtures.teams;
const stores = [
  {
    id: "vs_0123456789abcdef0123456789abcdef",
    team: owner.id,
    name: "Runbooks",
    embedding_model: "research-embedding",
    dimensions: 1536,
    shared_with: [reader.id],
    source: "api",
    created_by: "key:k1",
    document_count: 2,
    bytes: 4096,
    chunk_count: 7,
    version: 3,
    created_at: "2026-10-25T12:00:00Z",
  },
  {
    id: "vs-handbook",
    team: owner.id,
    name: "Handbook with a deliberately long name to exercise wrapping",
    embedding_model: "research-embedding",
    shared_with: [],
    source: "config",
    created_by: "config",
    document_count: 0,
    bytes: 0,
    chunk_count: 0,
    version: 0,
    created_at: "2026-10-24T12:00:00Z",
  },
];
const docs = [
  {
    id: "doc_1",
    title: "Scheduling runbook",
    usage_bytes: 2048,
    chunk_count: 4,
    created_at: 1792900000,
  },
];

async function mock(page, { manage = true } = {}) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.vector_stores = true;
  config.permissions = [
    ...(config.permissions || []).filter((p) => p !== "vector_stores:manage"),
    "vector_stores:read",
    ...(manage ? ["vector_stores:manage"] : []),
  ];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({
        method: req.method(),
        path,
        body: req.postData() ? req.postDataJSON() : undefined,
      });
      if (req.method() === "DELETE") return route.fulfill({ status: 204 });
      return route.fulfill({ json: stores[0] });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/vector-stores")
      data = {
        stores,
        vector_stores: {
          max_stores_per_team: 20,
          max_documents: 1000,
          max_bytes: 52428800,
          max_chunks: 5000,
          chunk_chars: 1000,
          chunk_overlap: 100,
          ocr_model: "ocr-reader",
        },
      };
    else if (path.endsWith("/documents")) data = { object: "list", data: docs };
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
    .getByRole("button", { name: "Vector stores", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Vector stores",
  );
  return { writes };
}

test("lists stores with owner, capacity and sharing; YAML stores are read-only", async ({
  page,
}) => {
  await mock(page);
  const list = page.locator('[aria-label="Vector store results"]');
  await expect(list).toContainText("Runbooks");
  await expect(list).toContainText(owner.name);
  await expect(list).toContainText("7 of 5000 chunks");
  await expect(list).toContainText(reader.name);
  await expect(list).toContainText("1536 dims");
  await expect(list).toContainText("declared in YAML");
  await expect(
    page.getByRole("button", { name: "Manage Handbook" }),
  ).toHaveCount(0);
  await page.getByRole("button", { name: "Runbooks", exact: true }).click();
  await expect(page.locator('[aria-label="Documents"]')).toContainText(
    "Scheduling runbook",
  );
});

test("sharing sends teams other than the owner with the version", async ({
  page,
}) => {
  const { writes } = await mock(page);
  await page.getByRole("button", { name: "Manage Runbooks" }).click();
  await page.getByRole("button", { name: "Share Runbooks" }).click();
  const panel = formDialog(page, /^Share .+$/);
  // The owner is never offered as a reader of its own store.
  await expect(panel.getByLabel(`Share with ${owner.name}`)).toHaveCount(0);
  await panel.getByLabel(`Share with ${reader.name}`).uncheck();
  await panel.getByRole("button", { name: "Save sharing" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0]).toEqual({
    method: "PUT",
    path: `/vector-stores/${stores[0].id}/sharing`,
    body: { shared_with: [], version: 3 },
  });
});

test("create offers only embedding models and fits a phone screen", async ({
  page,
}) => {
  const { writes } = await mock(page);
  await page.getByRole("button", { name: "New store" }).click();
  const form = formDialog(page, "New vector store");
  const models = await form
    .getByLabel("Embedding model")
    .locator("option")
    .allTextContents();
  expect(models).toEqual(["research-embedding"]);
  await form.getByLabel("Name").fill("Support answers");
  await form.getByLabel("Owner team").selectOption(owner.id);
  await form.getByRole("button", { name: "Create store" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body).toEqual({
    team: owner.id,
    name: "Support answers",
    embedding_model: "research-embedding",
  });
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
});

test("read-only roles see stores without management actions", async ({
  page,
}) => {
  await mock(page, { manage: false });
  await expect(page.getByRole("button", { name: "New store" })).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Manage Runbooks" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Runbooks", exact: true }),
  ).toBeVisible();
});
