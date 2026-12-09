// The search index is the same bytes however the file system lists the
// pages (scripts/search-index.mjs). A whole site build takes minutes, so the
// gate compares two builds of the one step that was not reproducible: a few
// pages indexed twice, from directories that list them in different orders.
import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, relative } from "node:path";
import * as pagefind from "pagefind";
import { htmlPages, writeSearchIndex } from "../scripts/search-index.mjs";

const PAGES = ["index.html", "quickstart/index.html", "api/index.html", "api/keys/index.html", "zeta/index.html"];
const PAGE = '<!doctype html><html lang="en"><head><title>NAME</title></head><body><main data-pagefind-body>' +
  "<h1>NAME</h1><p>The gateway page NAME talks about keys, budgets and routes.</p></main></body></html>";
const page = (name) => PAGE.replaceAll("NAME", name);

function site(order) {
  const dir = mkdtempSync(join(tmpdir(), "search-index-"));
  for (const name of order) {
    mkdirSync(join(dir, name, ".."), { recursive: true });
    writeFileSync(join(dir, name), page(name));
  }
  return dir;
}

// {path: bytes} of every file under dir/pagefind.
function output(dir) {
  const files = {};
  const walk = (folder) => {
    for (const entry of readdirSync(folder, { withFileTypes: true })) {
      const path = join(folder, entry.name);
      if (entry.isDirectory()) walk(path);
      else files[relative(dir, path)] = readFileSync(path).toString("base64");
    }
  };
  walk(join(dir, "pagefind"));
  return files;
}

test("two builds of the same pages write the same index, whatever order the directory lists them in", async () => {
  const one = site(PAGES);
  const two = site([...PAGES].reverse());
  try {
    assert.deepEqual(htmlPages(one), [...PAGES].sort());
    assert.deepEqual(htmlPages(two), [...PAGES].sort());
    assert.equal(await writeSearchIndex(one), PAGES.length);
    assert.equal(await writeSearchIndex(two), PAGES.length);
    const written = output(one);
    assert.ok(Object.keys(written).some((name) => name.startsWith("pagefind/index/")), "an index was written");
    assert.deepEqual(output(two), written);
    // A second run over the same directory replaces the index with the same bytes.
    await writeSearchIndex(one);
    assert.deepEqual(output(one), written);
  } finally {
    rmSync(one, { recursive: true, force: true });
    rmSync(two, { recursive: true, force: true });
  }
});

test("the order is what changes the bytes: the same pages added in another order write another index", async () => {
  const dir = site(PAGES);
  try {
    await writeSearchIndex(dir);
    const sorted = output(dir);
    rmSync(join(dir, "pagefind"), { recursive: true, force: true });
    try {
      const { index } = await pagefind.createIndex();
      for (const sourcePath of [...PAGES].sort().reverse()) {
        await index.addHTMLFile({ sourcePath, content: readFileSync(join(dir, sourcePath), "utf8") });
      }
      await index.writeFiles({ outputPath: join(dir, "pagefind") });
    } finally {
      await pagefind.close();
    }
    assert.notDeepEqual(output(dir), sorted);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
