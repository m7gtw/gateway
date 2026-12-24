import { formDialog } from "./form-dialog.mjs";
import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

// One unbreakable token, as a logged prompt or a source model ID can be.
const longWord = "zorblat" + "x".repeat(140);
const longID = "published-" + "identifier".repeat(12);

function rankings() {
  const rows = [
    ["frontier-upstream", "Frontier", "150", "146", "154"],
    [longID, "Long published model", "131", "128", "134"],
    ["big-upstream", "Big", "130", "127", "133"],
    ["small-upstream", "Small", "100", "98", "102"],
  ];
  return {
    source: "epoch_eci",
    source_url: "https://epoch.ai/eci",
    data_url: "https://epoch.ai/data/benchmark_data.zip",
    license: "CC BY 4.0",
    license_url: "https://creativecommons.org/licenses/by/4.0/",
    attribution: "Epoch AI — Epoch Capabilities Index",
    method: "Composite general capability index",
    window: "Cumulative source snapshot",
    unit: "eci_points",
    data_sha256: "b".repeat(64),
    fetched_at: "2026-11-06T12:00:00Z",
    stale: false,
    warnings: [],
    models: rows.map(([model, name, score, ci_low, ci_high], i) => ({
      rank: i + 1,
      model,
      name,
      organization: "Lab",
      score,
      ci_low,
      ci_high,
      source_date: "2026-01-01",
    })),
  };
}

const sample = {
  from: "2026-12-04T00:00:00Z",
  to: "2026-12-11T00:00:00Z",
  limit: 200,
  records: 9,
  read: 8,
  unreadable: 1,
  truncated: false,
};

async function open(page, { width, semantic = false, tuning = true } = {}) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(catalog),
  };
  Object.assign(config.features, {
    auto_routing: true,
    auto_route_tuning: tuning,
    content_capture: true,
    model_rankings: true,
    external_model_catalog: true,
  });
  const base = config.models[0];
  const alias = (id, capabilities = ["chat"]) => ({
    ...structuredClone(base),
    id,
    capabilities,
    targets: [{ provider: base.targets[0].provider, model: id + "-upstream" }],
  });
  config.models = [
    {
      ...structuredClone(base),
      id: "smart",
      capabilities: ["chat"],
      targets: [],
      auto_route: semantic
        ? {
            embedding_model: "embed",
            default: "small",
            routes: [
              {
                name: "billing",
                target: "big",
                threshold: 0.6,
                utterances: ["where is my invoice"],
              },
            ],
          }
        : {
            strategy: "complexity",
            default: "small",
            tiers: { simple: "small", complex: "big" },
            classifier: { mode: "model", model: "judge" },
          },
    },
    alias("small"),
    alias("big"),
    alias("frontier"),
    alias("judge"),
    alias("embed", ["embeddings"]),
  ];
  const calls = [],
    errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    calls.push({ path, method: req.method(), body: req.postDataJSON() });
    if (path === "/auto-routes/tuning/suggest")
      return route.fulfill({
        json: semantic
          ? {
              model: "smart",
              strategy: "semantic",
              sample,
              summary: {
                matched: 4,
                default: 4,
                near_miss: 3,
                agrees_with_log: 8,
              },
              suggestions: [
                {
                  kind: "utterance",
                  reason: "weak_match",
                  route: "billing",
                  text: "refund for order " + longWord,
                  requests: 3,
                  score: 0.55,
                  threshold: 0.6,
                },
              ],
            }
          : {
              model: "smart",
              strategy: "complexity",
              sample,
              summary: {
                classifier_decided: 8,
                different_tier: 3,
                keyword_rule: 0,
                no_evidence: 5,
              },
              suggestions: [
                {
                  kind: "keyword_rule",
                  reason: "different_tier",
                  tier: "complex",
                  keyword: longWord,
                  requests: 3,
                  precision: 1,
                },
              ],
            },
      });
    if (path === "/auto-routes/tuning/replay")
      return route.fulfill({
        json: {
          model: "smart",
          strategy: semantic ? "semantic" : "complexity",
          sample,
          replayed: 8,
          moved: 3,
          agrees_with_log: 8,
          moves: [
            {
              from_route: semantic ? "default" : "simple",
              from_target: "small",
              to_route: semantic ? "billing" : "complex",
              to_target: "big",
              requests: 3,
              priced_requests: 2,
              cost_before_usd: 0.004,
              cost_after_usd: 0.04,
              request_ids: ["req-1", "req-2", "req-3"],
            },
          ],
          cost: {
            before_usd: 0.05,
            after_usd: 0.086,
            delta_usd: 0.036,
            priced_requests: 7,
            unpriced_requests: 1,
          },
          notes: {
            classifier_not_called: 2,
            prompts_not_embedded: 0,
            utterances_not_embedded: semantic ? ["typed by hand"] : [],
            prices_unavailable: false,
          },
        },
      });
    if (req.method() !== "GET")
      return route.fulfill({
        status: 409,
        json: { error: { message: "Synthetic conflict" } },
      });
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/catalog/models"
              ? fixtures.catalog
              : path === "/teams"
                ? { data: fixtures.teams }
                : path === "/model-rankings"
                  ? rankings()
                  : { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/#/models");
  await page.locator(".app-shell").waitFor();
  await editModel(page, "smart");
  await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Auto routing");
  return { calls, errors, config };
}

const fits = (page, selector) =>
  expect
    .poll(() =>
      page
        .locator(selector)
        .first()
        .evaluate((e) => e.scrollWidth <= e.clientWidth + 1),
    )
    .toBe(true);

async function save(page, calls) {
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  await expect(page.locator(".form-error").last()).toContainText(
    "Synthetic conflict",
  );
  return calls.findLast((c) => c.method === "PUT").body.model;
}

for (const width of [1440, 390])
  test(`a suggested keyword is added to the draft and replayed at ${width}px`, async ({
    page,
  }) => {
    const { calls, errors } = await open(page, { width });
    const tuning = page.getByRole("group", {
      name: "Tune from logged prompts",
      exact: true,
    });
    await expect(tuning).toContainText("Nothing changes until you save");
    // A complexity run calls nothing, so it asks for no team to bill.
    await expect(tuning.getByLabel(/Team billed/)).toHaveCount(0);
    await tuning.getByRole("button", { name: "Suggest changes" }).click();
    const suggestions = tuning.getByRole("region", {
      name: "Tuning suggestions",
    });
    await expect(suggestions).toContainText(
      "8 of 9 captured requests read (1 this session may not read).",
    );
    await expect(suggestions).toContainText("Keyword for the complex tier");
    await expect(suggestions).toContainText("100% of the sample");
    await fits(page, "dialog[open]");
    await fits(page, "html");
    await suggestions.getByRole("button", { name: "Add to draft" }).click();
    await expect(
      suggestions.getByRole("button", { name: "Added to draft" }),
    ).toBeDisabled();
    await tuning
      .getByRole("button", { name: "Replay with this draft" })
      .click();
    const replay = tuning.getByRole("region", { name: "Impact replay" });
    await expect(replay).toContainText(
      "3 of 8 replayed requests would be served by another alias.",
    );
    await expect(replay).toContainText("$0.0500 now, $0.0860 with the draft");
    await expect(replay).toContainText("1 requests have no tokens or no price");
    await expect(replay).toContainText("simple (small) → complex (big)");
    await expect(replay).toContainText(
      "3 requests · $0.0040 now, $0.0400 with the draft (2 of them priced)",
    );
    await expect(replay).toContainText(
      "2 requests would go to the classifier under the draft",
    );
    await fits(page, "dialog[open]");
    await fits(page, "html");
    const suggest = calls.find((c) => c.path === "/auto-routes/tuning/suggest"),
      replayed = calls.find((c) => c.path === "/auto-routes/tuning/replay");
    expect(suggest.body.model).toBe("smart");
    expect(suggest.body.limit).toBe(200);
    expect(suggest.body.draft).toBeUndefined();
    // The replay reads the window the suggestions came from, under the
    // draft that now holds the keyword.
    expect(replayed.body.from).toBe(suggest.body.from);
    expect(replayed.body.to).toBe(suggest.body.to);
    expect(replayed.body.draft.keyword_rules).toEqual([
      { keywords: [longWord], tier: "complex" },
    ]);
    // A new run reads a fresh window and offers the same keyword: the draft
    // already holds it, so it cannot be added twice.
    await tuning.getByRole("button", { name: "Suggest changes" }).click();
    await expect
      .poll(
        () =>
          calls.filter((c) => c.path === "/auto-routes/tuning/suggest").length,
      )
      .toBe(2);
    await expect(
      suggestions.getByRole("button", { name: "Added to draft" }),
    ).toBeDisabled();
    await expect(
      tuning.getByRole("region", { name: "Impact replay" }),
    ).toHaveCount(0);
    // Nothing was saved by either: the model's own save carries the rule.
    expect(calls.filter((c) => c.method === "PUT")).toHaveLength(0);
    const model = await save(page, calls);
    expect(model.auto_route.keyword_rules).toEqual([
      { keywords: [longWord], tier: "complex" },
    ]);
    expect(errors).toEqual([]);
  });

test("a suggested example is added to its route and the replay names what it left out", async ({
  page,
}) => {
  const { calls, errors } = await open(page, { width: 1440, semantic: true });
  const tuning = page.getByRole("group", {
    name: "Tune from logged prompts",
    exact: true,
  });
  await tuning.getByLabel(/Team billed/).fill("platform");
  await tuning.getByLabel("Window").selectOption("31");
  await tuning.getByRole("button", { name: "Suggest changes" }).click();
  await expect(tuning).toContainText("Example for route billing");
  await expect(tuning).toContainText("best 0.55, threshold 0.6");
  await tuning.getByRole("button", { name: "Add to draft" }).click();
  await tuning.getByRole("button", { name: "Replay with this draft" }).click();
  await expect(tuning).toContainText(
    "1 examples of the draft were never embedded",
  );
  const suggest = calls.find((c) => c.path === "/auto-routes/tuning/suggest"),
    replayed = calls.find((c) => c.path === "/auto-routes/tuning/replay");
  expect(suggest.body.team).toBe("platform");
  expect(Date.parse(suggest.body.to) - Date.parse(suggest.body.from)).toBe(
    31 * 86_400_000,
  );
  expect(replayed.body.team).toBeUndefined();
  expect(replayed.body.draft.routes[0].utterances).toEqual([
    "where is my invoice",
    "refund for order " + longWord,
  ]);
  const model = await save(page, calls);
  expect(model.auto_route.routes[0].utterances).toHaveLength(2);
  expect(errors).toEqual([]);
});

test("the tuning panel is absent with auto_route_tuning off", async ({
  page,
}) => {
  await open(page, { width: 1440, tuning: false });
  await expect(
    page.getByRole("group", { name: "Auto routing", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("group", { name: "Tune from logged prompts" }),
  ).toHaveCount(0);
});

for (const width of [1440, 390])
  test(`tiers are built from the rankings the operator matched at ${width}px`, async ({
    page,
  }) => {
    const { calls, errors } = await open(page, { width });
    const helper = page.getByRole("group", {
      name: "Build tiers from rankings",
      exact: true,
    });
    // The helper fetches nothing until the operator asks; the catalog's
    // own rankings panel has read the snapshot once by then.
    const rankingReads = () =>
      calls.filter((c) => c.path === "/model-rankings").length;
    const before = rankingReads();
    await helper
      .getByRole("button", { name: "Build tiers from rankings" })
      .click();
    await expect.poll(rankingReads).toBe(before + 1);
    // An upstream model ID that is literally a published one is prefilled.
    await expect(helper.getByLabel(/^small/)).toHaveValue("small-upstream");
    await expect(helper.getByLabel(/^big/)).toHaveValue("big-upstream");
    await expect(helper.getByLabel(/^frontier/)).toHaveValue(
      "frontier-upstream",
    );
    await expect(helper.getByLabel(/^judge/)).toHaveValue("");
    await expect(helper).toContainText(
      "simple: small (100) · medium: big (130) · complex: frontier (150)",
    );
    // The operator's own match, with a long source identity; its interval
    // overlaps big's, and the helper says the order is not established.
    await helper.getByLabel(/^judge/).fill(longID);
    await expect(helper).toContainText(
      "simple: small (100) · medium: big (130) · complex: judge (131) · reasoning: frontier (150)",
    );
    await expect(helper).toContainText(
      "The published intervals of big and judge overlap",
    );
    await helper.getByLabel(/^frontier/).fill("not-a-published-id");
    await expect(helper).toContainText("Not a published model ID");
    await expect(helper).toContainText(
      "simple: small (100) · medium: big (130) · complex: judge (131)",
    );
    await expect(helper).toContainText("Epoch AI");
    await fits(page, "dialog[open]");
    await fits(page, "html");
    await helper.getByRole("button", { name: "Fill the tiers" }).click();
    const model = await save(page, calls);
    expect(model.auto_route.tiers).toEqual({
      simple: "small",
      medium: "big",
      complex: "judge",
    });
    // A default the operator chose is left alone.
    expect(model.auto_route.default).toBe("small");
    expect(errors).toEqual([]);
  });
