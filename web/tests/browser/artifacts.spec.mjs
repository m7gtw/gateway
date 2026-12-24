import { controlHeight } from "./fixtures.mjs";
import { readFileSync } from "node:fs";
import { test, expect, auditNow } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The artifact viewer (artifacts), exactly as the gateway serves it: the
// headers and body of /artifacts/view/{id} for a probe page that tries every
// way out, kept in artifact-viewer.fixture.json by a Go test that fails when
// the viewer changes (ee/artifacts TestViewerFixtureIsCurrent).
const viewer = JSON.parse(
  readFileSync(new URL("./artifact-viewer.fixture.json", import.meta.url)),
);
const id = "art_0123456789abcdef01234567";

test("an artifact runs sandboxed: no network, cookie, storage, parent, popup, top navigation, form or nested frame", async ({
  page,
  context,
  baseURL,
}) => {
  const origin = new URL(baseURL).origin;
  const at = `${origin}/artifacts/view/${id}`;
  await context.addCookies([
    { name: "gateway_admin", value: "probe-session", url: origin },
  ]);
  const requests = [];
  page.on("request", (r) => requests.push(r.url()));
  const popups = [];
  page.on("popup", (p) => popups.push(p.url()));
  await page.route(`${origin}/**`, (route) =>
    route.request().url() === at
      ? route.fulfill({
          status: viewer.status,
          headers: viewer.headers,
          body: viewer.body,
        })
      : route.fulfill({ status: 200, body: "reached" }),
  );
  const response = await page.goto(at);
  const headers = response.headers();
  expect(headers["content-security-policy"]).toBe(
    "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; media-src data: blob:; base-uri 'none'; form-action 'none'; frame-src 'none'; frame-ancestors 'none'; sandbox allow-scripts",
  );
  expect(headers["x-frame-options"]).toBe("DENY");
  expect(headers["referrer-policy"]).toBe("no-referrer");
  expect(viewer.body.toLowerCase()).not.toContain("<script");
  // The probe is the frame two levels down: shell, outer frame, page.
  const probe = () =>
    page
      .frames()
      .find((f) => f.parentFrame()?.parentFrame() === page.mainFrame());
  await expect
    .poll(async () => {
      const frame = probe();
      if (!frame) return {};
      return JSON.parse(
        (await frame.locator("body").getAttribute("data-results")) || "{}",
      );
    })
    .toMatchObject({
      ran: true,
      cookie: "blocked",
      storage: "blocked",
      parent: "blocked",
      fetch: "blocked",
      open: "blocked",
      frame: "appended",
    });
  await expect(page.locator("header h1")).toHaveText("Sandbox probe");
  // Nothing left the frames: the shell is the only request, there is no
  // popup, and the window stayed on the viewer.
  expect(requests).toEqual([at]);
  expect(popups).toEqual([]);
  expect(page.url()).toBe(at);
  const nested = probe()?.childFrames() ?? [];
  for (const frame of nested) expect(frame.url()).not.toContain("/nested");
});

// The settings and objects the console is shown: an object store, with
// objects waiting for deletion in it and in a store it no longer configures.
const store = "a".repeat(32);
const other = "b".repeat(32);
const settingsBody = {
  version: 4,
  artifacts: {
    public_links: true,
    max_content_bytes: 3145728,
    max_title_chars: 200,
    max_per_user: 200,
    max_invites: 100,
    max_audience: "public",
    audience_caps: {
      organizations: { org_acme: "organization" },
      teams: { team_payments: "users" },
    },
    calls_per_minute: 60,
    public_views_per_minute: 60,
    max_concurrent_large_publishes: 4,
    max_large_publishes_per_key: 2,
  },
  override: null,
  sources: { public_links: "yaml", max_audience: "yaml" },
  storage: { location: "object_store", engine: "s3", store },
  objects: { pending: 1, failed: 1, orphaned: 1, other_store_pages: 2 },
  endpoint: "https://gateway.example.com/v1/mcp/servers/m7gtw/mcp",
};
const failedObject = {
  name: `pages/artifacts/${id}/${"c".repeat(64)}-0a1b2c3d4e5f`,
  store,
  size_bytes: 2048,
  reason: "delete",
  attempts: 2,
  last_error: "rejected_500",
  since: "2026-12-13T09:00:00Z",
  state: "failed",
};
const orphanObject = {
  ...failedObject,
  name: `pages/artifacts/${id}/${"d".repeat(64)}-5f4e3d2c1b0a`,
  store: other,
  size_bytes: null,
  attempts: 0,
  last_error: "",
  state: "orphaned",
};

// Every control of the Artifacts page, its dialog and an open row menu is
// at least the tap target, 44 px high and 44 px wide (a link: 44 px high),
// and none is left without a name.
async function targetsAreTouchSized(page) {
  const minimum = await controlHeight(page);
  const small = await page.evaluate((minimum) => {
    const out = [];
    const roots = [
      document.querySelector('section[aria-label="Artifacts"]'),
      document.querySelector("dialog[open]"),
    ].filter(Boolean);
    for (const root of roots)
      for (const el of root.querySelectorAll(
        "button, a, input, select, textarea, [role=tab]",
      )) {
        // A checkbox's target is its label's row.
        const target = el.type === "checkbox" ? el.closest("label") : el;
        const box = target.getBoundingClientRect();
        if (!box.width && !box.height) continue;
        if (el.closest("fieldset:disabled")) continue;
        const wide = el.tagName === "A" || box.width >= minimum;
        if (box.height < minimum || !wide)
          out.push(
            `${el.tagName.toLowerCase()} "${(el.getAttribute("aria-label") || el.textContent || "").trim().slice(0, 30)}" ${Math.round(box.width)}x${Math.round(box.height)}`,
          );
        const named =
          el.labels?.length ||
          el.getAttribute("aria-label") ||
          el.getAttribute("aria-labelledby") ||
          (el.textContent || "").trim();
        if (!named) out.push(`${el.tagName.toLowerCase()} without a name`);
      }
    return out;
  }, minimum);
  expect(small, small.join("; ")).toEqual([]);
}

// The page's frame holds at every width: nothing is wider than the
// window, no two panels of the page overlap, no text runs out of its box
// over another element, and on a wide screen the rail stays as tall as the
// window however far the page is scrolled.
async function frameHolds(page) {
  const found = await page.evaluate(async () => {
    const out = [];
    const root = document.documentElement;
    if (root.scrollWidth > window.innerWidth + 1)
      out.push(
        `the page is ${root.scrollWidth - window.innerWidth}px wider than the window`,
      );
    const section = document.querySelector('section[aria-label="Artifacts"]');
    const panels = [
      ...section.querySelectorAll(".panel, .list-toolbar, .page-tabs"),
    ]
      .map((el) => [el, el.getBoundingClientRect()])
      .filter(([, b]) => b.width && b.height);
    for (let i = 0; i < panels.length; i++)
      for (let j = i + 1; j < panels.length; j++) {
        const [a, x] = panels[i];
        const [b, y] = panels[j];
        if (a.contains(b) || b.contains(a)) continue;
        if (
          x.left < y.right - 1 &&
          y.left < x.right - 1 &&
          x.top < y.bottom - 1 &&
          y.top < x.bottom - 1
        )
          out.push(`${a.className} overlaps ${b.className}`);
      }
    const sectionBox = section.getBoundingClientRect();
    for (const el of section.querySelectorAll("*")) {
      const b = el.getBoundingClientRect();
      if (b.width && b.right > sectionBox.right + 1)
        out.push(
          `${el.tagName.toLowerCase()}.${el.className} runs ${Math.round(b.right - sectionBox.right)}px past the page`,
        );
    }
    const rail = document.querySelector(".sidebar");
    if (
      rail &&
      getComputedStyle(rail).display !== "none" &&
      window.innerWidth > 850
    ) {
      // On a wide screen the content column scrolls, not the document
      // (console-shell.spec.mjs holds that for every page).
      const column = document.querySelector(".main > .page-scroll");
      column.scrollTop = column.scrollHeight;
      await new Promise((r) =>
        requestAnimationFrame(() => requestAnimationFrame(r)),
      );
      const b = rail.getBoundingClientRect();
      if (b.top < 0 || b.bottom < window.innerHeight - 40)
        out.push(
          `the rail spans ${Math.round(b.top)} to ${Math.round(b.bottom)} of a ${window.innerHeight}px window`,
        );
      if (root.scrollHeight !== window.innerHeight)
        out.push(
          `the document is ${root.scrollHeight}px tall in a ${window.innerHeight}px window`,
        );
      column.scrollTop = 0;
    }
    return out;
  });
  expect(found, found.join("; ")).toEqual([]);
}

// Each width and theme of the audit, with the checks above.
async function everyWidth(page, check) {
  for (const width of [1440, 1280, 1024, 390])
    for (const theme of ["light", "dark"]) {
      await page.setViewportSize({ width, height: width > 500 ? 1000 : 844 });
      await page.evaluate((t) => {
        document.documentElement.dataset.theme = t;
      }, theme);
      await check();
    }
  await page.setViewportSize({ width: 1440, height: 1000 });
}

test("the console lists, shares and deletes artifacts, and opens them in their own tab", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.artifacts = true;
  config.permissions = [
    ...config.permissions,
    "artifacts:publish",
    "artifacts:share",
    "artifacts:manage",
  ];
  const page1 = {
    id,
    title: "Quarterly plan",
    format: "html",
    visibility: "private",
    owner_name: "ana@example.com",
    owner_user_id: "usr_1",
    updated_at: "2026-12-13T10:00:00Z",
    size_bytes: 120,
    invites: ["usr_2", "usr_3"],
    invitees: [
      { id: "usr_2", name: "bo@example.com" },
      { id: "usr_3", name: "carla.long.address@example.com" },
    ],
    over_cap: false,
    link: `/artifacts/view/${id}`,
  };
  const long = {
    ...page1,
    id: "art_" + "1".repeat(24),
    title:
      "Incident review 2026-12-11: elevated latency on the EU inference pool and the follow-up actions",
    visibility: "team",
    invites: [],
    invitees: [],
  };
  let items = [page1, long];
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const method = route.request().method();
    const path = url.pathname.replace("/api/v1/admin", "");
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/artifacts" && method === "GET")
      return route.fulfill({ json: { artifacts: items, view: "mine" } });
    if (path === "/artifacts/settings")
      return route.fulfill({ json: settingsBody });
    if (path === "/artifacts/objects" && method === "GET")
      return route.fulfill({
        json: {
          objects: [failedObject, orphanObject],
          store,
          other_stores: [{ store: other, pages: 2, objects: 1 }],
          next: null,
        },
      });
    if (path === "/artifacts/objects/adopt") {
      writes.push(JSON.parse(route.request().postData()));
      return route.fulfill({ json: { store: other, pages: 2, objects: 1 } });
    }
    if (path === "/artifacts/objects" && method === "DELETE") {
      writes.push(url.searchParams.get("name"));
      return route.fulfill({
        json: { name: failedObject.name, deleted: true },
      });
    }
    if (path === `/artifacts/${id}/sharing` && method === "PUT") {
      writes.push(JSON.parse(route.request().postData()));
      items = [{ ...page1, visibility: "team" }, long];
      return route.fulfill({ json: items[0] });
    }
    if (path === `/artifacts/${id}` && method === "DELETE") {
      writes.push("delete");
      items = [long];
      return route.fulfill({ json: { id, deleted: true } });
    }
    return route.fulfill({
      json:
        path === "/teams"
          ? { data: fixtures.teams }
          : { items: [], has_more: false, next_offset: 0 },
    });
  });
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await page.getByRole("button", { name: "Artifacts", exact: true }).click();
  const row = page.getByRole("row", { name: /Quarterly plan/ });
  await expect(row).toBeVisible();
  const link = row.getByRole("link", { name: "Quarterly plan" });
  await expect(link).toHaveAttribute("href", `/artifacts/view/${id}`);
  await expect(link).toHaveAttribute("target", "_blank");
  await expect(link).toHaveAttribute("rel", /noopener/);
  // A long title is cut to its column, with the whole title on hover.
  await expect(
    page.getByRole("link", { name: /Incident review/ }),
  ).toHaveAttribute("title", long.title);
  await expect(page.getByRole("table", { name: "Pages" })).toBeVisible();
  await expect(page.locator(".artifacts-page details[open]")).toHaveCount(0);
  await everyWidth(page, async () => {
    await targetsAreTouchSized(page);
    await frameHolds(page);
  });
  await auditNow(page);

  // The share dialog is a modal: focus moves in, Escape closes it and
  // focus returns to the row's Manage menu.
  const manage = row.getByRole("button", { name: "Manage Quarterly plan" });
  const share = async () => {
    await manage.click();
    await page
      .getByRole("group", { name: "Manage Quarterly plan" })
      .getByRole("button", { name: "Share" })
      .click();
  };
  await share();
  const dialog = page.getByRole("dialog", { name: /Share/ });
  await expect(dialog).toBeVisible();
  expect(
    await page.evaluate(() => !!document.activeElement?.closest("dialog")),
  ).toBe(true);
  const invite = dialog.getByRole("textbox", { name: "Invite people" });
  await expect(invite).toHaveValue("");
  await expect(
    dialog.getByRole("button", { name: "Remove bo@example.com" }),
  ).toBeVisible();
  await everyWidth(page, () => targetsAreTouchSized(page));
  await auditNow(page);
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(manage).toBeFocused();
  expect(writes).toEqual([]);

  await share();
  await dialog.getByLabel("Visibility").selectOption("team");
  await invite.fill("dan@example.com");
  await dialog.getByRole("button", { name: "Remove bo@example.com" }).click();
  await expect(
    dialog.getByRole("button", { name: "Keep bo@example.com" }),
  ).toBeVisible();
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Shared.")).toBeVisible();
  expect(writes[0]).toEqual({
    visibility: "team",
    add_users: ["dan@example.com"],
    remove_users: ["usr_2"],
  });
  await expect(manage).toBeFocused();

  // The settings have a tab of their own: each checkbox sits next to its
  // label, each setting's source shares its label's row, and each client
  // line is a code block with its Copy button.
  await page
    .getByText("Artifact policy and agent setup", { exact: true })
    .click();
  const settings = page.getByRole("form", { name: "Artifact settings" });
  await expect(settings).toBeVisible();
  const box = await settings.getByLabel("Public links").boundingBox();
  const text = await settings
    .locator(".artifacts-check span")
    .first()
    .boundingBox();
  expect(
    Math.abs(box.y + box.height / 2 - (text.y + text.height / 2)),
  ).toBeLessThan(4);
  expect(text.x - (box.x + box.width)).toBeLessThan(16);
  const label = await settings
    .locator(".artifacts-label")
    .first()
    .boundingBox();
  expect(label.height).toBeLessThan(40);
  await expect(
    page.getByText("claude mcp add --transport http m7gtw"),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Copy Claude Code" }),
  ).toBeVisible();
  await everyWidth(page, async () => {
    await targetsAreTouchSized(page);
    await frameHolds(page);
  });
  await auditNow(page);

  // The objects: one of the store configured now is deleted at once;
  // another store's is adopted once copied.
  await page.getByText("Stored objects", { exact: true }).click();
  const objects = page
    .locator("details")
    .filter({ has: page.locator("summary", { hasText: /^Stored objects$/ }) });
  await expect(objects.getByText("2 pages, 1 object")).toBeVisible();
  await expect(
    objects.getByRole("button", { name: `Delete object ${orphanObject.name}` }),
  ).toHaveCount(0);
  await everyWidth(page, async () => {
    await targetsAreTouchSized(page);
    await frameHolds(page);
  });
  await auditNow(page);
  await objects
    .getByRole("button", { name: `Manage ${failedObject.name}` })
    .click();
  await page
    .getByRole("button", { name: `Delete object ${failedObject.name}` })
    .click();
  await expect(objects.getByText("Object deleted.")).toBeVisible();
  expect(writes[1]).toBe(failedObject.name);
  page.once("dialog", (d) => d.accept());
  await objects
    .getByRole("button", { name: `Adopt store ${other.slice(0, 12)}` })
    .click();
  await expect(
    objects.getByText("Adopted 2 pages and 1 object."),
  ).toBeVisible();
  expect(writes[2]).toEqual({ store: other });

  page.once("dialog", (d) => d.accept());
  await page
    .getByRole("row", { name: /Quarterly plan/ })
    .getByRole("button", { name: "Manage Quarterly plan" })
    .click();
  await page
    .getByRole("group", { name: "Manage Quarterly plan" })
    .getByRole("button", { name: "Delete" })
    .click();
  await expect(page.getByRole("row", { name: /Quarterly plan/ })).toHaveCount(
    0,
  );
  expect(writes[3]).toBe("delete");
});
