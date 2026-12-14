import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { everything, routeFixtures } from "./layout-probe.mjs";

// Controls that were smaller than the rest of the console, or not the
// console's own, on the rail page that shows them at 1440 px: each control a
// reader presses or types in is at least the 44 px tap target high
// (--size-tap-target), a select keeps its arrow, a search its readable text
// and a checkbox its label's line. Before, the flag actions of Settings were
// 28 px, the Evals sections 31, the API reference groups 37, the Agent runs
// filters 34 and the Skill registry search 40; the Model catalog's selects
// had no arrow and its search an 11 px placeholder; the Customer portal's
// checkboxes sat above their labels; Budget & TPM had tabs of its own. Then
// the icon buttons of Logs, Traces and Agent runs were 35 px, the Reload
// buttons of Settings & sources 36, the row buttons of Usage 30, the fields
// of the forms no filter rule reaches 40 to 43 (the base field was 40), the
// folding heads of Logs, Model catalog and Settings 17 to 38, the open
// buttons of a request log row 20 and the Playground's actions 38. Inline
// text links (a quiet underlined action in a sentence or a row) are not in
// this list.

test.use({ actionTimeout: 10_000 });

// Every field a reader types in or picks from, not a checkbox, a radio, a
// slider, a colour or a file (those have their own size).
const fields =
  ".content :is(select, textarea, input:not([type='checkbox'], [type='radio'], [type='hidden'], [type='range'], [type='color'], [type='file']))";

// [rail page, the controls, what they are]
const targets = [
  [
    "Settings & sources",
    ".settings-panel .feature-actions button",
    "flag actions",
  ],
  ["Evals", ".evals-tabs button", "sections"],
  ["API reference", ".endpoint-tabs button", "groups"],
  [
    "Agent runs",
    ".agent-runs-filters input, .agent-runs-filters select",
    "filters",
  ],
  ["Skill registry", ".skill-toolbar input", "search fields"],
  ["Budget & TPM", ".budget-workspace [role='tab']", "tabs"],
  [
    "Customer portal",
    ".usage-tags-page label:has(> input[type='checkbox'])",
    "checkbox lines",
  ],
  ["Logs", ".content .icon-button", "icon buttons"],
  ["Logs", ".request-log-columns summary", "column chooser"],
  ["Logs", ".row-open", "row open buttons"],
  ["Traces", ".content .icon-button", "icon buttons"],
  ["Traces", fields, "fields"],
  ["Agent runs", ".content .icon-button", "icon buttons"],
  ["Agent usage", fields, "fields"],
  ["Settings & sources", ".insight-heading .identity-button", "Reload buttons"],
  ["Settings & sources", "summary.panel-head", "folding heads"],
  ["Settings & sources", fields, "fields"],
  ["Usage", ".analysis-table .identity-button", "row buttons"],
  ["Usage", fields, "fields"],
  ["Model catalog", ".content summary", "folding heads"],
  ["Model catalog", fields, "fields"],
  ["Playground", ".playground-composer-actions button", "actions"],
  ["Playground", fields, "fields"],
  ["Console users", fields, "fields"],
  ["Customer portal", fields, "fields"],
  ["Data governance", fields, "fields"],
  ["Team MCP", fields, "fields"],
  ["MCP registry", fields, "fields"],
];

// Runs in the page: the controls under 44 px high, by label and height.
function under(selector) {
  return [...document.querySelectorAll(selector)]
    .filter((el) => el.getClientRects().length && el.checkVisibility())
    .map((el) => ({
      name: (
        el.getAttribute("aria-label") ||
        el.textContent ||
        el.placeholder ||
        ""
      )
        .trim()
        .slice(0, 30),
      height: Math.round(el.getBoundingClientRect().height * 10) / 10,
    }));
}

test("controls the console had made smaller than the rest are 44 px targets", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ width: 1440, height: 1000 });
  await routeFixtures(page, fixtures, { config: everything(fixtures) });
  await page.goto("/ui/");
  await expect(page.locator(".content h1").first()).toBeVisible();
  const rail = page.locator(".sidebar nav");
  const small = {};
  for (const [label, selector, what] of targets) {
    const entry = rail.getByRole("button", { name: label, exact: true });
    await entry.click();
    await expect(entry).toHaveAttribute("aria-current", "page");
    await page.waitForLoadState("networkidle");
    await expect(page.locator(selector).first()).toBeVisible();
    const found = await page.evaluate(under, selector);
    expect(found.length, `${label}: ${what}`).toBeGreaterThan(0);
    const low = found.filter((c) => c.height < 44);
    if (low.length) small[`${label}: ${what}`] = low;
  }
  expect(small).toEqual({});
});

test("the Model catalog's filters are the console's select and search field", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await routeFixtures(page, fixtures, { config: everything(fixtures) });
  await page.goto("/ui/");
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  const bar = page.locator(".external-catalog .filter-bar");
  await expect(bar.locator("select").first()).toBeVisible();
  const look = await bar.evaluate((el) => ({
    // A select drawn with no arrow reads as a text field.
    flat: [...el.querySelectorAll("select")]
      .filter((s) => getComputedStyle(s).appearance === "none")
      .map((s) => s.getAttribute("aria-label")),
    search: (() => {
      const input = el.querySelector("input");
      const s = getComputedStyle(input);
      return {
        size: parseFloat(s.fontSize),
        height: input.getBoundingClientRect().height,
      };
    })(),
  }));
  expect(look.flat).toEqual([]);
  expect(look.search.size).toBeGreaterThanOrEqual(14);
  expect(look.search.height).toBeGreaterThanOrEqual(44);
});

test("a checkbox of the Customer portal sits on its label's line", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await routeFixtures(page, fixtures, { config: everything(fixtures) });
  await page.goto("/ui/");
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Customer portal", exact: true })
    .click();
  const labels = page.locator(
    ".usage-tags-page label:has(> input[type='checkbox'])",
  );
  await expect(labels.first()).toBeVisible();
  const off = await labels.evaluateAll((all) =>
    all
      .filter((label) => label.checkVisibility())
      .map((label) => {
        const box = label.querySelector("input").getBoundingClientRect();
        const text = [...label.childNodes].find(
          (n) => n.nodeType === 3 && n.textContent.trim(),
        );
        const range = document.createRange();
        range.selectNodeContents(text);
        const line = range.getBoundingClientRect();
        return {
          name: text.textContent.trim(),
          // Centre to centre, and the box left of its text.
          apart: Math.abs(
            box.top + box.height / 2 - (line.top + line.height / 2),
          ),
          before: box.right <= line.left,
        };
      })
      .filter((c) => c.apart > 3 || !c.before),
  );
  expect(off).toEqual([]);
});

// Traces and Agent runs had no page heading: the explorer's scope strip was
// the first thing on the page. They take the standard heading (eyebrow,
// title, description) in its compact form, so the explorer's controls stay
// in the first screen.
for (const [label, title] of [
  ["Traces", "Traces"],
  ["Agent runs", "Agent runs"],
])
  test(`${label} has the standard page heading, compact`, async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 1000 });
    await routeFixtures(page, fixtures, { config: everything(fixtures) });
    await page.goto("/ui/");
    await page
      .locator(".sidebar nav")
      .getByRole("button", { name: label, exact: true })
      .click();
    const heading = page.locator(".content .page-heading");
    await expect(heading.locator("h1")).toHaveText(title);
    await expect(heading.locator(".eyebrow")).toHaveText(/^OBSERVABILITY \//);
    await expect(heading.locator("p")).not.toBeEmpty();
    const room = await page.evaluate(() => {
      const box = document
        .querySelector(".content .page-heading")
        .getBoundingClientRect();
      const next = document
        .querySelector(".content .traces-head")
        .getBoundingClientRect();
      return { height: box.height, before: box.bottom <= next.top };
    });
    // The heading comes first, and is no taller than the eyebrow, a title
    // and two lines of description.
    expect(room.before).toBe(true);
    expect(room.height).toBeLessThanOrEqual(120);
  });

// The span store and OTLP ingest settings sat inside the Results panel,
// between its heading and the table. They are panels of their own after the
// list.
test("the request log's settings panels are outside the results", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await routeFixtures(page, fixtures, { config: everything(fixtures) });
  await page.goto("/ui/#/logs");
  await expect(page.locator(".content h1")).toHaveText("Request logs");
  const settings = page.locator(".span-store-panel");
  await expect(settings).toHaveCount(2);
  await expect(page.locator(".activity-panel .span-store-panel")).toHaveCount(
    0,
  );
  // Each panel by its heading, kept when it comes after the results.
  const after = await page.evaluate(() => {
    const results = document.querySelector(".activity-panel");
    return [...document.querySelectorAll(".span-store-panel")]
      .filter(
        (panel) =>
          results.compareDocumentPosition(panel) &
          Node.DOCUMENT_POSITION_FOLLOWING,
      )
      .map((panel) => panel.querySelector("h3").textContent);
  });
  expect(after).toEqual(["Span store", "OTLP ingest"]);
});

// "Send a test message to" sat on its field's line, touching it. It is
// labelled like the form's other fields: the label over the field with the
// form's gap.
test("the invitation test address is labelled like the form's fields", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await routeFixtures(page, fixtures, { config: everything(fixtures) });
  await page.goto("/ui/");
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Console users", exact: true })
    .click();
  const field = page.getByLabel("Send a test message to");
  await expect(field).toBeVisible();
  const place = await field.evaluate((input) => {
    const label = input.closest("label");
    const text = [...label.childNodes].find(
      (n) => n.nodeType === 3 && n.textContent.trim(),
    );
    const range = document.createRange();
    range.selectNodeContents(text);
    const line = range.getBoundingClientRect();
    const box = input.getBoundingClientRect();
    // The form's other fields, for the gap they keep.
    const other = document.querySelector(".identity-grid label input");
    const otherLabel = other.closest("label");
    return {
      gap: Math.round(box.top - line.bottom),
      otherGap: parseFloat(getComputedStyle(otherLabel).rowGap),
      left: Math.round(box.left - line.left),
    };
  });
  // Over the field, left-aligned with it, the form's gap apart (the line
  // box adds a pixel or two of its own).
  expect(place.left).toBe(0);
  expect(place.gap).toBeGreaterThanOrEqual(place.otherGap - 1);
  expect(place.gap).toBeLessThanOrEqual(place.otherGap + 4);
});
