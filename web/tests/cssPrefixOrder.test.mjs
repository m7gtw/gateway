import { test } from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";

// A -webkit- declaration comes before its standard twin in the same rule.
// Vite's CSS minifier (Lightning CSS) keeps only the -webkit- copy when it
// follows the standard one, so Chromium and Firefox silently lost the
// backdrop filter of seventeen rules (the glass blur, and its removal under
// reduced transparency) until the declarations were swapped.
const prefixed = [
  "backdrop-filter",
  "mask",
  "mask-image",
  "user-select",
  "appearance",
  "background-clip",
];

function offenders(css) {
  const found = [];
  for (const property of prefixed) {
    const standardThenPrefixed = new RegExp(
      `(?<![-\\w])${property}:[^;{}]+;\\s*-webkit-${property}:`,
      "g",
    );
    for (const match of css.matchAll(standardThenPrefixed)) {
      found.push(
        `${property} at line ${css.slice(0, match.index).split("\n").length}`,
      );
    }
  }
  return found;
}

test("every console stylesheet puts the -webkit- declaration first", () => {
  const dir = new URL("../src/", import.meta.url);
  const sheets = readdirSync(dir, { recursive: true }).filter((name) =>
    String(name).endsWith(".css"),
  );
  assert.ok(sheets.length > 10, "the console's stylesheets were found");
  const problems = sheets.flatMap((name) =>
    offenders(readFileSync(new URL(name, dir), "utf8")).map(
      (where) => `src/${name}: ${where}`,
    ),
  );
  assert.deepEqual(problems, []);
});

test("the rule finds the order the minifier breaks, and only it", () => {
  assert.deepEqual(
    offenders(
      ".a { backdrop-filter: none;\n  -webkit-backdrop-filter: none; }",
    ),
    ["backdrop-filter at line 1"],
  );
  assert.deepEqual(
    offenders(
      ".a { -webkit-backdrop-filter: none;\n  backdrop-filter: none; }",
    ),
    [],
  );
  assert.deepEqual(offenders(".a { backdrop-filter: none; }"), []);
});
