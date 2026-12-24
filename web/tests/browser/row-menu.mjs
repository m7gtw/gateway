import { expect } from "@playwright/test";

// A table row folds its actions into one "Manage" menu.
// These open it, so a spec can reach an action or prove it absent.

// Opens the Manage menu of the row named `name` (a key's alias), or of the
// first row when no name is given.
export async function openManage(page, name) {
  const toggle = name
    ? page.getByRole("button", { name: `Manage ${name}`, exact: true })
    : page.getByRole("button", { name: /^Manage / }).first();
  return openRowMenu(page, toggle);
}

export async function openRowMenu(page, toggle) {
  await expect(toggle).toBeVisible();
  if ((await toggle.getAttribute("aria-expanded")) !== "true") {
    // A menu can cover the next row's toggle. Dismiss the active layer first.
    const active = page.locator('.row-menu-toggle[aria-expanded="true"]');
    if (await active.count()) await active.press("Escape");
    await toggle.click();
  }
  await expect(toggle).toHaveAttribute("aria-controls", /.+/);
  const id = await toggle.getAttribute("aria-controls");
  const menu = page
    .getByRole("group")
    .and(page.locator(`[id=${JSON.stringify(id)}]`));
  await expect(menu).toBeVisible();
  return menu;
}

// For a proof of absence: opens the first row's menu when a row has one, so
// "this action is not offered" is checked with the menu in view.
export async function openManageIfAny(page) {
  const toggle = page.getByRole("button", { name: /^Manage / }).first();
  if (await toggle.count()) await openRowMenu(page, toggle);
}

export async function openKeySettings(page, alias) {
  const detail = page.locator(".key-detail");
  if (!new URLSearchParams(new URL(page.url()).hash.split("?")[1]).has("key")) {
    const menu = await openManage(page, alias);
    await menu.getByRole("button", { name: "Settings", exact: true }).click();
  }
  const settings = detail.getByRole("tab", { name: "Settings", exact: true });
  if ((await settings.getAttribute("aria-selected")) !== "true") {
    await settings.click();
  }
  return detail;
}

export function keySetting(detail, name) {
  return detail.locator(".key-setting-row").filter({ hasText: name });
}
