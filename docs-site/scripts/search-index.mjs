// The search index, written again from the built pages in sorted order.
//
// Starlight runs Pagefind on the build directory, and Pagefind numbers the
// pages in the order the file system lists them. That order differs between
// two checkouts of one commit, so two builds of the same commit wrote
// different index files (two CI deploys of one commit uploaded 82 of them).
// Fed the same pages in path order, Pagefind writes the same bytes; the
// astro.config.mjs integration that calls this runs after Starlight's.
// Pagefind is Starlight's own dependency, the one the lockfile pins; this
// uses it as Starlight does, with the same (default) index options.
import { readdirSync, readFileSync, rmSync } from "node:fs";
import { join, relative, sep } from "node:path";
import * as pagefind from "pagefind";

// Every .html file under dir, as sorted paths relative to it.
export function htmlPages(dir) {
  const pages = [];
  const walk = (folder) => {
    for (const entry of readdirSync(folder, { withFileTypes: true })) {
      const path = join(folder, entry.name);
      if (entry.isDirectory()) walk(path);
      else if (entry.name.endsWith(".html")) pages.push(relative(dir, path).split(sep).join("/"));
    }
  };
  walk(dir);
  return pages.sort();
}

function checked(response, what) {
  if (response.errors.length > 0) throw new Error(`search index: ${what}: ${response.errors.join("; ")}`);
  return response;
}

// Rewrites dir/pagefind/ from the pages of dir; returns how many HTML files
// it read.
export async function writeSearchIndex(dir) {
  const output = join(dir, "pagefind");
  rmSync(output, { recursive: true, force: true });
  const pages = htmlPages(dir);
  try {
    const { index } = checked(await pagefind.createIndex(), "create");
    for (const sourcePath of pages) {
      checked(await index.addHTMLFile({ sourcePath, content: readFileSync(join(dir, sourcePath), "utf8") }), sourcePath);
    }
    checked(await index.writeFiles({ outputPath: output }), "write");
    return pages.length;
  } finally {
    await pagefind.close();
  }
}
