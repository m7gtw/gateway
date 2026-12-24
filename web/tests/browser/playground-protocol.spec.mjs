import { test, expect } from "./audited.mjs";
import {
  playgroundCatalogFixture,
  usePlaygroundKey,
} from "./playground-helpers.mjs";
import { fixtures, openFold } from "./fixtures.mjs";

// The fixtures are synthetic and block every unexpected mutation.
const key = "synthetic-review-inference-key";
const fingerprint = "a".repeat(64);
const policy = {
  version: 17,
  source: "console",
  base_fingerprint: fingerprint,
  effective: {
    allowed_values: { environment: ["production", "staging"] },
    defaults_by_team: { [fixtures.teams[0].id]: { environment: "production" } },
  },
};
function configuration() {
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    playground: true,
    playground_streaming: true,
    chat_completions: true,
    usage_tags: true,
    usage_tag_management: true,
    usage_tag_defaults: true,
    plan_entitlements: true,
    entitlement_management: true,
    prompt_entitlements: true,
    prompt_registry: true,
    prompt_scoped_read: true,
  });
  config.permissions = [
    ...new Set([
      ...config.permissions,
      "playground:use",
      "usage_tags:manage",
      "entitlements:manage",
    ]),
  ];
  config.inference_capability_flags.chat = "chat_completions";
  return config;
}
async function menu(page, name) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name, exact: true })
    .click();
  if (await toggle.isVisible()) {
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expect
      .poll(async () => {
        const box = await page.locator(".sidebar").boundingBox();
        return box.x + box.width;
      })
      .toBeLessThanOrEqual(1);
  }
}
async function mock(page, config, handler = () => null, hash = "") {
  const requests = [],
    errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      url = new URL(request.url()),
      path = url.pathname.replace("/api/v1/admin", "");
    requests.push({
      path,
      method: request.method(),
      raw: request.postData(),
      csrf: request.headers()["x-csrf-token"],
    });
    if (await handler(route, path, request)) return;
    if (path === "/logout") return route.fulfill({ json: {} });
    if (path === "/login")
      return route.fulfill({ json: { csrf_token: "synthetic-new-login" } });
    if (request.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Review fixture blocks writes" } },
      });
    if (path === "/playground/catalog")
      return route.fulfill({ json: playgroundCatalogFixture(config) });
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-review-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/teams"
                ? { data: fixtures.teams }
                : path === "/usage-tags"
                  ? policy
                  : { items: [], has_more: false, next_offset: 0 },
    });
  });
  await page.goto("/ui/" + hash);
  await expect(page.locator(".content h1")).toBeVisible();
  return { requests, errors };
}
async function controlledStream(page) {
  await page.addInitScript(() => {
    const native = window.fetch.bind(window);
    window.__reviewSends = [];
    window.__reviewCancels = 0;
    window.fetch = async (url, options) => {
      if (url !== "/v1/chat/completions") return native(url, options);
      window.__reviewSends.push({
        url,
        credentials: options.credentials,
        body: JSON.parse(options.body),
      });
      return new Response(
        new ReadableStream({
          start(controller) {
            window.__reviewController = controller;
          },
          cancel() {
            window.__reviewCancels++;
          },
        }),
        { headers: { "Content-Type": "text/event-stream" } },
      );
    };
    window.__reviewEmit = (content) =>
      window.__reviewController.enqueue(
        new TextEncoder().encode(
          `data: ${JSON.stringify({ id: "review", object: "chat.completion.chunk", model: "review", choices: [{ index: 0, delta: { content }, finish_reason: null }] })}\n\n`,
        ),
      );
  });
}
async function startStream(page) {
  await menu(page, "Playground");
  await usePlaygroundKey(page, key);
  await page.getByLabel("Model", { exact: true }).selectOption("chat-default");
  await page
    .getByLabel("Message", { exact: true })
    .fill("Synthetic review question");
  await page.getByRole("checkbox", { name: "Stream text response" }).check();
  expect(await page.evaluate(() => window.__reviewSends)).toEqual([]);
  await page.getByRole("button", { name: "Send message", exact: true }).click();
  await expect
    .poll(() => page.evaluate(() => window.__reviewSends.length))
    .toBe(1);
  await page.evaluate(() => window.__reviewEmit("UNSAVED_PRIVATE_PARTIAL"));
  await expect(
    page.getByLabel("Streaming answer, not yet saved"),
  ).toContainText("UNSAVED_PRIVATE_PARTIAL");
}
for (const width of [1440, 390])
  test(`playground: navigation aborts stream and discards key at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await controlledStream(page);
    const { errors } = await mock(page, configuration());
    await startStream(page);
    await menu(page, "Usage");
    await expect
      .poll(() => page.evaluate(() => window.__reviewCancels))
      .toBe(1);
    await menu(page, "Playground");
    await expect(page.locator("#playground-key")).toHaveCount(0);
    await expect(page.getByRole("log")).not.toContainText(
      "UNSAVED_PRIVATE_PARTIAL",
    );
    expect(await page.evaluate(() => window.__reviewSends.length)).toBe(1);
    expect(await page.evaluate(() => window.__reviewSends[0].credentials)).toBe(
      "omit",
    );
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth > innerWidth,
      ),
    ).toBe(false);
    expect(errors).toEqual([]);
  });

test("playground: logout and changed role/membership cannot recover a pending conversation", async ({
  page,
}) => {
  const config = configuration();
  await controlledStream(page);
  await mock(page, config, async (route, path) => {
    if (path !== "/logout") return false;
    Object.assign(config, {
      admin_role: "team_viewer",
      admin_user_id: "new-reader",
      viewer_team_ids: [fixtures.teams[1].id],
      can_manage: false,
      permissions: [
        "session:read",
        "config:read",
        "playground:use",
        "analytics:read",
      ],
    });
    config.features.playground_streaming = false;
    await route.fulfill({ json: {} });
    return true;
  });
  await startStream(page);
  await page.getByRole("button", { name: "Sign out", exact: true }).click();
  await expect.poll(() => page.evaluate(() => window.__reviewCancels)).toBe(1);
  await page
    .getByLabel("Console access token", { exact: true })
    .fill("synthetic-review-login");
  await page
    .getByRole("button", { name: "Open console", exact: false })
    .click();
  await menu(page, "Playground");
  await expect(page.locator("#playground-key")).toHaveCount(0);
  await expect(
    page.getByRole("checkbox", { name: "Stream text response" }),
  ).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText(
    "UNSAVED_PRIVATE_PARTIAL",
  );
  expect(await page.evaluate(() => window.__reviewSends.length)).toBe(1);
});

test("tag defaults: null blocks send; unknown/duplicate JSON reaches server intact with reviewed version", async ({
  page,
}) => {
  const writes = [];
  const { errors } = await mock(
    page,
    configuration(),
    async (route, path, req) => {
      if (path !== "/usage-tags" || req.method() === "GET") return false;
      writes.push(req.postData());
      await route.fulfill({
        status: 400,
        json: { error: { message: "Synthetic strict policy rejection" } },
      });
      return true;
    },
  );
  await menu(page, "Usage tags");
  await page
    .getByRole("button", { name: "Edit tag policy", exact: true })
    .click();
  const editor = page.getByLabel("Allowed values policy JSON", { exact: true });
  await expect(editor).toHaveValue(JSON.stringify(policy.effective, null, 2));
  await editor.fill("null");
  await page
    .getByRole("button", { name: "Save tag policy", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("requires a JSON object");
  expect(writes).toEqual([]);
  for (const draft of [
    '{"allowed_values":{"environment":["production"]},"defaults_by_team":{"team_generated":{"environment":"production","environment":"staging"}}}',
    '{"allowed_values":{"environment":["production"]},"defaults_by_team":null,"unknown":true}',
  ]) {
    await editor.fill(draft);
    await page
      .getByRole("button", { name: "Save tag policy", exact: true })
      .click();
    await expect(page.getByRole("alert")).toContainText(
      "Synthetic strict policy rejection",
    );
    await expect(editor).toHaveValue(draft);
    const raw = writes.at(-1);
    expect(raw).toContain(`"policy":${draft}`);
    expect(JSON.parse(raw)).toMatchObject({
      version: 17,
      expected_base_fingerprint: fingerprint,
    });
  }
  expect(writes).toHaveLength(2);
  expect(errors).toEqual([]);
});

for (const enabled of [false, true])
  test(`tag defaults: latent policy remains explicit when application is ${enabled ? "enabled" : "disabled"}`, async ({
    page,
  }) => {
    const config = configuration();
    config.features.usage_tag_defaults = enabled;
    const { requests, errors } = await mock(
      page,
      config,
      undefined,
      "#/usage_tags",
    );
    await openFold(page, "Tag policy and request metadata");
    await expect(page.locator(".usage-tag-facts")).toContainText(
      `Team defaults: ${enabled ? "Enabled" : "Disabled"}`,
    );
    await page
      .getByRole("button", { name: "Edit tag policy", exact: true })
      .click();
    await expect(page.getByLabel("Allowed values policy JSON")).toHaveValue(
      JSON.stringify(policy.effective, null, 2),
    );
    expect(requests.filter((r) => r.method !== "GET")).toEqual([]);
    expect(requests.filter((r) => r.path === "/teams")).toEqual([]);
    expect(errors).toEqual([]);
  });

test("entitlements: prompt right is selectable and serialized without inventing role/render rights", async ({
  page,
}) => {
  const catalog = {
    base_fingerprint: fingerprint,
    rights: ["mcp_execution", "exact_cache", "prompt_scoped_read"],
    plans: [
      {
        id: "review",
        name: "Review",
        rights: ["exact_cache"],
        disabled: false,
        source: "yaml",
        version: 4,
      },
    ],
    team_bindings: [],
  };
  let saved;
  const { errors } = await mock(
    page,
    configuration(),
    async (route, path, req) => {
      if (path === "/entitlements") {
        await route.fulfill({ json: catalog });
        return true;
      }
      if (path === "/entitlements/plans" && req.method() === "PUT") {
        saved = JSON.parse(req.postData());
        await route.fulfill({
          status: 409,
          json: { error: { message: "Synthetic version conflict" } },
        });
        return true;
      }
      return false;
    },
  );
  await menu(page, "Plans & entitlements");
  await page
    .locator('tr:has(strong[title="review"])')
    .getByRole("button", { name: /^Manage / })
    .click();
  await page
    .getByRole("button", { name: "Edit plan review", exact: true })
    .click();
  await page
    .getByRole("checkbox", { name: "prompt_scoped_read", exact: true })
    .check();
  await page.getByRole("button", { name: "Save plan", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText(
    "Synthetic version conflict",
  );
  expect(saved).toEqual({
    version: 4,
    base_fingerprint: fingerprint,
    plan: {
      id: "review",
      name: "Review",
      rights: ["exact_cache", "prompt_scoped_read"],
      disabled: false,
    },
  });
  await expect(
    page.getByRole("checkbox", { name: "prompt_scoped_read", exact: true }),
  ).toBeChecked();
  expect(errors).toEqual([]);
});

test("entitlements: operational flags cannot expose global taxonomy or commercial catalog to team roles", async ({
  page,
}) => {
  const config = configuration();
  Object.assign(config, {
    admin_role: "team_viewer",
    admin_user_id: "scoped-review",
    viewer_team_ids: [fixtures.teams[0].id],
    can_manage: false,
    permissions: [
      "session:read",
      "config:read",
      "analytics:read",
      "prompts:read",
    ],
  });
  const { requests, errors } = await mock(page, config);
  for (const label of ["Usage tags", "Plans & entitlements"])
    await expect(
      page
        .locator(".sidebar nav")
        .getByRole("button", { name: label, exact: true }),
    ).toHaveCount(0);
  await menu(page, "Prompt registry");
  await expect(
    page.getByRole("heading", { name: "Team templates", exact: true }),
  ).toBeVisible();
  for (const label of [
    "Create template",
    "Render prompt",
    "Save template",
    "Publish revision",
  ])
    await expect(
      page.getByRole("button", { name: label, exact: true }),
    ).toHaveCount(0);
  expect(
    requests.filter((r) => /usage-tags|entitlements/.test(r.path)),
  ).toEqual([]);
  expect(requests.filter((r) => r.method !== "GET")).toEqual([]);
  expect(errors).toEqual([]);
});

test("scoped prompt: enabling the plan ceiling invalidates pending pre-ceiling content", async ({
  page,
}) => {
  const config = configuration();
  Object.assign(config, {
    admin_role: "team_viewer",
    admin_user_id: "scoped-review",
    viewer_team_ids: [fixtures.teams[0].id],
    can_manage: false,
    permissions: [
      "session:read",
      "config:read",
      "analytics:read",
      "prompts:read",
    ],
  });
  config.features.prompt_entitlements = false;
  const entry = {
    id: "review-prompt",
    team: fixtures.teams[0].id,
    name: "Review prompt",
    description: "Synthetic",
    version: 1,
    current_revision: 1,
    published_revision: null,
    revision_count: 1,
    source: "console",
    declared: false,
    base_changed: false,
    base_fingerprint: "",
    disabled: false,
    deleted: false,
    owner_active: true,
  };
  let release,
    requested,
    finished,
    inventory = 0;
  const held = new Promise((resolve) => {
    release = resolve;
  });
  const entered = new Promise((resolve) => {
    requested = resolve;
  });
  const settled = new Promise((resolve) => {
    finished = resolve;
  });
  await mock(page, config, async (route, path) => {
    if (path === "/prompts") {
      inventory++;
      await route.fulfill({
        json: {
          items: inventory === 1 ? [entry] : [],
          has_more: false,
          next_offset: 0,
        },
      });
      return true;
    }
    if (path === "/prompts/review-prompt") {
      requested();
      await held;
      await route
        .fulfill({
          json: {
            entry,
            prompt: {
              id: entry.id,
              team: entry.team,
              name: entry.name,
              disabled: false,
              schema_profile: "flat_strings_v1",
              messages: [
                { role: "user", content: "PRE_CEILING_PRIVATE_CONTENT" },
              ],
              variables: null,
            },
          },
        })
        .catch(() => {});
      finished();
      return true;
    }
    if (path === "/prompts/review-prompt/versions") {
      await route.fulfill({ json: { entry, items: [] } });
      return true;
    }
    return false;
  });
  await menu(page, "Prompt registry");
  await page
    .getByRole("button", { name: "Review prompt", exact: true })
    .click();
  await entered;
  // A synthetic props update uses the owning React state queue. There is no
  // production refresh endpoint for this page; no test hook enters the bundle.
  // Locate by value shape rather than hook index or minified component name.
  await page.evaluate(() => {
    const node = document.querySelector(".content");
    const fiberName = Object.keys(node).find((name) =>
      name.startsWith("__reactFiber$"),
    );
    let fiber = node[fiberName];
    while (fiber) {
      let hook = fiber.memoizedState;
      while (hook && typeof hook === "object") {
        const value = hook.memoizedState;
        if (
          value?.features?.prompt_entitlements === false &&
          value?.admin_user_id === "scoped-review" &&
          hook.queue?.dispatch
        ) {
          hook.queue.dispatch({
            ...value,
            features: { ...value.features, prompt_entitlements: true },
          });
          return;
        }
        hook = hook.next;
      }
      fiber = fiber.return;
    }
    throw new Error("Synthetic config state update could not be installed");
  });
  await page.evaluate(
    () =>
      new Promise((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(resolve)),
      ),
  );
  release();
  await settled;
  await page.evaluate(
    () =>
      new Promise((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(resolve)),
      ),
  );
  await expect(page.locator("body")).not.toContainText(
    "PRE_CEILING_PRIVATE_CONTENT",
  );
  await expect(
    page.getByText("No active templates available to your teams.", {
      exact: true,
    }),
  ).toBeVisible();
});
