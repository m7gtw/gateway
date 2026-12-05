// The suite's own `test`: every spec imports it from here instead of
// from Playwright, and so every test that passes ends with the layout audit
// of the screen it left open, at the audit's three widths and in both themes.
// The screens the specs build (drawers, dialogs, editors, builders, error and
// loading states, long names, full tables) are thereby the audit's screens,
// with no second set of fixtures to keep. Only the last screen of a test is
// audited by itself; a test audits an earlier one with `auditNow(page)`.
//
// LAYOUT_AUDIT=off skips it (a focused run while working on one spec).
// LAYOUT_AUDIT_DIR=<dir> records the findings and a screenshot of each there
// instead of failing the test: the survey before a round of fixes.
import fs from "node:fs";
import path from "node:path";
import { test as base } from "@playwright/test";
import { auditLayout, auditViewports } from "./layout-probe.mjs";

export * from "@playwright/test";

const off = process.env.LAYOUT_AUDIT === "off";
const recordDir = process.env.LAYOUT_AUDIT_DIR;
// Screens this worker has already audited: many tests end on the same one.
const audited = new Set();
// Findings this worker has already photographed.
const pictured = new Set();

// Runs in the page: the address, the shape of the document and the state a
// reader sees in it (what is open, chosen, checked, typed, and how large the
// content is), so the same screen in the same state is audited once.
function signature() {
  let hash = 0;
  const add = (text) => {
    for (let i = 0; i < text.length; i++)
      hash = (hash * 31 + text.charCodeAt(i)) | 0;
  };
  add(location.pathname + location.hash);
  const state = [
    "open",
    "hidden",
    "disabled",
    "aria-expanded",
    "aria-selected",
    "aria-pressed",
    "aria-current",
    "aria-hidden",
    "aria-invalid",
    "data-state",
    "style",
  ];
  for (const el of document.body.querySelectorAll("*")) {
    add(el.tagName);
    if (typeof el.className === "string") add(el.className);
    for (const name of state)
      if (el.hasAttribute(name)) add(name + "=" + el.getAttribute(name));
    if (el.checked) add("checked");
    if (typeof el.value === "string") add("value" + el.value.length);
  }
  add(String(document.body.textContent.length));
  add(
    document.documentElement.scrollWidth +
      "x" +
      document.documentElement.scrollHeight,
  );
  return hash;
}

// Applies a theme the way another tab would: the stored choice changes and
// the console follows it, charts and all.
function chooseTheme(theme) {
  try {
    window.localStorage.setItem("starlight-theme", theme);
  } catch {
    // Storage can be blocked; the attribute below still applies.
  }
  window.dispatchEvent(new StorageEvent("storage", { key: "starlight-theme" }));
  document.documentElement.dataset.theme = theme;
}

// Whether the console's layout is the one of the window's width: the phone
// layout shows the navigation button, the desktop one hides it. A page that
// is not the console's shell has nothing to compare.
function followsWindow() {
  const button = document.querySelector(".app-shell .mobile-menu");
  if (!button) return true;
  const phone = window.matchMedia("(max-width: 850px)").matches;
  return phone === (getComputedStyle(button).display !== "none");
}

// The audit of one screen at every width in both themes. Returns what failed,
// one entry per width and theme, or records it when a survey is running.
async function sweep(page, testInfo) {
  const failures = [];
  for (const theme of ["light", "dark"])
    for (const viewport of auditViewports) {
      await page.setViewportSize(viewport);
      await page.evaluate(chooseTheme, theme);
      const findings = await auditLayout(page);
      const where = `${theme} ${viewport.width}px`;
      if (!(await page.evaluate(followsWindow)))
        findings.push(
          "stale: the page kept the layout of another width; the audit did not measure what a reader sees",
        );
      if (!findings.length) continue;
      const fresh = findings.filter(
        (finding) => !pictured.has(where + finding),
      );
      for (const finding of fresh) pictured.add(where + finding);
      if (recordDir) {
        let shot = "";
        if (fresh.length) {
          const slug = path
            .basename(testInfo.file, ".spec.mjs")
            .concat("-", String(testInfo.line), "-", theme, "-")
            .concat(String(viewport.width));
          shot = path.join(recordDir, "shots", slug + ".png");
          await page.screenshot({ path: shot, fullPage: true });
        }
        fs.appendFileSync(
          path.join(recordDir, `findings-${testInfo.workerIndex}.jsonl`),
          JSON.stringify({
            spec: path.basename(testInfo.file),
            line: testInfo.line,
            title: testInfo.title,
            url: page.url(),
            theme,
            width: viewport.width,
            findings,
            shot,
          }) + "\n",
        );
      } else {
        await testInfo.attach(`layout ${where}`, {
          body: await page.screenshot({ fullPage: true }),
          contentType: "image/png",
        });
        failures.push(`${where}\n  ${findings.join("\n  ")}`);
      }
    }
  return failures;
}

const refusal = (failures, what) =>
  new Error(
    `${what} fails the layout audit (docs/frontend-quality.md):\n` +
      failures.join("\n"),
  );

// Audits the screen as it is now, in the middle of a test, and puts the
// window and the theme back: for a screen the test is about to leave or to
// break on purpose.
export async function auditNow(page) {
  if (off) return;
  const testInfo = base.info();
  const viewport = page.viewportSize();
  // The reader's stored choice, or none: the test goes on with what it had.
  const stored = await page.evaluate(() => {
    try {
      return window.localStorage.getItem("starlight-theme");
    } catch {
      return null;
    }
  });
  const failures = await sweep(page, testInfo);
  if (viewport) await page.setViewportSize(viewport);
  await page.evaluate((choice) => {
    try {
      if (choice === null) window.localStorage.removeItem("starlight-theme");
      else window.localStorage.setItem("starlight-theme", choice);
    } catch {
      // Storage can be blocked; the console then keeps its default.
    }
    window.dispatchEvent(
      new StorageEvent("storage", { key: "starlight-theme" }),
    );
  }, stored);
  if (failures.length) throw refusal(failures, "The screen");
}

// A test that ends on a defect it planted itself (the inverse control of its
// own detector) audits the screen first and then says so: its last screen is
// left out of the audit at the end.
export async function endsOnPlantedDefect(page) {
  await auditNow(page);
  base.info().annotations.push({
    type: "layout-audit-skip",
    description: "the test ends on a defect it planted",
  });
}

export const test = base.extend({
  layoutAudit: [
    async ({ page, baseURL }, use, testInfo) => {
      await use();
      if (off || testInfo.status !== "passed") return;
      if (testInfo.annotations.some((a) => a.type === "layout-audit-skip"))
        return;
      if (page.isClosed() || !baseURL || !page.url().startsWith(baseURL))
        return;
      const mark = await page.evaluate(signature);
      if (audited.has(mark)) return;
      audited.add(mark);
      const failures = await sweep(page, testInfo);
      if (failures.length)
        throw refusal(failures, "The screen this test left open");
    },
    // Six audits after the test, on a time budget of their own.
    { auto: true, timeout: 60_000 },
  ],
});
