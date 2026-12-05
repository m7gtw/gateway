import { expect } from "@playwright/test";
import { fixtures } from "./fixtures.mjs";

// Shared setup of the Playground specs. Every inference and admin
// route is a local mock; nothing reaches a provider.
export const fakeKey = "synthetic-gateway-key-for-browser-test";

// openPlayground opens the Playground with the given features on and the
// given handlers for bearer (/v1...) and admin routes. A handler returns a
// Playwright fulfill object, or undefined to fall through to the default.
export async function openPlayground(
  page,
  {
    width = 1440,
    features = {},
    permissions = [],
    removePermissions = [],
    models = [
      { id: "chat-a", capabilities: ["chat"], targets: [] },
      { id: "chat-b", capabilities: ["chat"], targets: [] },
    ],
    configPatch = {},
    bearer = () => undefined,
    admin = () => undefined,
    key = fakeKey,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    playground: true,
    chat_completions: true,
    ...features,
  });
  config.permissions = [
    ...new Set([
      ...config.permissions.filter((p) => !removePermissions.includes(p)),
      "playground:use",
      ...permissions,
    ]),
  ];
  config.inference_capability_flags = {
    ...config.inference_capability_flags,
    chat: "chat_completions",
  };
  config.models = models;
  Object.assign(config, configPatch);
  const calls = [];
  const adminCalls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    adminCalls.push({
      path,
      method: req.method(),
      query: Object.fromEntries(url.searchParams),
      body: req.postData() ? req.postDataJSON() : undefined,
      headers: req.headers(),
    });
    const custom = await admin({ path, url, req });
    if (custom) return route.fulfill(custom);
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : { items: [], data: [], has_more: false, next_offset: 0 };
    await route.fulfill({ json: data });
  });
  await page.route(/\/v1(beta)?\//, async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname;
    if (path.startsWith("/api/") || path.startsWith("/ui/"))
      return route.fallback();
    let body;
    try {
      body = req.postData() ? req.postDataJSON() : undefined;
    } catch {
      body = req.postData();
    }
    const call = { path, method: req.method(), headers: req.headers(), body };
    calls.push(call);
    const custom = await bearer({ ...call, url, index: calls.length - 1 });
    if (custom) return route.fulfill(custom);
    return route.fulfill({ status: 404, json: {} });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const navigation = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await navigation.isVisible()) await navigation.click();
  await page.getByRole("button", { name: "Playground", exact: true }).click();
  if (key)
    await page.getByLabel("Gateway inference key", { exact: true }).fill(key);
  return { calls, adminCalls, config };
}

export function chatAnswer(content, extra = {}, headers = {}) {
  return {
    json: {
      model: "chat-a",
      choices: [
        {
          index: 0,
          finish_reason: extra.tool_calls ? "tool_calls" : "stop",
          message: { role: "assistant", content, ...extra },
        },
      ],
      usage: { prompt_tokens: 5, completion_tokens: 2 },
    },
    headers: { "X-Request-Id": "req-chat", ...headers },
  };
}

// chatStream is a whole Chat Completions SSE answer: one chunk per delta,
// the finish, the usage chunk (with extra usage members) and [DONE].
export function chatStream(deltas, finish = "stop", usage = {}, headers = {}) {
  const chunk = (choices, more = {}) =>
    `data: ${JSON.stringify({
      id: "chatcmpl-stream",
      object: "chat.completion.chunk",
      model: "chat-a",
      choices,
      ...more,
    })}\n\n`;
  const body =
    deltas
      .map((delta, i) =>
        chunk([
          {
            index: 0,
            delta,
            finish_reason: i === deltas.length - 1 ? finish : null,
          },
        ]),
      )
      .join("") +
    chunk([], {
      usage: { prompt_tokens: 7, completion_tokens: 3, ...usage },
    }) +
    "data: [DONE]\n\n";
  return {
    status: 200,
    body,
    headers: {
      "Content-Type": "text/event-stream",
      "X-Request-Id": "req-stream",
      ...headers,
    },
  };
}

export async function noHorizontalScroll(page) {
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth + 1,
    ),
  ).toBe(true);
}
