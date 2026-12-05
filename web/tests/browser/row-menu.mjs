// A table row folds its non-destructive actions into one "Manage" menu.
// These open it, so a spec can reach an action or prove it absent.

// Opens the Manage menu of the row named `name` (a key's alias), or of the
// first row when no name is given.
export async function openManage(page, name) {
  const toggle = name
    ? page.getByRole("button", { name: `Manage ${name}`, exact: true })
    : page.getByRole("button", { name: /^Manage / }).first();
  await toggle.click();
}

// For a proof of absence: opens the first row's menu when a row has one, so
// "this action is not offered" is checked with the menu in view.
export async function openManageIfAny(page) {
  const toggle = page.getByRole("button", { name: /^Manage / }).first();
  if (await toggle.count()) await toggle.click();
}
