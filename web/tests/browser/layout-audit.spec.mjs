import fs from "node:fs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { busy } from "./layout-audit-fixtures.mjs";
import {
  auditLayout,
  auditViewports,
  eachTab,
  picture,
  routeFixtures,
} from "./layout-probe.mjs";

// The console layout audit. Three parts keep a broken layout out of the
// console and out of anything recorded from it:
//
// 1. layout-themes.spec.mjs walks every rail page and tab in its error or
//    empty state and in its loading state;
// 2. audited.mjs ends every passing test with the audit of the screen it
//    left open when LAYOUT_AUDIT=on (a survey of the specs' own states);
// 3. this spec walks the main screens full of data, with long names and many
//    rows, proves each detector of the audit fires on a planted defect, and
//    keeps every spec on the audited `test`.

// A step that cannot be taken fails at once, not at the end of the walk.
test.use({ actionTimeout: 10_000 });

const theme = (page, choice) =>
  page.addInitScript(
    (value) => window.localStorage.setItem("starlight-theme", value),
    choice,
  );

// The screens the shared fixtures fill, each with a piece of the long data it
// must show. A screen whose data lives in its own spec is audited there, by
// audited.mjs, in the states that spec builds.
const screens = [
  ["analytics", "Usage", "chat-alias-with-a-very-long"],
  ["logs", "Request logs", "a-provider-connection-with-a-long-name"],
  ["audit", "Admin audit", "provider.credential.rotation.confirm"],
  ["keys", "Virtual keys", "Latin America"],
  ["models", "Model catalog", "chat-alias-with-a-very-long"],
  ["providers", "Providers", "a-provider-connection-with-a-long-name"],
  ["rate_policies", "Rate policies", "a-rate-policy-with-a-long-name"],
  ["mcp", "MCP registry", "Latin America"],
  ["access", "API reference", "Endpoint directory"],
  ["teams", "Teams", "developer experience"],
  ["workloads", "Workloads", "Latin America"],
  ["users", "Console users", "Albuquerque"],
  ["configuration", "Settings & sources"],
];

for (const choice of ["dark", "light"])
  for (const { width, height } of [
    ...auditViewports,
    { width: 1024, height: 800 },
  ])
    test(`the main screens full of data hold their layout and contrast, ${choice} at ${width}px`, async ({
      page,
    }, testInfo) => {
      test.setTimeout(300_000);
      await page.setViewportSize({ width, height });
      await theme(page, choice);
      const data = busy();
      Object.assign(data.config.features, {
        model_rankings: true,
        model_registry: true,
        model_registry_management: true,
      });
      if (!data.config.permissions.includes("catalog:read"))
        data.config.permissions.push("catalog:read");
      await routeFixtures(page, data);
      const findings = {};
      const audit = async (name) => {
        await expect(page.getByText(/This page failed to render/)).toHaveCount(
          0,
        );
        const found = await auditLayout(page);
        if (!found.length) return;
        findings[name] = found;
        await picture(page, testInfo, name);
      };
      for (const [hash, name, marker] of screens) {
        await page.goto(`/ui/#/${hash}`);
        await expect(page.locator(".content h1").first()).toBeVisible();
        await page.waitForLoadState("networkidle");
        // The screen really is full: a refused or rejected answer would
        // leave an empty page that passes any audit.
        // (Long names carry invisible break points, so only letters and
        // digits are compared.)
        const plain = (text) => text.replace(/[^a-z0-9]/gi, "");
        if (marker)
          await expect
            .poll(async () =>
              plain(await page.locator(".content").textContent()),
            )
            .toContain(plain(marker));
        if (hash === "models") {
          await expect(
            page.getByRole("table", { name: "Configured routes" }),
          ).toBeVisible();
          for (const title of [
            "Capability rankings",
            "Public model research",
            "Public registry source policy",
          ]) {
            const summary = page
              .locator("details.catalog-fold > summary")
              .filter({ hasText: title });
            await expect(summary).toBeVisible();
            await expect(summary.locator("..")).toHaveJSProperty("open", false);
          }
        }
        await audit(name);
        await eachTab(
          page,
          (trail) => audit(`${name} / ${trail}`),
          () => page.waitForLoadState("networkidle"),
        );
      }
      // The sub-views that open over a full list: the Manage menu of the
      // last of sixty key rows, the request drawer of a long request, the
      // navigation drawer of the phone.
      await page.goto("/ui/#/keys");
      const rows = page.locator(".identity-list .identity-row");
      await expect(rows).toHaveCount(data.keys.length);
      await rows
        .last()
        .getByRole("button", { name: /^Manage / })
        .click();
      await expect(page.getByRole("group", { name: /^Manage / })).toBeVisible();
      await audit("Virtual keys / Manage menu of the last row");
      await page.keyboard.press("Escape");
      await page.goto("/ui/#/logs");
      await expect(page.locator(".content h1")).toHaveAccessibleName(
        "Request logs",
      );
      await page.locator("tbody tr").first().click();
      await expect(page.locator(".drawer")).toBeVisible();
      await audit("Request logs / request drawer");
      await page.keyboard.press("Escape");
      await expect(page.locator(".drawer")).toBeHidden();
      if (width < 851) {
        await page.goto("/ui/#/keys");
        await page.getByRole("button", { name: "Open navigation" }).click();
        await expect(page.locator(".sidebar")).toHaveClass(/open/);
        await audit("navigation drawer");
      }
      expect(findings).toEqual({});
    });

// Each detector fires on a defect planted for it, and reads clean without
// it: an audit that cannot fail proves nothing. The rules go in through the
// stylesheet the page already trusts, because the console's content security
// policy refuses an added style element.
const planted = [
  ["scroll", ".content .page-heading { min-width: 3000px !important }"],
  [
    "clipped",
    ".content h1 { width: 60px; overflow: hidden; white-space: nowrap }",
  ],
  [
    "cut",
    ".page-heading { width: 90px; overflow: hidden; white-space: nowrap }",
  ],
  [
    "spill",
    ".page-heading h1 { display: block; width: 20px; white-space: nowrap; overflow: visible }",
  ],
  // Drawn over what is above it: in the flow, as a positioned box with no
  // z-index, and over one end of a line only.
  ["covered", ".identity-list { margin-top: -90px }"],
  [
    "covered",
    ".identity-list { position: absolute; top: 150px; left: 252px; width: 900px }",
  ],
  ["covered", ".identity-list { margin-top: -210px; margin-left: 520px }"],
  ["outside", ".list-toolbar { transform: translateX(-1300px) }"],
  ["contrast", ".content h1 { color: rgb(40, 52, 64) }"],
  // Faded by an opacity, its own or of a box around it.
  ["contrast", ".content h1 { opacity: 0.2 }"],
  ["contrast", ".page-heading { opacity: 0.2 }"],
];
// The same for a layer over the page, on a phone: a drawer wider than the
// window, and one that scrolls sideways inside.
const plantedInDrawer = [
  [
    "outside",
    ".drawer { width: 640px !important; min-width: 640px !important; max-width: none !important }",
  ],
  ["scroll", ".drawer > * { min-width: 700px !important }"],
];

async function fires(page, cases) {
  expect(await auditLayout(page)).toEqual([]);
  for (const [kind, rule] of cases) {
    await page.evaluate((text) => {
      const sheet = [...document.styleSheets].at(-1);
      sheet.insertRule(text, sheet.cssRules.length);
    }, rule);
    const found = await auditLayout(page);
    expect(
      found.some((finding) => finding.startsWith(kind + ": ")),
      `${kind} on ${rule}: ${JSON.stringify(found)}`,
    ).toBe(true);
    await page.evaluate(() => {
      const sheet = [...document.styleSheets].at(-1);
      sheet.deleteRule(sheet.cssRules.length - 1);
    });
    expect(await auditLayout(page)).toEqual([]);
  }
}

test("each detector of the layout audit fires on a planted defect", async ({
  page,
}) => {
  await page.setViewportSize(auditViewports[0]);
  await theme(page, "dark");
  await routeFixtures(page, fixtures);
  await page.goto("/ui/#/keys");
  await expect(page.locator(".identity-list .identity-row")).toHaveCount(
    fixtures.keys.length,
  );
  await page.waitForLoadState("networkidle");
  await fires(page, planted);
  await page.evaluate(() => {
    const records = document.querySelector(".content [data-records]");
    const panel = document.createElement("details");
    panel.className = "feature-group";
    panel.id = "layout-before-records";
    const summary = panel.appendChild(document.createElement("summary"));
    summary.textContent = "Secondary panel";
    records.before(panel);
  });
  expect(await auditLayout(page)).toEqual([
    expect.stringMatching(/^recordsOrder: .*Secondary panel.*precedes/),
  ]);
  await page.evaluate(() => {
    document.querySelector("#layout-before-records").remove();
  });
  expect(await auditLayout(page)).toEqual([]);
  // Text faded to nothing by a box around it (an action shown on hover, a
  // panel on its way out) is not there for a reader, and is no finding.
  await page.evaluate(() => {
    const sheet = [...document.styleSheets].at(-1);
    sheet.insertRule(".page-heading { opacity: 0 }", sheet.cssRules.length);
  });
  expect(await auditLayout(page)).toEqual([]);
  await page.evaluate(() => {
    const sheet = [...document.styleSheets].at(-1);
    sheet.deleteRule(sheet.cssRules.length - 1);
  });
  await page.evaluate(() => {
    const fixture = document.createElement("section");
    fixture.id = "layout-row-fixture";
    const controls = fixture.appendChild(document.createElement("div"));
    controls.className = "layout-control-row";
    for (const label of ["First action", "Second action", "About actions"]) {
      const button = controls.appendChild(document.createElement("button"));
      button.className =
        label === "About actions" ? "help-tip-button" : "identity-button";
      button.setAttribute("aria-label", label);
      button.textContent = label === "About actions" ? "?" : label;
    }
    const panels = fixture.appendChild(document.createElement("div"));
    panels.className = "layout-panel-row";
    for (const label of ["First panel", "Second panel"]) {
      const panel = panels.appendChild(document.createElement("section"));
      panel.className = "panel";
      panel.textContent = label;
    }
    document.querySelector(".content").append(fixture);
    const sheet = [...document.styleSheets].at(-1);
    for (const rule of [
      "#layout-row-fixture .layout-control-row { display: flex; align-items: center; gap: 1rem }",
      "#layout-row-fixture .layout-panel-row { display: grid; grid-template-columns: 1fr 1fr; grid-auto-rows: 12rem; gap: 1rem }",
      "#layout-row-fixture .panel { min-height: 8rem }",
    ])
      sheet.insertRule(rule, sheet.cssRules.length);
  });
  await fires(page, [
    [
      "controlHeight",
      "#layout-row-fixture .identity-button:first-child { height: 3rem; min-height: 3rem }",
    ],
    [
      "helpAlignment",
      "#layout-row-fixture .help-tip-button { transform: translateY(0.375rem) }",
    ],
    [
      "panelAlignment",
      "#layout-row-fixture .panel:last-child { align-self: start; height: 8rem }",
    ],
  ]);
  await page.evaluate(() => {
    document.querySelector("#layout-row-fixture").remove();
    const sheet = [...document.styleSheets].at(-1);
    for (let i = 0; i < 3; i++) sheet.deleteRule(sheet.cssRules.length - 1);
  });
});

test("a proposal link opens the fold below the records", async ({ page }) => {
  const id = "askp_" + "1".repeat(32);
  const config = structuredClone(fixtures.config);
  config.features.management_mcp = true;
  config.admin_user_id = "layout-reviewer";
  await routeFixtures(page, fixtures, { config });
  await page.route("**/api/v1/admin/management-mcp/proposals", (route) =>
    route.fulfill({
      json: {
        data: [
          {
            id,
            action: "provider.update",
            method: "PUT",
            path: "/api/v1/admin/providers/example",
            card: {
              title: "Review the example provider",
              target: "example",
              changes: [],
            },
            state: "pending",
            expires_at: "2099-12-01T00:00:00Z",
          },
        ],
      },
    }),
  );
  const fold = page.locator('details[aria-label="Pending agent changes"]');
  await page.goto("/ui/#/keys");
  await expect(page.locator(".content [data-records]")).toBeVisible();
  await expect(fold).toHaveJSProperty("open", false);
  expect(
    (await auditLayout(page)).filter((item) =>
      item.startsWith("recordsOrder:"),
    ),
  ).toEqual([]);

  // Reloading the direct link exercises the session bootstrap and the
  // proposal fetch as well as opening the fold.
  await page.goto(`/ui/#proposal=${id}`);
  await page.reload();
  await expect(fold).toHaveJSProperty("open", true);
  await expect(
    fold.getByRole("group", {
      name: "Proposed change: Review the example provider",
    }),
  ).toBeVisible();
  await expect(page).toHaveURL(new RegExp(`#proposal=${id}$`));
});

test("the detectors fire on a layer over the page", async ({ page }) => {
  await page.setViewportSize(auditViewports[2]);
  await theme(page, "dark");
  await routeFixtures(page, fixtures);
  await page.goto("/ui/#/logs");
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Request logs",
  );
  await page.locator("tbody tr").first().click();
  await expect(page.locator(".drawer")).toBeVisible();
  await fires(page, plantedInDrawer);
});

// A spec that takes `test` from Playwright itself would leave its screens out
// of the audit without anyone noticing: only audited.mjs may, whatever the
// quotes, the form of the statement or the folder.
test("every spec of the suite uses the audited test", () => {
  const root = new URL("./", import.meta.url);
  const files = fs
    .readdirSync(root, { recursive: true })
    .map(String)
    .filter((name) => /\.(mjs|js|ts)$/.test(name) && name !== "audited.mjs");
  expect(files.length).toBeGreaterThan(200);
  const strays = files.filter((name) =>
    /(import|export)\s*\{[^}]*\btest\b[^}]*\}\s*from\s*["']@playwright\/test["']|import\s*\*\s*as\s+\w+\s+from\s*["']@playwright\/test["']/.test(
      fs.readFileSync(new URL(name, root), "utf8"),
    ),
  );
  expect(strays).toEqual([]);
});
