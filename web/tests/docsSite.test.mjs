import { test } from "node:test";
import assert from "node:assert/strict";
import { docsHref, docsSiteRoot } from "../src/docsSite.ts";

// Links follow the root the gateway reports, and nothing else.
test("documentation links follow the reported site root only", () => {
  for (const root of [
    "https://docs.example.com/",
    "http://localhost:4321/",
    "https://example.com/gateway/docs/",
    "/docs/",
  ])
    assert.equal(docsSiteRoot(root), root);
  for (const bad of [
    "",
    undefined,
    null,
    7,
    "/docs",
    "/other/",
    "//docs.example.com/",
    "https://docs.example.com",
    "javascript:alert(1)//",
    "ftp://docs.example.com/",
    "https://u:p@docs.example.com/",
    "https://docs.example.com/?a=/",
    "https://docs.example.com/#/",
    "https://docs.example.com/" + "a".repeat(2048) + "/",
  ])
    assert.equal(docsSiteRoot(bad), undefined, String(bad));
  assert.equal(
    docsHref("https://docs.example.com/", "features/public-model-research/"),
    "https://docs.example.com/features/public-model-research/",
  );
  assert.equal(docsHref("/docs/"), "/docs/");
  assert.equal(docsHref("", "security/third-party/"), undefined);
});

// An unusable root from the server hides the links; the page still renders.
test("registry readers keep a usable documentation root and drop any other", async () => {
  const { readRegistryList } = await import("../src/publicRegistry.ts");
  const { list } = await import("./registryFixtures.mjs");
  const { readRegistryQuality, defaultQuality } = await import(
    "../src/registryQuality.ts"
  );
  const { qualityResponse } = await import("./registryQualityFixtures.mjs");
  const page = { offset: 0, limit: 50 };
  for (const [root, kept] of [
    ["https://docs.example.com/", true],
    ["/docs/", true],
    ["", false],
    ["https://docs.example.com:99999/", false],
    ["javascript:alert(1)//", false],
  ]) {
    const raw = { ...list(), docs_enabled: true, docs_site_url: root };
    const got = readRegistryList(raw, page);
    assert.equal(got.docs_site_url, kept ? root : undefined, root);
    const quality = {
      ...qualityResponse(defaultQuality()),
      docs_site_url: root,
    };
    assert.equal(
      readRegistryQuality(quality, defaultQuality()).docs_site_url,
      kept ? root : undefined,
      root,
    );
  }
});
