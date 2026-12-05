import { test, expect } from "./audited.mjs";
import {
  chatAnswer,
  noHorizontalScroll,
  openPlayground,
} from "./playground-helpers.mjs";

const conversation = (page) =>
  page.getByRole("log", { name: "Playground conversation" });

// With evaluation_tracing on, the Playground sends with the
// console session by default: the request goes to the session route with
// the CSRF token and the chosen team, never a bearer key, and comes back
// like any answer. A typed key stays available and goes to the bearer
// route. At 1440 and 390 px, with no sideways scroll.

const features = { evaluation_tracing: true, evaluation_results: true };

for (const width of [1440, 390]) {
  test(`session Playground sends as a team at ${width}px`, async ({ page }) => {
    const { calls, adminCalls } = await openPlayground(page, {
      width,
      features,
      key: "",
      admin: ({ path }) =>
        path === "/playground/v1/chat/completions"
          ? chatAnswer("Hi from the session")
          : undefined,
    });
    await expect(page.getByLabel("Send with", { exact: true })).toHaveValue(
      "session",
    );
    await expect(
      page.getByLabel("Gateway inference key", { exact: true }),
    ).toHaveCount(0);
    await page.getByLabel("Team", { exact: true }).fill("team-a");
    await page.getByLabel("Message", { exact: true }).fill("Hello");
    await page.getByRole("button", { name: "Send message" }).click();
    await expect(conversation(page)).toContainText("Hi from the session");
    const sent = adminCalls.find(
      (c) => c.path === "/playground/v1/chat/completions",
    );
    expect(sent.method).toBe("POST");
    expect(sent.headers["x-gateway-playground-team"]).toBe("team-a");
    expect(sent.headers["x-csrf-token"]).toBe("synthetic-csrf");
    expect(sent.headers.authorization).toBeUndefined();
    expect(sent.body.model).toBe("chat-a");
    expect(calls).toHaveLength(0);
    await noHorizontalScroll(page);
    // A typed key is still there, and goes to the bearer route.
    await page.getByLabel("Send with", { exact: true }).selectOption("key");
    await expect(page.getByLabel("Team", { exact: true })).toHaveCount(0);
    await expect(
      page.getByText("Its traffic is the application's."),
    ).toBeVisible();
    await noHorizontalScroll(page);
  });

  test(`a viewer keeps the typed key at ${width}px`, async ({ page }) => {
    await openPlayground(page, {
      width,
      features,
      configPatch: { admin_role: "viewer" },
    });
    await expect(page.getByLabel("Send with", { exact: true })).toHaveCount(0);
    await expect(
      page.getByLabel("Gateway inference key", { exact: true }),
    ).toBeVisible();
    await noHorizontalScroll(page);
  });
}
