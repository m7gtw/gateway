import { expect } from "@playwright/test";
import { openFold } from "./fixtures.mjs";

export function formDialog(scope, title) {
  return scope.getByRole("dialog", { name: title, exact: true });
}

export async function openFormDialog(page, trigger, title) {
  await trigger.click();
  const dialog = formDialog(page, title);
  await expect(dialog).toBeVisible();
  return dialog;
}

export async function saveNewProvider(page, form, id) {
  const primary = form.getByRole("button", {
    name: /^(Next: Models|Save provider)$/,
  });
  await expect(primary).toBeEnabled();
  const next = (await primary.textContent())?.trim() === "Next: Models";
  await primary.click();
  if (next) {
    await formDialog(page, `Models · ${id}`)
      .getByRole("button", { name: "Review", exact: true })
      .click();
    const review = formDialog(page, `Review · ${id}`);
    await review.getByRole("button", { name: "Save", exact: true }).click();
    await expect(review.getByText("Created", { exact: true })).toBeVisible();
    await review.getByRole("button", { name: "Done", exact: true }).click();
  }
}

export function newKeyDialog(page) {
  return formDialog(page, "New virtual key");
}

export function dialogOverflow(dialog) {
  return dialog.evaluate((el) => {
    const box = el.getBoundingClientRect();
    return Math.max(
      0,
      -box.left,
      box.right - innerWidth,
      el.scrollWidth - el.clientWidth,
    );
  });
}

export async function fillKeyPrincipal(dialog, value) {
  await openFold(dialog, "Identity and owner");
  await dialog.getByLabel("Principal", { exact: true }).fill(value);
}

export async function chooseKeyModel(dialog, alias) {
  await dialog.getByRole("checkbox", { name: alias, exact: true }).check();
}

export async function openKeyAccess(dialog) {
  await openFold(dialog, "Access");
  return dialog.getByRole("combobox", { name: /^Routes/ });
}
