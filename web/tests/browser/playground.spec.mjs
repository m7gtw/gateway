import { remInPixels } from "./fixtures.mjs";
import {
  playgroundAttachment,
  requestDetails,
  openRequestCode,
  choosePlaygroundWorkspace,
  playgroundCatalogFixture,
  usePlaygroundKey,
  openPlaygroundSettings,
  closePlaygroundSettings,
} from "./playground-helpers.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { pageScrollTop, scrollPageTop } from "./page-scroll.mjs";
const fakeKey = "synthetic-gateway-key-for-browser-test";
async function openPlayground(
  page,
  {
    width = 1440,
    enabled = true,
    streaming = false,
    role = "admin",
    models = fixtures.config.models,
    images = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  config.models = structuredClone(models);
  config.features.playground = enabled;
  config.features.playground_streaming = streaming;
  config.features.playground_images = images;
  config.features.chat_completions = true;
  config.permissions = [...new Set([...config.permissions, "playground:use"])];
  config.inference_capability_flags = {
    ...config.inference_capability_flags,
    chat: "chat_completions",
  };
  await page.addInitScript(() => {
    window.__playgroundStorageWrites = [];
    const original = Storage.prototype.setItem;
    Storage.prototype.setItem = function (key, value) {
      window.__playgroundStorageWrites.push([key, value]);
      return original.call(this, key, value);
    };
  });
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (route.request().method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Fixtures reject administrative writes" } },
      });
    if (path === "/playground/catalog")
      return route.fulfill({ json: playgroundCatalogFixture(config) });
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/keys"
              ? { data: fixtures.keys }
              : path === "/teams"
                ? { data: fixtures.teams }
                : { items: [], has_more: false, next_offset: 0 };
    await route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const navigation = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await navigation.isVisible()) await navigation.click();
  const menu = page.getByRole("button", { name: "Playground", exact: true });
  if (!enabled) {
    await expect(menu).toHaveCount(0);
    return;
  }
  await menu.click();
  if (await navigation.isVisible())
    await expect(navigation).toHaveAttribute("aria-expanded", "false");
  await expect(
    page.getByRole("heading", { name: "Playground", exact: true }),
  ).toBeVisible();
}
async function populate(page) {
  await usePlaygroundKey(page, fakeKey);
  const alias = page.getByRole("textbox", { name: "Model alias", exact: true });
  if (await alias.isVisible()) await alias.fill("chat-default");
  else
    await page
      .getByLabel("Model", { exact: true })
      .selectOption("chat-default");
  await openPlaygroundSettings(page);
  await page
    .getByLabel("Message", { exact: true })
    .fill("A short synthetic question");
}
for (const width of [1440, 390])
  test(`playground explicit send, escaped answer, metadata and memory-only reset at ${width}px`, async ({
    page,
  }) => {
    const requests = [];
    await page.route("**/v1/chat/completions", async (route) => {
      requests.push({
        body: route.request().postDataJSON(),
        headers: route.request().headers(),
      });
      await route.fulfill({
        json: {
          model: "synthetic-text-model",
          choices: [
            {
              message: {
                role: "assistant",
                content:
                  '<img src=x onerror="window.playgroundUnsafe=true"> synthetic answer',
              },
            },
          ],
          usage: { prompt_tokens: 5, completion_tokens: 4 },
        },
        headers: {
          "X-Request-Id": "playground-returned",
          traceparent:
            "00-11111111111111111111111111111111-2222222222222222-01",
        },
      });
    });
    await openPlayground(page, { width });
    expect(requests).toHaveLength(0);
    await populate(page);
    expect(requests).toHaveLength(0);
    await expect(page.getByLabel("Gateway inference key")).toHaveAttribute(
      "type",
      "password",
    );
    await page
      .getByRole("button", { name: "Send message", exact: true })
      .click();
    await expect(page.getByRole("log")).toContainText("synthetic answer");
    expect(requests).toHaveLength(1);
    expect(requests[0].headers.authorization).toBe(`Bearer ${fakeKey}`);
    expect(requests[0].body.stream).toBe(false);
    expect(JSON.stringify(requests[0].body)).not.toContain(fakeKey);
    await expect(requestDetails(page)).toContainText("playground-returned");
    await expect(requestDetails(page)).toContainText(
      "Input tokens5Output tokens4",
    );
    expect(await page.getByRole("log").locator("img").count()).toBe(0);
    expect(await page.evaluate(() => window.playgroundUnsafe)).toBeUndefined();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth > innerWidth,
      ),
    ).toBe(false);
    expect(
      await page.evaluate(() =>
        document.body.innerText.includes(
          "synthetic-gateway-key-for-browser-test",
        ),
      ),
    ).toBe(false);
    expect(await page.evaluate(() => window.__playgroundStorageWrites)).toEqual(
      [],
    );
    await scrollPageTop(page);
    await expect.poll(() => pageScrollTop(page)).toBe(0);
    await page.screenshot({
      path: `test-results/playground-${width}.png`,
      fullPage: true,
    });
    await closePlaygroundSettings(page);
    await page.getByRole("button", { name: "New chat", exact: true }).click();
    await openPlaygroundSettings(page);
    await expect(page.getByLabel("Gateway inference key")).toHaveValue("");
    await expect(page.getByRole("log")).not.toContainText("synthetic answer");
    expect(requests).toHaveLength(1);
  });
test("scoped user can enter an alias with no global model inventory and error payload remains hidden", async ({
  page,
}) => {
  await page.route("**/v1/chat/completions", (route) =>
    route.fulfill({
      status: 403,
      json: { error: { message: `private-provider-secret ${fakeKey}` } },
    }),
  );
  await openPlayground(page, { role: "user", models: [] });
  await populate(page);
  await page.getByRole("button", { name: "Send message", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText("does not allow");
  await expect(page.locator("body")).not.toContainText(
    "private-provider-secret",
  );
  await expect(page.getByRole("log")).not.toContainText(
    "A short synthetic question",
  );
});
test("cancel and clear prevent a late answer from restoring a conversation or key", async ({
  page,
}) => {
  let release;
  let called;
  let inferenceCalls = 0;
  const started = new Promise((resolve) => {
    called = resolve;
  });
  const deferred = new Promise((resolve) => {
    release = resolve;
  });
  await page.route("**/v1/chat/completions", async (route) => {
    inferenceCalls++;
    called();
    await deferred;
    await route
      .fulfill({
        json: {
          choices: [{ message: { content: "late answer must disappear" } }],
        },
      })
      .catch(() => {});
  });
  await openPlayground(page);
  await populate(page);
  await page.getByRole("button", { name: "Send message", exact: true }).click();
  await started;
  await page
    .getByRole("button", { name: "Cancel request", exact: true })
    .click();
  release();
  await expect(page.getByRole("alert")).toContainText("cancelled");
  await page.getByRole("button", { name: "New chat", exact: true }).click();
  await openPlaygroundSettings(page);
  await expect(page.getByLabel("Gateway inference key")).toHaveValue("");
  await expect(page.getByRole("log")).not.toContainText("late answer");
  await expect(page.getByRole("log")).not.toContainText(
    "A short synthetic question",
  );
  expect(inferenceCalls).toBe(1);
});
test("disabled playground is not advertised", async ({ page }) => {
  await openPlayground(page, { enabled: false });
});

test("unexpected tool request never executes tools or becomes a completed text turn", async ({
  page,
}) => {
  let calls = 0;
  await page.route("**/v1/chat/completions", (route) => {
    calls++;
    return route.fulfill({
      json: {
        choices: [
          {
            message: {
              content: null,
              tool_calls: [
                {
                  id: "synthetic-tool",
                  type: "function",
                  function: {
                    name: "must_not_execute",
                    arguments: '{"private":"data"}',
                  },
                },
              ],
            },
          },
        ],
        usage: { prompt_tokens: 4, completion_tokens: 2 },
      },
    });
  });
  await openPlayground(page);
  await populate(page);
  await page.getByRole("button", { name: "Send message", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText("No tool was executed");
  await expect(page.getByRole("log")).not.toContainText(
    "A short synthetic question",
  );
  await expect(page.getByRole("log")).not.toContainText("must_not_execute");
  expect(calls).toBe(1);
});

async function installSyntheticStream(page) {
  await page.addInitScript(() => {
    const nativeFetch = window.fetch.bind(window);
    window.__streamRequests = [];
    window.__streamCancels = 0;
    window.fetch = async (url, options) => {
      if (url !== "/v1/chat/completions") return nativeFetch(url, options);
      window.__streamRequests.push({
        body: JSON.parse(options.body),
        credentials: options.credentials,
      });
      return new Response(
        new ReadableStream({
          start(controller) {
            window.__streamController = controller;
          },
          cancel() {
            window.__streamCancels++;
          },
        }),
        {
          headers: {
            "Content-Type": "text/event-stream",
            "X-Request-Id": "synthetic-stream-returned",
            traceparent:
              "00-11111111111111111111111111111111-2222222222222222-01",
          },
        },
      );
    };
    window.__emitTextStream = (content, finish = null, done = false) => {
      const envelope = {
        id: "synthetic-chat-stream",
        object: "chat.completion.chunk",
        model: "synthetic-stream-model",
        choices: [
          {
            index: 0,
            delta: content === null ? {} : { content },
            finish_reason: finish,
          },
        ],
      };
      const payload = `data: ${JSON.stringify(envelope)}\r\n\r\n${done ? 'data: {"id":"synthetic-chat-stream","object":"chat.completion.chunk","model":"synthetic-stream-model","choices":[],"usage":{"prompt_tokens":0,"completion_tokens":3}}\r\n\r\ndata: [DONE]\r\n\r\n' : ""}`;
      window.__streamController.enqueue(new TextEncoder().encode(payload));
    };
  });
}

for (const width of [1440, 390])
  test(`playground stream is incremental, escaped, themed and saved only after finish and DONE at ${width}px`, async ({
    page,
  }) => {
    await installSyntheticStream(page);
    await openPlayground(page, { width, streaming: true });
    await populate(page);
    const toggle = page.getByRole("checkbox", {
      name: "Stream text response",
      exact: true,
    });
    await openPlaygroundSettings(page);
    await expect(toggle).not.toBeChecked();
    await toggle.check();
    await expect
      .poll(() => page.evaluate(() => window.__streamRequests.length))
      .toBe(0);
    await closePlaygroundSettings(page);
    await page
      .getByRole("button", { name: "Send message", exact: true })
      .click();
    await expect
      .poll(() => page.evaluate(() => window.__streamRequests.length))
      .toBe(1);
    await page.evaluate(() =>
      window.__emitTextStream("Olá <img src=x onerror=alert(1)>"),
    );
    await expect(
      page.getByLabel("Streaming answer, not yet saved"),
    ).toContainText("Olá <img");
    await expect(page.getByLabel("Playground conversation")).toContainText(
      "Receiving, not yet saved",
    );
    await expect(requestDetails(page)).not.toContainText("Input tokens0");
    await openPlaygroundSettings(page);
    await expect(toggle).toBeDisabled();
    expect(await page.getByRole("log").locator("img").count()).toBe(0);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth > innerWidth,
      ),
    ).toBe(false);
    const style = await toggle.evaluate((node) => ({
      accent: getComputedStyle(node).accentColor,
      width: getComputedStyle(node).width,
    }));
    expect(style.accent).toBe("rgb(41, 191, 212)");
    expect(parseFloat(style.width)).toBeCloseTo(await remInPixels(page, 1), 1);
    await toggle.evaluate((node) =>
      node
        .closest(".playground-stream-control")
        .classList.remove("playground-stream-control"),
    );
    // theme.css also gives every input the token accent, so the
    // inverse control removes that global rule too: what is left is the
    // browser default, proving the accent comes from the stylesheets.
    const removedThemeAccent = await page.evaluate(() => {
      let removed = 0;
      for (const sheet of document.styleSheets)
        for (let i = sheet.cssRules.length - 1; i >= 0; i--) {
          const rule = sheet.cssRules[i];
          if (
            rule.style?.accentColor &&
            /^input,\s*select,\s*textarea$/.test(rule.selectorText ?? "")
          ) {
            sheet.deleteRule(i);
            removed++;
          }
        }
      return removed;
    });
    expect(removedThemeAccent).toBeGreaterThan(0);
    expect(
      await toggle.evaluate((node) => getComputedStyle(node).accentColor),
    ).not.toBe(style.accent);
    await toggle.evaluate((node) =>
      node
        .closest(".playground-controls > div")
        .classList.add("playground-stream-control"),
    );
    await scrollPageTop(page);
    await expect.poll(() => pageScrollTop(page)).toBe(0);
    await page.screenshot({
      path: `test-results/playground-stream-${width}.png`,
      fullPage: true,
    });
    await page.evaluate(() => window.__emitTextStream(" 👋", "stop", true));
    await expect(
      page.getByLabel("Streaming answer, not yet saved"),
    ).toHaveCount(0);
    await expect(page.getByRole("log")).toContainText("Olá <img");
    await expect(requestDetails(page)).toContainText(
      "Input tokens0Output tokens3",
    );
    expect(
      await page.evaluate(() => window.__streamRequests[0].body),
    ).toMatchObject({
      stream: true,
      stream_options: { include_usage: true },
      store: false,
    });
    expect(
      await page.evaluate(() => window.__streamRequests[0].credentials),
    ).toBe("omit");
    expect(await page.evaluate(() => window.__playgroundStorageWrites)).toEqual(
      [],
    );
    await page.getByRole("button", { name: "New chat", exact: true }).click();
    await openPlaygroundSettings(page);
    await expect(page.getByLabel("Gateway inference key")).toHaveValue("");
  });

test("playground streaming opt-in is hidden when its independent flag is disabled", async ({
  page,
}) => {
  await openPlayground(page, { streaming: false });
  await expect(
    page.getByRole("checkbox", { name: "Stream text response" }),
  ).toHaveCount(0);
});

test("cancel discards partial stream and cannot submit a second request or save it in history", async ({
  page,
}) => {
  await installSyntheticStream(page);
  await openPlayground(page, { streaming: true });
  await populate(page);
  await page.getByRole("checkbox", { name: "Stream text response" }).check();
  await page.getByRole("button", { name: "Send message", exact: true }).click();
  await expect
    .poll(() => page.evaluate(() => window.__streamRequests.length))
    .toBe(1);
  await page.evaluate(() =>
    window.__emitTextStream("partial answer must disappear"),
  );
  await expect(
    page.getByLabel("Streaming answer, not yet saved"),
  ).toContainText("partial answer");
  await page
    .getByRole("button", { name: "Cancel request", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("cancelled");
  await expect(page.getByRole("log")).not.toContainText("partial answer");
  expect(await page.evaluate(() => window.__streamRequests.length)).toBe(1);
  await page.getByRole("button", { name: "Send message", exact: true }).click();
  await expect
    .poll(() => page.evaluate(() => window.__streamRequests.length))
    .toBe(2);
  expect(
    await page.evaluate(() => window.__streamRequests[1].body.messages),
  ).toHaveLength(1);
  await page.getByRole("button", { name: "New chat", exact: true }).click();
  await openPlaygroundSettings(page);
  await expect(page.getByLabel("Gateway inference key")).toHaveValue("");
  await expect(page.getByRole("log")).not.toContainText("partial answer");
});

test("incomplete finish is visible but excluded from the next conversation", async ({
  page,
}) => {
  await installSyntheticStream(page);
  await openPlayground(page, { streaming: true });
  await populate(page);
  await page.getByRole("checkbox", { name: "Stream text response" }).check();
  await page.getByRole("button", { name: "Send message", exact: true }).click();
  await expect
    .poll(() => page.evaluate(() => window.__streamRequests.length))
    .toBe(1);
  await page.evaluate(() =>
    window.__emitTextStream("incomplete synthetic answer", "length", true),
  );
  await expect(page.getByLabel("Incomplete answer, not saved")).toContainText(
    "incomplete synthetic answer",
  );
  await expect(page.getByRole("alert")).toContainText(
    "not added to conversation history",
  );
  await page.getByRole("button", { name: "Send message", exact: true }).click();
  await expect
    .poll(() => page.evaluate(() => window.__streamRequests.length))
    .toBe(2);
  expect(
    await page.evaluate(() => window.__streamRequests[1].body.messages),
  ).toHaveLength(1);
  await page
    .getByRole("button", { name: "Cancel request", exact: true })
    .click();
});

// 1x1 PNG.
const png = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=",
  "base64",
);

test("an attached image is sent as OpenAI image content once per session", async ({
  page,
}) => {
  const requests = [];
  await page.route("**/v1/chat/completions", async (route) => {
    requests.push(route.request().postDataJSON());
    await route.fulfill({
      json: {
        model: "vision",
        choices: [{ message: { role: "assistant", content: "a dot" } }],
      },
    });
  });
  await openPlayground(page, { images: true });
  await populate(page);
  await playgroundAttachment(page, /Attach image/).setInputFiles({
    name: "dot.png",
    mimeType: "image/png",
    buffer: png,
  });
  await expect(page.getByAltText("Image to send")).toBeVisible();
  await page.getByRole("button", { name: "Send message", exact: true }).click();
  await expect(page.getByRole("log")).toContainText("a dot");
  expect(requests[0].messages.at(-1)).toEqual({
    role: "user",
    content: [
      { type: "text", text: "A short synthetic question" },
      {
        type: "image_url",
        image_url: { url: "data:image/png;base64," + png.toString("base64") },
      },
    ],
  });
  await expect(page.getByAltText("Attached to this message")).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Attach image", exact: true }),
  ).toBeDisabled();
});

test("image attachment is hidden without its flag", async ({ page }) => {
  await openPlayground(page);
  await expect(page.getByLabel(/Attach image/)).toHaveCount(0);
});

test("compare sends the same question to each model with system and temperature", async ({
  page,
}) => {
  await openPlayground(page);
  const bodies = [];
  await page.route("**/v1/chat/completions", async (route) => {
    const body = route.request().postDataJSON();
    bodies.push(body);
    await route.fulfill({
      json: {
        id: "synthetic",
        model: body.model,
        choices: [
          {
            index: 0,
            finish_reason: "stop",
            message: {
              role: "assistant",
              content: `answer from ${body.model}`,
            },
          },
        ],
        usage: { prompt_tokens: 7, completion_tokens: 3 },
      },
      headers: { "X-Request-Id": route.request().headers()["x-request-id"] },
    });
  });
  await usePlaygroundKey(page, fakeKey);
  await page.getByLabel("System prompt", { exact: true }).fill("Be brief.");
  await page.getByLabel("Temperature", { exact: true }).fill("0.2");
  await choosePlaygroundWorkspace(page, "Compare");
  await page.getByLabel("Model alias 1", { exact: true }).fill("alpha-chat");
  await page.getByLabel("Model alias 2", { exact: true }).fill("beta-chat");
  await page
    .getByLabel("Message for every model", { exact: true })
    .fill("Same question");
  await page.getByRole("button", { name: "Compare", exact: true }).click();
  await expect(
    page.getByRole("region", { name: "Comparison 1" }),
  ).toContainText("answer from alpha-chat");
  await expect(
    page.getByRole("region", { name: "Comparison 2" }),
  ).toContainText("answer from beta-chat");
  expect(bodies.map((b) => b.model).sort()).toEqual([
    "alpha-chat",
    "beta-chat",
  ]);
  for (const body of bodies) {
    expect(body.temperature).toBe(0.2);
    expect(body.messages[0]).toEqual({ role: "system", content: "Be brief." });
    expect(body.messages.at(-1)).toEqual({
      role: "user",
      content: "Same question",
    });
  }
  await expect(
    page.getByRole("region", { name: "Comparison 1" }),
  ).toContainText("7 in · 3 out");
});

test("code shows the basic call without the typed key", async ({ page }) => {
  await openPlayground(page);
  await populate(page);
  await page.getByLabel("Temperature", { exact: true }).fill("0.5");
  await openRequestCode(page);
  const code = page.getByRole("region", { name: "Request code" });
  await expect(code.locator("pre")).toContainText('"model": "chat-default"');
  await expect(code.locator("pre")).not.toContainText('"temperature"');
  await expect(code.locator("pre")).toContainText("$GATEWAY_KEY");
  await code.getByRole("tab", { name: "Python", exact: true }).click();
  await expect(code.locator("pre")).toContainText("from openai import OpenAI");
  await expect(code.locator("pre")).toContainText(/\/v1"/);
  await expect(code).not.toContainText(fakeKey);
  await openPlaygroundSettings(page);
  await page.getByLabel("Temperature", { exact: true }).fill("3");
  await page.getByRole("button", { name: "Send message", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText("Review the key");
});

test("Logs highlights the matching Playground request when its row arrives", async ({
  page,
}) => {
  const id = "playground-test-logged";
  await page.clock.install();
  await openPlayground(page);
  await populate(page);
  await page.route("**/v1/chat/completions", (route) =>
    route.fulfill({
      headers: { "X-Request-Id": id },
      json: {
        model: "synthetic-text-model",
        choices: [
          { message: { role: "assistant", content: "Test is complete" } },
        ],
      },
    }),
  );
  await page.getByRole("button", { name: "Send message", exact: true }).click();
  await expect(page.getByRole("log")).toContainText("Test is complete");
  let reads = 0;
  const neighbor = { ...fixtures.event, request_id: `${id}-other` };
  await page.route(/\/api\/v1\/admin\/logs\?/, (route) =>
    route.fulfill({
      json: {
        items:
          ++reads === 1
            ? [neighbor]
            : [neighbor, { ...fixtures.event, request_id: id }],
        has_more: false,
        next_offset: 0,
      },
    }),
  );
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Logs", exact: true })
    .click();
  await expect(
    page.getByRole("button", {
      name: `Open request ${neighbor.request_id}`,
      exact: true,
    }),
  ).toBeVisible();
  await page.clock.runFor(1000);
  const row = (requestID) =>
    page.getByRole("row").filter({
      has: page.getByRole("button", {
        name: `Open request ${requestID}`,
        exact: true,
      }),
    });
  await expect(row(id)).toHaveAttribute("data-test-call", "true");
  await expect(row(id).getByText("Test call", { exact: true })).toBeVisible();
  await expect(
    row(neighbor.request_id).getByText("Test call", { exact: true }),
  ).toHaveCount(0);
});
