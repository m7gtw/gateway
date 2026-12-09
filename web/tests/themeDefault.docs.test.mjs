import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

// The documentation site's half of the rule below (themeDefault.test.mjs has
// the console's). The site's source stays in the private repository, so this
// file is not exported (*.docs.test.mjs) and the private gate runs it.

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

test("the documentation site applies the same rule before its first paint", () => {
  const source = readFileSync(
    new URL(
      "../../docs-site/src/components/ThemeProvider.astro",
      import.meta.url,
    ),
    "utf8",
  );
  const script = source.match(/<script is:inline>([\s\S]*?)<\/script>/)?.[1];
  assert.ok(script, "inline script not found");
  const run = (stored, systemLight, blocked) => {
    const window = browser(stored, systemLight, blocked);
    const document = { documentElement: { dataset: {} } };
    vm.runInNewContext(script, {
      window,
      document,
      localStorage: window.localStorage,
    });
    return {
      theme: document.documentElement.dataset.theme,
      choice: window.StarlightThemeProvider.choice(),
    };
  };
  for (const [stored, systemLight, theme] of cases)
    assert.equal(
      run(stored, systemLight).theme,
      theme,
      JSON.stringify([stored, systemLight]),
    );
  assert.deepEqual(run("dark", false, true), {
    theme: "light",
    choice: "light",
  });
  assert.equal(run(null, false).choice, "light");
  assert.equal(run("auto", false).choice, "auto");
});

// Starlight writes dark on <html> and corrects it with a script; the
// site's middleware sets the default in the built page for a reader without
// JavaScript.
test("the documentation site's built pages carry the default without a script", () => {
  const source = readFileSync(
    new URL("../../docs-site/src/middleware.ts", import.meta.url),
    "utf8",
  );
  const [, framework] = source.match(/const framework = '([^']+)';/) ?? [];
  const [, fallback] = source.match(/const fallback = '([^']+)';/) ?? [];
  assert.equal(framework, 'data-theme="dark"');
  assert.equal(fallback, 'data-theme="light"');
});
