import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Without the config's storageState: here the panels start collapsed, the
// way the user finds them on the first visit.
test.use({ storageState: { cookies: [], origins: [] } });

async function mock(page, config = structuredClone(fixtures.config)) {
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    requests.push({ path, query: Object.fromEntries(url.searchParams) });
    const json =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/logs"
              ? { items: [fixtures.event], has_more: false, next_offset: 0 }
              : path === "/audit"
                ? { items: [], has_more: false, next_offset: 0 }
                : path === "/keys"
                  ? { data: fixtures.keys }
                  : path === "/teams"
                    ? { data: fixtures.teams }
                    : {};
    await route.fulfill({ json });
  });
  return requests;
}

test("filter panels start collapsed, count applied filters and remember the choice", async ({
  page,
}) => {
  const requests = await mock(page);
  await page.goto("/ui/#/analytics");
  await expect(page.locator(".content h1")).toHaveAccessibleName("Usage");
  const toggle = page.getByRole("button", {
    name: "Show filters",
    exact: true,
  });
  await expect(toggle).toHaveAttribute("aria-expanded", "false");
  await expect(page.getByLabel("Time range", { exact: true })).toHaveValue(
    "24h",
  );
  await expect(page.getByLabel("Principal", { exact: true })).toBeHidden();
  // The results show up without opening the panel.
  await expect(
    page.getByRole("tablist", { name: "Analytics views" }),
  ).toBeVisible();

  await toggle.click();
  const hide = page.getByRole("button", { name: "Hide filters", exact: true });
  await expect(hide).toHaveAttribute("aria-expanded", "true");
  await page
    .getByLabel("Principal", { exact: true })
    .fill("workload-synthetic");
  await page
    .getByRole("button", { name: "Apply analytics filters", exact: true })
    .click();
  await expect
    .poll(
      () =>
        requests.filter((r) => r.path === "/analytics").at(-1)?.query.principal,
    )
    .toBe("workload-synthetic");
  await expect(hide.locator(".filter-count")).toHaveText("1");

  // Open stays open after reload; closed stays closed.
  await page.reload();
  await expect(
    page.getByRole("button", { name: "Hide filters", exact: true }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Hide filters", exact: true }).click();
  await page.reload();
  await expect(
    page.getByRole("button", { name: "Show filters", exact: true }),
  ).toBeVisible();
});

test("logs group requests, receipts and audit as tabs with their own links", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.durable_usage = true;
  config.features.audit_explorer = true;
  await mock(page, config);
  await page.goto("/ui/#/audit");
  // The link opens the right tab directly, with the Logs item active in the menu.
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Administrative audit",
  );
  await expect(
    page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Logs", exact: true }),
  ).toHaveAttribute("aria-current", "page");
  const tabs = page.getByRole("tablist", { name: "Logs views" });
  await expect(tabs.getByRole("tab")).toHaveText([
    "Requests",
    "Delivery receipts",
    "Admin audit",
  ]);
  await tabs.getByRole("tab", { name: "Requests", exact: true }).click();
  await expect(page).toHaveURL(/#\/logs$/);
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Request logs",
  );
  await expect(
    page.getByRole("button", { name: "Show filters", exact: true }),
  ).toBeVisible();
  // The browser's Back goes to the previous tab.
  await page.goBack();
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Administrative audit",
  );
});

test("gateway menu shows the client base URL and real destinations", async ({
  page,
}) => {
  // The documentation link follows the reported site root.
  await mock(page, {
    ...structuredClone(fixtures.config),
    docs_site_url: "https://docs.example.com/",
  });
  await page.goto("/ui/");
  const picker = page.locator(".workspace-picker");
  await expect(picker).toHaveAttribute("aria-expanded", "false");
  await picker.click();
  const menu = page.getByRole("menu", { name: "Gateway" });
  await expect(menu.locator("code")).toHaveText(
    /^http:\/\/127\.0\.0\.1:\d+\/v1$/,
  );
  await expect(menu.getByRole("menuitem", { name: /Swagger/ })).toHaveAttribute(
    "href",
    "/docs/swagger/",
  );
  await expect(
    menu.getByRole("menuitem", { name: "Documentation" }),
  ).toHaveAttribute("href", "https://docs.example.com/");
  await menu.getByRole("menuitem", { name: "API reference" }).click();
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "API reference",
  );
  await expect(menu).toBeHidden();
});

test("gateway menu hides documentation when no site is published", async ({
  page,
}) => {
  await mock(page, { ...structuredClone(fixtures.config), docs_site_url: "" });
  await page.goto("/ui/");
  await page.locator(".workspace-picker").click();
  const menu = page.getByRole("menu", { name: "Gateway" });
  await expect(menu.getByRole("menuitem", { name: /Swagger/ })).toHaveAttribute(
    "href",
    "/docs/swagger/",
  );
  await expect(
    menu.getByRole("menuitem", { name: "Documentation" }),
  ).toHaveCount(0);
});
