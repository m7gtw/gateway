import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

// Light is the theme of a visitor who never chose one, in the console
// and on the documentation site. The rule lives in three places that must
// agree: themeMode.ts, the console page's own HTML and the site's inline
// script. A stored choice wins; "auto" follows the system; the empty string
// the site used to write on every visit is not a choice.
const cases = [
  // stored, system is light, theme in effect
  [null, false, "light"],
  [null, true, "light"],
  ["", false, "light"],
  ["nonsense", false, "light"],
  ["light", false, "light"],
  ["dark", true, "dark"],
  ["auto", false, "dark"],
  ["auto", true, "light"],
];

const browser = (stored, systemLight, blocked = false) => ({
  localStorage: {
    getItem: () => {
      if (blocked) throw new Error("storage is blocked");
      return stored;
    },
  },
  matchMedia: () => ({ matches: systemLight }),
});

test("the console resolves the stored value with light as the default", async () => {
  const { storedTheme, resolveTheme, defaultTheme } = await import(
    "../src/themeMode.ts"
  );
  assert.equal(defaultTheme, "light");
  try {
    for (const [stored, systemLight, theme] of cases) {
      globalThis.window = browser(stored, systemLight);
      assert.equal(
        resolveTheme(storedTheme()),
        theme,
        JSON.stringify([stored, systemLight]),
      );
    }
    globalThis.window = browser("dark", false, true);
    assert.equal(resolveTheme(storedTheme()), "light");
  } finally {
    delete globalThis.window;
  }
});

test("the console page is light before its script runs", () => {
  const html = readFileSync(new URL("../index.html", import.meta.url), "utf8");
  assert.match(html, /<html lang="en" data-theme="light">/);
  // The light page background (design-tokens.py keeps it current).
  assert.match(html, /<meta name="theme-color" content="#e3ecf1"\/>/);
});
