import { test, expect } from "./audited.mjs";
import {
  chatAnswer,
  chatStream,
  noHorizontalScroll,
  openPlayground,
} from "./playground-helpers.mjs";

// In-band stream cost, the direct request lookup and charge lines.
const conversation = (page) =>
  page.getByRole("log", { name: "Playground conversation" });

for (const width of [1440, 390])
  test(`a stream's in-band cost is shown without any lookup at ${width}px`, async ({
    page,
  }) => {
    const { adminCalls } = await openPlayground(page, {
      width,
      features: {
        playground_streaming: true,
        playground_message_cost: true,
        usage_valuation: true,
      },
      permissions: ["analytics:read", "logs:read"],
      bearer: ({ path }) => {
        if (path !== "/v1/chat/completions") return;
        const r = chatStream(
          [{ role: "assistant", content: "Streamed" }],
          "stop",
          {},
          {
            "X-Gateway-Stream-Cost": "gateway_cost_usd",
          },
        );
        // The usage chunk carries the gateway's in-band cost.
        r.body = r.body.replace(
          '"completion_tokens":3}}',
          '"completion_tokens":3},"gateway_cost_usd":"0.0000420"}',
        );
        return r;
      },
    });
    await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
    await page.getByLabel("Stream text response").check();
    await page.getByLabel("Message", { exact: true }).fill("Hi");
    await page.getByRole("button", { name: "Send message" }).click();
    await expect(conversation(page)).toContainText("Cost: US$0.000042");
    expect(
      adminCalls.filter(
        (c) => c.path.startsWith("/requests/") || c.path === "/valuation",
      ),
    ).toHaveLength(0);
    await noHorizontalScroll(page);
  });

for (const width of [1440, 390])
  test(`the request record is read directly and its charge lines shown at ${width}px`, async ({
    page,
  }) => {
    const { adminCalls } = await openPlayground(page, {
      width,
      features: {
        playground_message_cost: true,
        playground_cost_details: true,
        usage_valuation: true,
        usage_analytics: true,
      },
      permissions: ["analytics:read", "logs:read"],
      admin: ({ path }) =>
        path === "/requests/req-retry"
          ? {
              json: {
                request_id: "req-retry",
                valuation: {
                  state: "known",
                  amount_usd: "0.0000170000",
                  charge_lines: [
                    {
                      attempt: 1,
                      provider: "a",
                      model: "upstream-model",
                      outcome: "provider_error",
                      status: 503,
                      final: false,
                      state: "known",
                      amount_usd: "0",
                    },
                    {
                      attempt: 2,
                      provider: "b",
                      model: "upstream-model",
                      outcome: "answered",
                      status: 200,
                      final: true,
                      state: "known",
                      amount_usd: "0.0000170000",
                    },
                  ],
                },
              },
            }
          : undefined,
      bearer: ({ path }) =>
        path === "/v1/chat/completions"
          ? chatAnswer("Retried", {}, { "X-Request-Id": "req-retry" })
          : undefined,
    });
    await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
    await page.getByLabel("Message", { exact: true }).fill("Hi");
    await page.getByRole("button", { name: "Send message" }).click();
    await expect(conversation(page)).toContainText("Cost: US$0.000017");
    const lines = conversation(page).getByLabel("Charge lines");
    await expect(lines).toContainText(
      "Send 1: a/upstream-model, provider_error 503, US$ 0",
    );
    await expect(lines).toContainText("Send 2 (final): b/upstream-model");
    expect(adminCalls.some((c) => c.path === "/requests/req-retry")).toBe(true);
    // No time-window scan any more.
    expect(adminCalls.some((c) => c.path === "/valuation")).toBe(false);
    await noHorizontalScroll(page);
  });

test("a record whose valuation is unknown says why; lines stay hidden without the flag", async ({
  page,
}) => {
  await openPlayground(page, {
    features: {
      playground_message_cost: true,
      usage_valuation: true,
      usage_analytics: true,
    },
    permissions: ["analytics:read", "logs:read"],
    admin: ({ path }) =>
      path === "/requests/req-x"
        ? {
            json: {
              valuation: {
                state: "unknown",
                reason: "price_unavailable",
                charge_lines: [
                  {
                    attempt: 1,
                    provider: "a",
                    model: "m",
                    outcome: "answered",
                    final: true,
                    state: "unknown",
                  },
                ],
              },
            },
          }
        : undefined,
    bearer: ({ path }) =>
      path === "/v1/chat/completions"
        ? chatAnswer("x", {}, { "X-Request-Id": "req-x" })
        : undefined,
  });
  await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
  await page.getByLabel("Message", { exact: true }).fill("Hi");
  await page.getByRole("button", { name: "Send message" }).click();
  await expect(conversation(page)).toContainText(
    "unknown, the gateway valued this request as unknown (price_unavailable)",
  );
  // The record had lines, but only playground_cost_details shows them.
  await expect(conversation(page).getByLabel("Charge lines")).toHaveCount(0);
});

test("a provider's own gateway_cost_usd is not trusted without the gateway's header", async ({
  page,
}) => {
  await openPlayground(page, {
    features: {
      playground_streaming: true,
      playground_message_cost: true,
      usage_valuation: false,
    },
    bearer: ({ path }) => {
      if (path !== "/v1/chat/completions") return;
      const r = chatStream([{ role: "assistant", content: "Streamed" }]);
      r.body = r.body.replace(
        '"completion_tokens":3}}',
        '"completion_tokens":3},"gateway_cost_usd":"99"}',
      );
      return r;
    },
  });
  await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
  await page.getByLabel("Stream text response").check();
  await page.getByLabel("Message", { exact: true }).fill("Hi");
  await page.getByRole("button", { name: "Send message" }).click();
  await expect(conversation(page)).toContainText("Cost: unknown");
  await expect(conversation(page)).not.toContainText("US$ 99");
});
