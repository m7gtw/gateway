import { test, expect } from "./audited.mjs";
import {
  chatAnswer,
  choosePlaygroundWorkspace,
  noHorizontalScroll,
  openPlayground,
} from "./playground-helpers.mjs";

// Revisions of one prompt side by
// side, an experiment started from a variant, and a
// trace's request reopened with its template and variables.
const features = {
  playground_prompts: true,
  playground_prompt_variants: true,
  prompt_registry: true,
  prompt_scoped_read: true,
  prompt_tracking: true,
  evals: true,
  playground_message_cost: true,
};
const template = (rev) => ({
  revision: rev,
  prompt: {
    id: "greet",
    messages: [
      { role: "system", content: `You greet people (r${rev}).` },
      { role: "user", content: "Say hi to {{name}}" },
    ],
    variables: { name: { required: true, max_length: 40 } },
  },
});
function admin(renders, reads) {
  return ({ path, req }) => {
    if (path === "/prompts")
      return {
        json: {
          items: [
            {
              id: "greet",
              name: "Greeting",
              team: "team-a",
              current_revision: 3,
              published_revision: 2,
            },
          ],
        },
      };
    if (path === "/prompts/greet/versions")
      return {
        json: { items: [{ revision: 1 }, { revision: 2 }, { revision: 3 }] },
      };
    const read = /^\/prompts\/greet\/versions\/(\d)$/.exec(path);
    if (read) return { json: template(Number(read[1])) };
    const render = /^\/prompts\/greet\/versions\/(\d)\/render$/.exec(path);
    if (render) {
      const rev = Number(render[1]);
      const body = req.postDataJSON();
      renders.push({ rev, body, csrf: req.headers()["x-csrf-token"] });
      return {
        json: {
          id: "greet",
          team: "team-a",
          revision: rev,
          content_hash: "h" + rev,
          messages: [
            { role: "system", content: `You greet people (r${rev}).` },
            { role: "user", content: `Say hi to ${body.variables.name}` },
          ],
        },
      };
    }
    if (path === "/prompts/greet/requests/req-old/variables") {
      reads.push(path);
      return {
        json: {
          prompt_id: "greet",
          revision: 3,
          source: "rendered",
          team: "team-a",
          request_id: "req-old",
          variables: { name: "Bea" },
        },
      };
    }
  };
}
const bearer = ({ path, headers }) =>
  path === "/v1/chat/completions"
    ? chatAnswer(
        `Hello from r${headers["x-gateway-prompt-revision"]}`,
        {},
        {
          "X-Request-Id": `req-r${headers["x-gateway-prompt-revision"]}`,
          "X-Gateway-Cost-USD":
            headers["x-gateway-prompt-revision"] === "3" ? "0.0003" : "0.0002",
        },
      )
    : undefined;

for (const width of [1440, 390])
  test(`two revisions run side by side, each declared, with an experiment link at ${width}px`, async ({
    page,
  }) => {
    const renders = [];
    const { calls } = await openPlayground(page, {
      width,
      features,
      admin: admin(renders, []),
      permissions: ["prompts:read", "evals:manage"],
      bearer,
    });
    await choosePlaygroundWorkspace(page, "Prompt variants");
    await page.getByRole("button", { name: "Load prompts" }).click();
    const first = page.getByLabel("Revision of variant 1");
    const second = page.getByLabel("Revision of variant 2");
    await expect(first).toHaveValue("2");
    await expect(second).toHaveValue("3");
    await page.getByLabel("name (required)").fill("Ana");
    await page.getByLabel("Model alias of variant 2").fill("chat-b");
    await page.getByRole("button", { name: "Run variants" }).click();
    const v1 = page.getByRole("region", { name: "Variant 1" });
    const v2 = page.getByRole("region", { name: "Variant 2" });
    await expect(v1).toContainText("Hello from r2");
    await expect(v2).toContainText("Hello from r3");
    // Each variant is its own request with its own cost.
    await expect(v1.locator(".compare-metrics")).toContainText("Cost");
    await expect(v2.locator(".compare-metrics")).toContainText("Cost");
    // The session rendered both revisions, the draft too, with its CSRF
    // token; each request declared its own revision.
    expect(renders.map((r) => r.rev).sort()).toEqual([2, 3]);
    expect(renders.every((r) => r.csrf === "synthetic-csrf")).toBe(true);
    expect(renders[0].body).toEqual({ variables: { name: "Ana" } });
    const chats = calls.filter((c) => c.path === "/v1/chat/completions");
    expect(
      chats
        .map((c) => [
          c.headers["x-gateway-prompt-id"],
          c.headers["x-gateway-prompt-revision"],
          c.body.model,
        ])
        .sort(),
    ).toEqual([
      ["greet", "2", "chat-a"],
      ["greet", "3", "chat-b"],
    ]);
    const r3 = chats.find(
      (c) => c.headers["x-gateway-prompt-revision"] === "3",
    );
    expect(r3.body.messages).toEqual([
      { role: "system", content: "You greet people (r3)." },
      { role: "user", content: "Say hi to Ana" },
    ]);
    const link = v2.getByRole("link", { name: "Run experiment" });
    const href = await link.getAttribute("href");
    const q = new URLSearchParams(href.slice("#/evals?".length));
    expect(Object.fromEntries(q)).toEqual({
      tab: "experiments",
      prompt_id: "greet",
      prompt_revision: "3",
      team: "team-a",
      model: "chat-b",
    });
    await noHorizontalScroll(page);
    await page.screenshot({
      path: `test-results/playground-prompt-variants-${width}.png`,
      fullPage: true,
    });
  });

for (const width of [1440, 390])
  test(`a trace's request reopens with its revision and variables at ${width}px`, async ({
    page,
  }) => {
    const renders = [];
    const reads = [];
    await openPlayground(page, {
      width,
      features,
      admin: (input) =>
        input.path === "/playground/v1/chat/completions"
          ? bearer({
              path: "/v1/chat/completions",
              headers: input.req.headers(),
            })
          : admin(renders, reads)(input),
      permissions: ["prompts:read"],
      bearer,
      key: "",
    });
    // Hold the team catalog until the replay has read the captured
    // variables, so it cannot pick its initial model from the first render.
    const catalog = Promise.withResolvers();
    await page.route("**/api/v1/admin/playground/catalog", async (route) => {
      await catalog.promise;
      await route.fallback();
    });
    try {
      // Reload the document so the one-use URL reaches the bootstrap.
      await page.goto("about:blank");
      await page.goto(
        "/ui/#/playground?prompt=greet&revision=3&request=req-old",
      );
      await expect(
        page.getByRole("tab", { name: "Prompts", exact: true }),
      ).toHaveAttribute("aria-selected", "true");
      await expect(page.getByLabel("Revision of variant 1")).toHaveValue("3");
      await expect(page.getByLabel("name (required)")).toHaveValue("Bea");
      await expect(
        page.getByText(
          "Reopened request req-old at revision 3 with the variables it sent. The read was audited.",
        ),
      ).toBeVisible();
      expect(reads).toHaveLength(1);
    } finally {
      catalog.resolve();
    }
    await expect(page.getByLabel("Model alias of variant 1")).toHaveValue(
      "chat-a",
    );
    // Without evals:manage, no experiment link; a run still declares.
    await page.getByRole("button", { name: "Run variants" }).click();
    await expect(page.getByRole("region", { name: "Variant 1" })).toContainText(
      "Hello from r3",
    );
    await expect(
      page.getByRole("link", { name: "Run experiment" }),
    ).toHaveCount(0);
    await noHorizontalScroll(page);
  });

test("the tab is absent with the flag off", async ({ page }) => {
  await openPlayground(page, {
    features: { ...features, playground_prompt_variants: false },
    admin: admin([], []),
    permissions: ["prompts:read"],
  });
  await expect(
    page.getByRole("tab", { name: "Compare", exact: true }),
  ).toBeVisible();
  await expect(
    page.locator("summary").filter({ hasText: /^Compare prompt revisions$/ }),
  ).toHaveCount(0);
});
