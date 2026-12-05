import { test } from "node:test";
import assert from "node:assert/strict";
import { catalogPage, exploreCatalog } from "../src/catalogExplorer.ts";

const models = [
  {
    id: "alpha/text",
    name: "Alpha",
    provider: "alpha",
    mode: "chat",
    context_length: 32768,
    input_modalities: ["text"],
    tags: ["free"],
  },
  {
    id: "beta/vision",
    name: "Vision",
    provider: "beta",
    mode: "chat",
    context_length: 131072,
    input_modalities: ["image", "text"],
  },
  {
    id: "gamma/audio",
    name: "Audio",
    provider: "gamma",
    mode: "audio",
    output_modalities: ["audio"],
    context_length: 4096,
  },
  { id: "delta/unknown", name: "Unknown" },
];
const base = {
  query: "",
  provider: "",
  mode: "",
  modality: "",
  minContext: 0,
  sort: "published",
};

test("catalog filters use published modality, context and source metadata", () => {
  assert.deepEqual(
    exploreCatalog(models, { ...base, modality: "image" }).map((m) => m.id),
    ["beta/vision"],
  );
  assert.deepEqual(
    exploreCatalog(models, { ...base, modality: "audio" }).map((m) => m.id),
    ["gamma/audio"],
  );
  assert.deepEqual(
    exploreCatalog(models, { ...base, minContext: 32768 }).map((m) => m.id),
    ["alpha/text", "beta/vision"],
  );
  assert.deepEqual(
    exploreCatalog(models, {
      ...base,
      provider: "beta",
      mode: "chat",
      query: "VISION",
    }).map((m) => m.id),
    ["beta/vision"],
  );
  assert.deepEqual(
    exploreCatalog(models, { ...base, query: "free" }).map((m) => m.id),
    ["alpha/text"],
  );
});

test("catalog sort and pagination preserve every result without mutating the source", () => {
  assert.deepEqual(
    exploreCatalog(models, { ...base, sort: "context" }).map((m) => m.id),
    ["beta/vision", "alpha/text", "gamma/audio", "delta/unknown"],
  );
  assert.equal(models[0].id, "alpha/text");
  assert.deepEqual(catalogPage(models, 2, 2), {
    page: 2,
    pages: 2,
    items: models.slice(2),
  });
  assert.deepEqual(catalogPage(models, 99, 2), {
    page: 2,
    pages: 2,
    items: models.slice(2),
  });
  assert.deepEqual(catalogPage([], Number.NaN), {
    page: 1,
    pages: 1,
    items: [],
  });
  assert.deepEqual(catalogPage(models, 1, 0).items, models);
});

test("published parameter, replacement and lifecycle filters preserve advisory semantics", async () => {
  const { catalogLifecycle } = await import("../src/catalogExplorer.ts");
  const now = Date.parse("2026-11-06T00:00:00Z");
  const entries = [
    {
      id: "a",
      name: "A",
      parameters: ["response_format"],
      replaced_by: "lab/successor",
      deprecated: true,
    },
    { id: "b", name: "B", expiration_date: "2027-01-01" },
    { id: "c", name: "C", active: false },
    { id: "d", name: "D" },
  ];
  assert.deepEqual(
    exploreCatalog(entries, { ...base, query: "response_format" }, now).map(
      (m) => m.id,
    ),
    ["a"],
  );
  assert.deepEqual(
    exploreCatalog(entries, { ...base, query: "successor" }, now).map(
      (m) => m.id,
    ),
    ["a"],
  );
  for (const [state, expected] of [
    ["deprecated", "a"],
    ["scheduled", "b"],
    ["inactive", "c"],
    ["listed", "d"],
  ])
    assert.deepEqual(
      exploreCatalog(entries, { ...base, lifecycle: state }, now).map(
        (m) => m.id,
      ),
      [expected],
    );
  assert.equal(
    catalogLifecycle(
      { id: "past", name: "Past", expiration_date: "2026-01-01" },
      now,
    ).state,
    "inactive",
  );
  assert.equal(catalogLifecycle(entries[3], now).label, "Listed");
});
