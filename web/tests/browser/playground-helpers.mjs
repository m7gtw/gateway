import { expect } from "@playwright/test";
import { fixtures, openFold } from "./fixtures.mjs";

// Shared setup of the Playground specs. Every inference and admin
// route is a local mock; nothing reaches a provider.
export const fakeKey = "synthetic-gateway-key-for-browser-test";

export function playgroundCatalogFixture(config, team) {
  const teams = (
    config.viewer_team_ids?.length ? config.viewer_team_ids : ["team-a"]
  ).map((id) => ({ id, name: id }));
  return {
    team: team || teams[0].id,
    teams,
    models: config.models
      .filter((model) => !model.disabled)
      .map((model) => {
        const target = model.targets?.[0];
        return {
          alias: model.id,
          model: target?.model ?? model.id,
          provider: target?.provider ?? "test-provider",
          protocol:
            config.providers?.find(
              (provider) => provider.id === target?.provider,
            )?.protocol ?? "openai",
          capabilities: model.capabilities?.length
            ? model.capabilities
            : ["chat"],
          drop: target?.drop_parameters,
          voices: model.speech?.voices,
        };
      }),
  };
}

export function playgroundAttachment(page, label) {
  return page.getByLabel(label).and(page.locator('input[type="file"]'));
}

export function requestDetails(page) {
  return page.getByRole("region", { name: "Request details", exact: true });
}

export async function openRequestCode(page) {
  await closePlaygroundSettings(page);
  await page
    .getByRole("tablist", { name: "Inspector", exact: true })
    .getByRole("tab", { name: "Code", exact: true })
    .click();
  return page.getByRole("region", { name: "Request code", exact: true });
}

export function openPlaygroundSettings(page) {
  return openFold(page.locator("details.playground-settings"), "Settings");
}

export async function closePlaygroundSettings(page) {
  const summary = page.locator("details.playground-settings[open] > summary");
  if (await summary.isVisible()) await summary.click();
}

export async function openPlaygroundMore(page) {
  const settings = await openPlaygroundSettings(page);
  return openFold(settings.locator(".playground-controls"), "More");
}

export async function usePlaygroundKey(page, key = fakeKey) {
  await openPlaygroundSettings(page);
  const toggle = page.getByRole("checkbox", {
    name: "Test with a specific key",
  });
  // Switching credentials clears the session and remounts some workspaces.
  if (!(await toggle.isChecked())) await toggle.click();
  await expect(toggle).toBeChecked();
  const keyField = page.getByLabel("Gateway inference key", { exact: true });
  await expect(keyField).toBeVisible();
  await keyField.fill(key);
  await openPlaygroundMore(page);
}

export function playgroundEndpoint(page) {
  return page.getByLabel("Endpoint", { exact: true });
}

export function matchingPlaygroundModels(page) {
  return page.locator("#playground-model option[data-endpoint-model]");
}

export async function choosePlaygroundEndpoint(page, endpoint) {
  const picker = playgroundEndpoint(page);
  await expect(picker.locator(`option[value="${endpoint}"]`)).toHaveCount(1);
  if ((await picker.inputValue()) !== endpoint)
    await picker.selectOption(endpoint);
}

export async function choosePlaygroundDecision(page, type) {
  const tab = page.getByRole("tab", { name: "Decisions", exact: true });
  if ((await tab.getAttribute("aria-selected")) !== "true")
    await choosePlaygroundWorkspace(page, "Decisions");
  else await closePlaygroundSettings(page);
  const picker = page.getByLabel("Type", { exact: true });
  if ((await picker.inputValue()) !== type) await picker.selectOption(type);
}

export async function choosePlaygroundWorkspace(page, label) {
  await closePlaygroundSettings(page);
  const mode = page.getByRole("tablist", { name: "Playground mode" });
  if (label === "Prompt variants") {
    await mode.getByRole("tab", { name: "Prompts", exact: true }).click();
    await openFold(
      page.getByRole("tabpanel", { name: "Prompts", exact: true }),
      "Compare prompt revisions",
    );
  } else {
    await mode.getByRole("tab", { name: label, exact: true }).click();
  }
}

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
  config.models = models.map((model) =>
    model.targets?.length
      ? model
      : { ...model, targets: [{ provider: "test-provider", model: model.id }] },
  );
  Object.assign(config, configPatch);
  const calls = [];
  const adminCalls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const contentType = req.headers()["content-type"] ?? "";
    adminCalls.push({
      path,
      method: req.method(),
      query: Object.fromEntries(url.searchParams),
      body: contentType.startsWith("multipart/")
        ? req.postData()
        : req.postData()
          ? req.postDataJSON()
          : undefined,
      headers: req.headers(),
    });
    const custom = await admin({ path, url, req });
    if (custom) return route.fulfill(custom);
    if (path === "/playground/catalog")
      return route.fulfill({
        json: playgroundCatalogFixture(config, url.searchParams.get("team")),
      });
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
  await page.goto("/ui/#/playground");
  await expect(
    page.getByRole("heading", { name: "Playground", exact: true }),
  ).toBeVisible();
  await expect(page.getByText("Loading Playground models…")).toHaveCount(0);
  if (key) await usePlaygroundKey(page, key);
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
