import { randomUUID } from "node:crypto";
import { expect, test } from "@playwright/test";
import {
  formDialog,
  openFormDialog,
  openKeyAccess,
} from "../browser/form-dialog.mjs";
import { openManage } from "../browser/row-menu.mjs";

const provider = "e2e-upstream";
const alias = "fake-chat";
const team = "E2E";
const keyName = "e2e-chat";
let cookies;
let secret;
let requestID;
let teamID;

const button = (scope, name) =>
  scope.getByRole("button", { name, exact: true });
const nav = (page, name) => button(page.getByRole("navigation"), name);
const modelRow = (page) =>
  page.getByRole("row").filter({ has: button(page, `Manage ${alias}`) });

async function chat(page) {
  return page.request.post("/v1/chat/completions", {
    headers: { Authorization: `Bearer ${secret}` },
    data: {
      model: alias,
      messages: [{ role: "user", content: "ping" }],
      stream: false,
    },
  });
}

async function logRow(page, id) {
  expect(id).toBeTruthy();
  const open = button(page, `Open request ${id}`);
  await nav(page, "Logs").click();
  await expect(async () => {
    try {
      await expect(open).toBeVisible({ timeout: 1_500 });
    } catch (error) {
      await page.reload();
      throw error;
    }
  }).toPass({ timeout: 8_000, intervals: [250, 500] });
  return page.getByRole("row").filter({ has: open });
}

test.describe.serial("empty gateway to live inference", () => {
  test.beforeEach(async ({ page }) => {
    if (cookies) await page.context().addCookies(cookies);
    await page.goto("/ui/");
  });

  test("1. Sign in with the admin token", async ({ page }) => {
    const token = process.env.GATEWAY_E2E_ADMIN_TOKEN;
    expect(Boolean(token), "E2E admin token is configured").toBe(true);
    await page.getByLabel("Console access token", { exact: true }).fill(token);
    const login = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname.endsWith("/login") &&
        response.request().method() === "POST",
    );
    await button(page, "Open console").click();
    expect((await login).status()).toBe(200);
    await expect(nav(page, "Providers")).toBeVisible();
    cookies = await page.context().cookies();
    await page.reload();
    await expect(nav(page, "Providers")).toBeVisible();
  });

  test("2. Discover and enable an alias from an empty start", async ({
    page,
  }) => {
    await nav(page, "Providers").click();
    await expect(page.getByText("No providers configured")).toBeVisible();
    const form = await openFormDialog(
      page,
      button(page, "Add provider"),
      "Add provider",
    );
    await form.getByLabel("Provider ID").fill(provider);
    await form.getByLabel("Base URL").fill("http://127.0.0.1:18080/v1");
    await form.getByLabel("API key", { exact: true }).fill(randomUUID());
    await button(form, "Next: Models").click();
    const models = formDialog(page, `Models · ${provider}`);
    await button(models, "Test connection").click();
    await models.getByRole("checkbox", { name: alias, exact: true }).check();
    await models.getByLabel("Enable the aliases right away").check();
    await button(models, "Review").click();
    const review = formDialog(page, `Review · ${provider}`);
    await expect(review.getByText(`${alias} · Enabled`)).toBeVisible();
    await button(review, "Save").click();
    await expect(review.getByText("Created", { exact: true })).toHaveCount(2);
    await button(review, "Done").click();
    await page.reload();
    await expect(button(page, `Manage ${provider}`)).toBeVisible();
    await nav(page, "Model catalog").click();
    await expect(
      modelRow(page).getByRole("cell", { name: "Active", exact: true }),
    ).toBeVisible();
  });

  test("3. Persist the team's exact model and route grants", async ({
    page,
  }) => {
    await nav(page, "Teams").click();
    const create = await openFormDialog(
      page,
      button(page, "Create team"),
      "Create team",
    );
    await create.getByLabel("Display name").fill(team);
    await button(create, "Save team").click();
    const title = `Edit access policy for ${team}`;
    const editAccess = async () =>
      openFormDialog(
        page,
        button(await openManage(page, team), "Edit access"),
        title,
      );
    const form = await editAccess();
    const grants = [alias, /\broute:models$/, /\broute:chat$/];
    for (const name of grants)
      await form.getByRole("checkbox", { name }).check();
    await button(form, "Save access policy").click();
    await expect(form).toHaveCount(0);
    await page.reload();
    const saved = await editAccess();
    for (const name of grants)
      await expect(saved.getByRole("checkbox", { name })).toBeChecked();
  });

  test("4. Issue and capture the team's one-time key", async ({ page }) => {
    // Shared-token administrators issue keys for a workload in the team.
    await nav(page, "Workloads").click();
    const workload = await openFormDialog(
      page,
      button(page, "Create workload"),
      "New workload",
    );
    await workload.getByRole("radio", { name: /^E2E \(/ }).check();
    await workload
      .getByRole("textbox", { name: "Name", exact: true })
      .fill(keyName);
    await button(workload, "Create workload").click();
    await expect(workload).toHaveCount(0);
    await nav(page, "Virtual keys").click();
    const form = await openFormDialog(
      page,
      button(page, "Create key"),
      "New virtual key",
    );
    await form
      .getByRole("textbox", { name: "Name", exact: true })
      .fill(keyName);
    await form.getByRole("radio", { name: /^E2E \(/ }).check();
    await button(form, "Service account").click();
    await form
      .getByRole("combobox", { name: "Owner service account" })
      .selectOption({ label: keyName });
    await form.getByRole("checkbox", { name: alias, exact: true }).check();
    const routes = await openKeyAccess(form);
    await routes.selectOption("chat");
    await button(form, "Create key").click();
    const handoff = page.getByRole("alert").filter({
      hasText: "Copy your new key now",
    });
    await expect(handoff).toBeVisible();
    secret = (await handoff.locator(":scope > code").textContent()).trim();
    expect(Boolean(secret), "the one-time key is present").toBe(true);
    await page.reload();
    await expect(handoff).toHaveCount(0);
    await expect(button(page, `Manage ${keyName}`)).toBeVisible();
  });

  test("5. Serve and value a real chat request", async ({ page }) => {
    const response = await chat(page);
    expect(response.status()).toBe(200);
    const body = await response.json();
    expect(body.choices[0].message.content).toBe("pong");
    requestID = response.headers()["x-request-id"];
    expect(requestID).toBeTruthy();
    const cost = Number(response.headers()["x-gateway-cost-usd"]);
    expect(cost).toBeGreaterThan(0);
    expect(Number(body.gateway_cost_usd)).toBe(cost);
  });

  test("6. Show the team's cost and correlation ID in Logs", async ({
    page,
  }) => {
    const row = await logRow(page, requestID);
    const teamCell = row.getByRole("cell", { name: team, exact: true });
    await expect(teamCell).toBeVisible();
    teamID = await teamCell
      .getByText(team, { exact: true })
      .getAttribute("title");
    await expect(
      row.getByRole("cell", { name: "200", exact: true }),
    ).toBeVisible();
    await button(row, `Open request ${requestID}`).click();
    const drawer = formDialog(page, "Request details");
    await expect(drawer.getByText(requestID, { exact: true })).toBeVisible();
    await expect(
      drawer.getByRole("region", { name: "Cost", exact: true }),
    ).toContainText(/(?:Known|Estimated)/i);
  });

  test("7. Send as the team in Playground and find its log link", async ({
    page,
  }) => {
    await nav(page, "Playground").click();
    const model = page.getByRole("combobox", { name: "Model", exact: true });
    await expect(model).toBeEnabled();
    const teams = page.getByRole("combobox", { name: "Team", exact: true });
    if (await teams.isVisible()) await teams.selectOption({ label: team });
    await model.selectOption(alias);
    await page
      .getByRole("textbox", { name: "Message", exact: true })
      .fill("ping");
    const reply = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname.endsWith(
          "/playground/v1/chat/completions",
        ) && response.request().method() === "POST",
    );
    await button(page, "Send message").click();
    const response = await reply;
    expect(response.status()).toBe(200);
    expect(response.request().headers()["x-gateway-playground-team"]).toBe(
      teamID,
    );
    await expect(
      page.getByRole("log", { name: "Playground conversation" }),
    ).toContainText("pong");
    await button(page, "Inspect reply").click();
    await expect(
      page.getByRole("link", { name: /^Open in logs$/i }),
    ).toBeVisible();
  });

  test("8. Disable the alias and find the recorded refusal", async ({
    page,
  }) => {
    await nav(page, "Model catalog").click();
    const menu = await openManage(page, alias);
    await button(menu, "Disable").click();
    const disabled = modelRow(page).getByRole("cell", {
      name: "Disabled",
      exact: true,
    });
    await expect(disabled).toBeVisible();
    await page.reload();
    await expect(disabled).toBeVisible();
    const response = await chat(page);
    expect(response.status()).toBeGreaterThanOrEqual(400);
    expect(response.status()).toBeLessThan(500);
    const row = await logRow(page, response.headers()["x-request-id"]);
    await expect(
      row.getByRole("cell", {
        name: String(response.status()),
        exact: true,
      }),
    ).toBeVisible();
  });
});
