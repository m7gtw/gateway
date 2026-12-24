import { formDialog } from "./form-dialog.mjs";
import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect, endsOnPlantedDefect } from "./audited.mjs";
import { dropBaseFieldRule } from "./layout-probe.mjs";
import { controlHeight, fixtures } from "./fixtures.mjs";
import { scrollPageTop } from "./page-scroll.mjs";
const entry = {
  id: "support-text",
  team: "team-synthetic",
  name: "Support response",
  description: "Reviewed support text",
  version: 3,
  current_revision: 2,
  published_revision: 1,
  revision_count: 2,
  source: "console",
  declared: false,
  base_changed: false,
  base_fingerprint: "",
  disabled: false,
  deleted: false,
  owner_active: true,
};
const prompt = {
  id: entry.id,
  team: entry.team,
  name: entry.name,
  description: entry.description,
  disabled: false,
  schema_profile: "flat_strings_v1",
  messages: [{ role: "user", content: "Help {{input}}" }],
  variables: { input: { required: true, max_length: 8192 } },
};
const revision = {
  revision: 1,
  content_hash: "a".repeat(64),
  base_fingerprint: "",
  source: "console",
  created_at: "2026-10-23T12:00:00Z",
  actor: "synthetic-admin",
  request_id: "synthetic-request",
};
async function mock(
  page,
  {
    disabled = false,
    denied = false,
    empty = false,
    unavailable = false,
    management = true,
    render = true,
    delayDetail = false,
    evals = false,
    poisoned = false,
    typed = false,
    publishedTyped = typed,
    twins = false,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(parameterCatalog),
  };
  if (poisoned)
    config.infrastructure.parameter_catalog.parameters[99].default =
      "flat_strings_v1";
  config.features.prompt_registry = !disabled;
  config.features.prompt_management = management;
  config.features.prompt_render = render;
  config.features.prompt_json_schema = typed;
  const typedPrompt = {
    ...prompt,
    schema_profile: "json_schema_v1",
    variables: undefined,
    input_schema: {
      type: "object",
      properties: { input: { type: "number" } },
      required: ["input"],
      additionalProperties: false,
    },
  };
  const currentPrompt = typed ? typedPrompt : prompt;
  const publishedPrompt = publishedTyped ? typedPrompt : prompt;
  config.permissions.push("prompts:read", "prompts:manage", "prompts:render");
  if (evals) {
    config.features.evals = true;
    config.permissions.push("evals:read", "evals:manage");
  }
  let comments = [
    {
      id: "cm_1",
      content: "Keep the tone formal.",
      author: "ana",
      created_at: "2026-10-27T08:00:00Z",
    },
  ];
  if (denied) config.admin_role = "viewer";
  // twins: a second team holds the same prompt ID; each read names its team.
  const beta = {
    ...entry,
    team: "team-beta",
    name: "Beta support",
    version: 5,
  };
  const betaPrompt = { ...prompt, team: beta.team, name: beta.name };
  const owner = (team) => (twins && team === beta.team ? beta : entry);
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      url = new URL(request.url()),
      path = url.pathname.replace("/api/v1/admin", ""),
      team = url.searchParams.get("team");
    requests.push({
      path,
      team,
      method: request.method(),
      body: request.postDataJSON(),
      raw: request.postData(),
      csrf: request.headers()["x-csrf-token"],
    });
    if (path === "/prompts")
      return route.fulfill(
        unavailable
          ? {
              status: 503,
              json: { error: { message: "Synthetic store unavailable" } },
            }
          : {
              json: {
                items: empty ? [] : twins ? [entry, beta] : [entry],
                has_more: false,
                next_offset: 0,
              },
            },
      );
    if (twins && path.startsWith(`/prompts/${entry.id}`) && !team)
      return route.fulfill({
        status: 409,
        json: {
          error: {
            code: "prompt_ambiguous",
            message: "Several teams hold this prompt ID; pass team",
          },
        },
      });
    if (
      path === `/prompts/${entry.id}` &&
      request.method() === "PUT" &&
      (twins || typed)
    )
      return route.fulfill({ json: { version: owner(team).version + 1 } });
    if (path === `/prompts/${entry.id}` && request.method() === "GET") {
      if (delayDetail) await new Promise((resolve) => setTimeout(resolve, 300));
      return route.fulfill({
        json: {
          entry: owner(team),
          prompt: owner(team) === beta ? betaPrompt : currentPrompt,
          published_revision: 1,
        },
      });
    }
    if (path.endsWith("/versions/1"))
      return route.fulfill({
        json: {
          ...revision,
          prompt: owner(team) === beta ? betaPrompt : publishedPrompt,
        },
      });
    if (path.endsWith("/versions"))
      return route.fulfill({ json: { items: [revision], entry: owner(team) } });
    if (path.endsWith("/render"))
      return route.fulfill({
        json: {
          id: entry.id,
          revision: 1,
          messages: [
            {
              role: "user",
              content: "Help synthetic <script>literal</script>",
            },
          ],
        },
      });
    if (path === "/evals/comments" && request.method() === "GET")
      return route.fulfill({ json: { data: comments } });
    if (path === "/evals/mentionable")
      return route.fulfill({
        json: {
          data: [
            { id: "usr_" + "a".repeat(32), name: "Ana Souza" },
            { id: "usr_" + "b".repeat(32), name: "Bruno" },
          ],
        },
      });
    if (path === "/evals/comments") {
      comments = [
        ...comments,
        {
          id: "cm_2",
          content: request.postDataJSON().content,
          author: "me",
          created_at: "2026-10-27T09:00:00Z",
        },
      ];
      return route.fulfill({ status: 201, json: comments.at(-1) });
    }
    if (path.startsWith("/evals/comments/")) {
      comments = comments.filter((c) => !path.endsWith(c.id));
      return route.fulfill({ status: 204, body: "" });
    }
    if (request.method() !== "GET")
      return route.fulfill({
        status: 409,
        json: {
          error: {
            message: "Synthetic version conflict; refresh before retrying",
          },
        },
      });
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/teams"
              ? { data: fixtures.teams }
              : { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await expect(page.locator(".content h1")).toBeVisible();
  return requests;
}
async function navigate(page) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  const mobile = await toggle.isVisible();
  if (mobile) await toggle.click();
  await page
    .getByRole("button", { name: "Prompt registry", exact: true })
    .click();
  if (mobile)
    await expect
      .poll(
        async () =>
          (await page.locator(".sidebar").boundingBox()).x +
          (await page.locator(".sidebar").boundingBox()).width,
      )
      .toBeLessThanOrEqual(1);
  await expect(
    page.getByRole("heading", { name: "Prompt registry", exact: true }),
  ).toBeVisible();
}
async function select(page) {
  await page.locator(".prompt-rows .identity-row > div > button").click();
  await expect(
    page.getByRole("button", { name: /(?:Edit|View) prompt draft/ }),
  ).toBeVisible();
}
async function editDraft(page) {
  await page
    .getByRole("button", { name: "Edit prompt draft", exact: true })
    .click();
  return formDialog(page, "Edit prompt draft");
}
async function closeDraft(page) {
  await formDialog(page, /^(Edit|View) prompt draft$/)
    .getByRole("button", { name: "Close", exact: true })
    .click();
}
for (const width of [1440, 1024, 390])
  test(`prompt layout, editor and preview have dark bounded controls at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await mock(page);
    await navigate(page);
    await select(page);
    await page
      .getByRole("button", { name: "Inspect revision 1", exact: true })
      .click();
    await expect(
      page.getByRole("heading", { name: "Reviewed revision 1" }),
    ).toBeVisible();
    await editDraft(page);
    const styles = await page
      .locator(
        ".prompts-page input:not([type=checkbox]), .prompts-page textarea",
      )
      .evaluateAll((elements) =>
        elements.map((e) => {
          const s = getComputedStyle(e),
            r = e.getBoundingClientRect();
          return {
            background: s.backgroundColor,
            color: s.color,
            radius: parseFloat(s.borderRadius),
            padding: parseFloat(s.paddingLeft),
            height: r.height,
            border: s.borderTopStyle,
          };
        }),
      );
    for (const style of styles) {
      expect(style.background).toBe("rgb(12, 24, 35)");
      expect(style.color).toBe("rgb(244, 248, 251)");
      expect(style.radius).toBeGreaterThanOrEqual(8);
      expect(style.padding).toBeGreaterThanOrEqual(10);
      expect(style.height).toBeGreaterThanOrEqual(await controlHeight(page));
      expect(style.border).toBe("solid");
    }
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    await scrollPageTop(page);
    await page.screenshot({
      path: `test-results/prompts-${width}.png`,
      fullPage: true,
    });
  });
test("published preview is version guarded, literal, no inference or browser storage; invalid vars stay local", async ({
  page,
}) => {
  const requests = await mock(page);
  await navigate(page);
  await select(page);
  await page.getByLabel("Preview variables JSON").fill('{"input":null}');
  await page.getByRole("button", { name: "Render published prompt" }).click();
  await expect(page.getByRole("alert")).toContainText("only strings");
  expect(requests.filter((r) => r.path.endsWith("/render"))).toHaveLength(0);
  await page.getByLabel("Preview variables JSON").fill('{"input":"synthetic"}');
  await page.getByRole("button", { name: "Render published prompt" }).click();
  await expect(page.locator(".prompt-preview-result pre")).toHaveText(
    "Help synthetic <script>literal</script>",
  );
  const render = requests.find((r) => r.path.endsWith("/render"));
  expect(render.body).toEqual({
    version: 3,
    expected_base_fingerprint: "",
    variables: { input: "synthetic" },
  });
  expect(render.csrf).toBe("synthetic-csrf");
  expect(
    await page.evaluate(() =>
      JSON.stringify({ ...localStorage, ...sessionStorage }),
    ),
  ).not.toContain("synthetic");
  expect(requests.some((r) => r.path.includes("/v1/chat"))).toBe(false);
});
test("two teams with one prompt ID: each opens, inspects and saves its own", async ({
  page,
}) => {
  const requests = await mock(page, { twins: true });
  await navigate(page);
  const items = page.locator(".prompt-rows .identity-row > div > button");
  await expect(items).toHaveCount(2);
  await items.nth(1).click();
  let draft = await editDraft(page);
  await expect(draft.getByLabel("Name", { exact: true })).toHaveValue(
    "Beta support",
  );
  await expect(draft.getByLabel("Owner team ID", { exact: true })).toHaveValue(
    "team-beta",
  );
  await closeDraft(page);
  await expect(items.nth(1)).toHaveAttribute("aria-current", "true");
  await expect(items.nth(0)).not.toHaveAttribute("aria-current", "true");
  await page
    .getByRole("button", { name: "Inspect revision 1", exact: true })
    .click();
  await expect(
    page.getByRole("heading", { name: "Reviewed revision 1" }),
  ).toBeVisible();
  draft = await editDraft(page);
  await draft.getByLabel("Name", { exact: true }).fill("Beta edited");
  await page.getByRole("button", { name: "Save draft revision" }).click();
  await expect
    .poll(() =>
      requests.some(
        (r) => r.method === "PUT" && r.path.startsWith(`/prompts/${entry.id}`),
      ),
    )
    .toBe(true);
  const one = requests.filter((r) => r.path.startsWith(`/prompts/${entry.id}`));
  // Every read and write of the prompt named its team; none was ambiguous.
  expect(one.length).toBeGreaterThan(3);
  expect(one.every((r) => r.team === "team-beta")).toBe(true);
  const write = one.find((r) => r.method === "PUT");
  expect(write.body.prompt.team).toBe("team-beta");
  expect(write.body.version).toBe(5);
  await items.nth(0).click();
  const first = await editDraft(page);
  await expect(first.getByLabel("Name", { exact: true })).toHaveValue(
    entry.name,
  );
  await expect
    .poll(() =>
      requests.some(
        (r) =>
          r.method === "GET" &&
          r.path === `/prompts/${entry.id}` &&
          r.team === entry.team,
      ),
    )
    .toBe(true);
});
test("a link to a prompt names its team and opens that team's prompt", async ({
  page,
}) => {
  const requests = await mock(page, { twins: true });
  await page.goto(`/ui/#/prompts?id=${entry.id}&team=team-beta&revision=1`);
  await editDraft(page);
  await expect(page.getByLabel("Name", { exact: true })).toHaveValue(
    "Beta support",
  );
  expect(
    requests
      .filter((r) => r.path.startsWith(`/prompts/${entry.id}`))
      .every((r) => r.team === "team-beta"),
  ).toBe(true);
});
test("save draft sends native schema, owner immutable and version conflict is visible", async ({
  page,
}) => {
  const requests = await mock(page);
  await navigate(page);
  await select(page);
  await editDraft(page);
  await expect(
    page.getByLabel("Owner team ID", { exact: true }),
  ).toBeDisabled();
  await page.getByLabel("Name", { exact: true }).fill("Edited draft");
  await page.getByRole("button", { name: "Save draft revision" }).click();
  await expect(page.getByRole("alert").first()).toContainText(
    "version conflict",
  );
  const write = requests.find((r) => r.method === "PUT");
  expect(write.body.version).toBe(3);
  expect(write.body.prompt.team).toBe(entry.team);
  expect(write.body.prompt.schema_profile).toBe("flat_strings_v1");
  expect(write.csrf).toBe("synthetic-csrf");
});
test("disabled, denied, empty and unavailable never invent prompt content", async ({
  page,
}) => {
  for (const options of [
    { disabled: true },
    { denied: true },
    { empty: true },
    { unavailable: true },
  ]) {
    const requests = await mock(page, options);
    if (options.disabled || options.denied) {
      await expect(
        page.getByRole("button", { name: "Prompt registry", exact: true }),
      ).toHaveCount(0);
      expect(requests.some((r) => r.path.startsWith("/prompts"))).toBe(false);
      await page.unrouteAll({ behavior: "wait" });
      continue;
    }
    await navigate(page);
    if (options.empty)
      await expect(page.getByText(/No templates on this page/)).toBeVisible();
    else
      await expect(page.getByRole("alert")).toContainText(
        "Synthetic store unavailable",
      );
    await page.unrouteAll({ behavior: "wait" });
  }
});
test("read only feature profile hides mutations and disabled render sends no request", async ({
  page,
}) => {
  const requests = await mock(page, { management: false, render: false });
  await navigate(page);
  await select(page);
  await expect(
    page.getByRole("button", { name: "Save draft revision" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "New prompt", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByText("The prompt_render feature is disabled."),
  ).toBeVisible();
  expect(requests.some((r) => r.method !== "GET")).toBe(false);
});
test("a prompt keeps a comment thread in its team, and only with evals on", async ({
  page,
}) => {
  await mock(page);
  await navigate(page);
  await select(page);
  await expect(page.getByRole("region", { name: "Comments" })).toHaveCount(0);
  await page.unrouteAll();
  const requests = await mock(page, { evals: true });
  await navigate(page);
  await select(page);
  const thread = page.getByRole("region", { name: "Comments" });
  await expect(thread).toContainText("Keep the tone formal.");
  expect(
    requests.find((r) => r.path === "/evals/comments" && r.method === "GET"),
  ).toBeTruthy();
  await thread.getByLabel("New comment").fill("Published v1 reads well.");
  await thread.getByLabel("New comment").press("Control+Enter");
  await expect(thread).toContainText("Published v1 reads well.");
  const sent = requests.find(
    (r) => r.path === "/evals/comments" && r.method === "POST",
  );
  expect(sent.body).toEqual({
    team_id: "team-synthetic",
    target_type: "prompt",
    target_id: "support-text",
    content: "Published v1 reads well.",
  });
  expect(sent.csrf).toBe("synthetic-csrf");
  await thread.getByRole("button", { name: "Delete comment by ana" }).click();
  await expect(thread).not.toContainText("Keep the tone formal.");
});

test("@ in a comment lists who can read the thread and writes a mention token", async ({
  page,
}) => {
  // A slow frame, as under load, lands while the reviewer keeps typing:
  // the caret must not wait for one (the gate saw "e?ton").
  await page.addInitScript(() => {
    window.requestAnimationFrame = (cb) => setTimeout(() => cb(0), 250);
  });
  const requests = await mock(page, { evals: true });
  await navigate(page);
  await select(page);
  const thread = page.getByRole("region", { name: "Comments" });
  const box = thread.getByLabel("New comment");
  await box.fill("Please check @br");
  const people = page.getByRole("listbox", { name: "People" });
  await expect(people.getByRole("option")).toHaveText(["Bruno"]);
  await box.press("Backspace");
  await box.press("Backspace");
  await expect(people.getByRole("option")).toHaveCount(2);
  await box.press("ArrowDown");
  await box.press("ArrowDown");
  await box.press("Enter");
  await expect(people).toHaveCount(0);
  await expect(box).toHaveValue(
    `Please check @[Ana Souza](user:usr_${"a".repeat(32)}) `,
  );
  // Typing right after choosing keeps going after the token.
  await box.pressSequentially("tone?", { delay: 100 });
  await box.press("Control+Enter");
  const mentioned = thread.locator(".mention");
  await expect(mentioned).toHaveText("@Ana Souza");
  await expect(thread).not.toContainText("user:usr_");
  const asked = requests.find((r) => r.path === "/evals/mentionable");
  expect(asked).toBeTruthy();
  const sent = requests.find(
    (r) => r.path === "/evals/comments" && r.method === "POST",
  );
  expect(sent.body.content).toBe(
    `Please check @[Ana Souza](user:usr_${"a".repeat(32)}) tone?`,
  );
});

test("comments render Markdown as elements, never as HTML", async ({
  page,
}) => {
  await mock(page, { evals: true });
  await navigate(page);
  await select(page);
  const thread = page.getByRole("region", { name: "Comments" });
  const box = thread.getByLabel("New comment");
  await box.fill(
    "**Tone** is *off*\n- use `formal`\n- see [guide](https://docs.example/tone)\n[bad](javascript:alert(1)) <img src=x onerror=alert(1)>",
  );
  await box.press("Control+Enter");
  const body = thread.locator(".comment-body").last();
  await expect(body.locator("strong")).toHaveText("Tone");
  await expect(body.locator("em")).toHaveText("off");
  await expect(body.locator("li")).toHaveCount(2);
  // A list item of the comment does not take the thread's separator.
  await expect(body.locator("li").first()).toHaveCSS(
    "border-bottom-width",
    "0px",
  );
  await expect(body.locator("code")).toHaveText("formal");
  const link = body.getByRole("link", { name: "guide" });
  await expect(link).toHaveAttribute("href", "https://docs.example/tone");
  await expect(link).toHaveAttribute("rel", "noopener noreferrer");
  await expect(body.getByRole("link")).toHaveCount(1);
  await expect(body.locator("img")).toHaveCount(0);
  await expect(body).toContainText("[bad](javascript:alert(1)) <img");
});

test("late detail response cannot overwrite new prompt editor", async ({
  page,
}) => {
  await mock(page, { delayDetail: true });
  await navigate(page);
  await page.locator(".prompt-rows .identity-row > div > button").click();
  await page.getByRole("button", { name: "New prompt", exact: true }).click();
  await expect(
    page.getByRole("dialog", { name: "New prompt", exact: true }),
  ).toBeVisible();
  await page.waitForTimeout(400);
  await expect(page.getByLabel("Prompt ID", { exact: true })).toHaveValue("");
  await expect(page.getByLabel("Name", { exact: true })).toHaveValue("");
});
test("inverse removal of prompt control styles is detectable", async ({
  page,
}) => {
  await mock(page);
  await navigate(page);
  await select(page);
  await editDraft(page);
  await endsOnPlantedDefect(page);
  await page.evaluate(() => {
    for (const sheet of document.styleSheets) {
      try {
        for (let i = sheet.cssRules.length - 1; i >= 0; i--) {
          const rule = sheet.cssRules[i];
          if (rule.selectorText?.includes(".prompts-page input:not"))
            sheet.deleteRule(i);
        }
      } catch {}
    }
  });
  // The base rule every field starts from goes too.
  await dropBaseFieldRule(page);
  expect(
    await page
      .getByLabel("Name", { exact: true })
      .evaluate((e) => getComputedStyle(e).backgroundColor),
  ).not.toBe("rgb(12, 24, 35)");
});

test("V11 malformed prompt profile leaves authorized reads but disables creation", async ({
  page,
}) => {
  const requests = await mock(page, { poisoned: true });
  await navigate(page);
  await expect(
    page.getByText("Support response", { exact: true }).first(),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "New prompt", exact: true }),
  ).toHaveCount(0);
  expect(requests.some((r) => r.method !== "GET")).toBe(false);
});

test("typed schema and preview preserve raw numeric tokens until authoritative server validation", async ({
  page,
}) => {
  const requests = await mock(page, { typed: true });
  await navigate(page);
  await select(page);
  const draft = await editDraft(page);
  const schema =
    '{"type":"object","properties":{"input":{"type":"number","maximum":9007199254740993}},"additionalProperties":false}';
  await expect(draft.getByLabel("Schema profile")).toHaveValue(
    "json_schema_v1",
  );
  await draft.getByLabel("Input schema JSON").fill(schema);
  await draft.getByRole("button", { name: "Save draft revision" }).click();
  await expect(draft).toHaveCount(0);
  await expect
    .poll(() => requests.filter((r) => r.method === "PUT").length)
    .toBe(1);
  expect(requests.find((r) => r.method === "PUT").raw).toContain(
    "9007199254740993",
  );
  await page
    .getByLabel("Preview variables JSON")
    .fill('{"input":0.10000000000000001}');
  await page.getByRole("button", { name: "Render published prompt" }).click();
  await expect
    .poll(() => requests.filter((r) => r.path.endsWith("/render")).length)
    .toBe(1);
  expect(requests.find((r) => r.path.endsWith("/render")).raw).toContain(
    "0.10000000000000001",
  );
  expect(
    await page.evaluate(() =>
      JSON.stringify({ ...localStorage, ...sessionStorage }),
    ),
  ).not.toContain("0.10000000000000001");
});
test("typed draft does not replace the published string-only preview profile", async ({
  page,
}) => {
  const requests = await mock(page, { typed: true, publishedTyped: false });
  await navigate(page);
  await select(page);
  await page.getByLabel("Preview variables JSON").fill('{"input":3}');
  await page.getByRole("button", { name: "Render published prompt" }).click();
  await expect(page.getByRole("alert")).toContainText("only strings");
  expect(requests.filter((r) => r.path.endsWith("/render"))).toHaveLength(0);
});
test("typed publication remains unavailable when its operational flag is off", async ({
  page,
}) => {
  const requests = await mock(page, { typed: false, publishedTyped: true });
  await navigate(page);
  await select(page);
  await expect(page.getByRole("alert")).toContainText("prompt_json_schema");
  await expect(page.getByLabel("Preview variables JSON")).toHaveCount(0);
  expect(requests.filter((r) => r.path.endsWith("/render"))).toHaveLength(0);
});

for (const width of [1440, 390])
  test(`typed schema editor and published preview stay bounded at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await mock(page, { typed: true });
    await navigate(page);
    await select(page);
    await expect(page.getByLabel("Preview variables JSON")).toBeVisible();
    await editDraft(page);
    await expect(page.getByLabel("Input schema JSON")).toBeVisible();
    await expect(page.getByLabel("Schema profile")).toHaveValue(
      "json_schema_v1",
    );
    const style = await page.getByLabel("Schema profile").evaluate((e) => ({
      background: getComputedStyle(e).backgroundColor,
      height: e.getBoundingClientRect().height,
    }));
    expect(style.background).toBe("rgb(12, 24, 35)");
    expect(style.height).toBeGreaterThanOrEqual(await controlHeight(page));
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `test-results/prompts-typed-${width}.png`,
      fullPage: true,
    });
  });
