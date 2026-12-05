import assert from "node:assert/strict";
import test from "node:test";
import {
  averageTokens,
  lineDiff,
  passRateText,
  promptExperimentHash,
  promptFromHash,
  promptMetricsPath,
  promptPageHash,
  promptTracesHash,
  promptTrafficQuery,
  relativeChange,
  templateText,
} from "../src/promptTrafficModel.ts";
import {
  alertRuleDraftOf,
  alertRuleProblem,
  newAlertRuleDraft,
} from "../src/alertRules.ts";

// The prompt page's Traffic panel helpers and the prompt events
// signal of the alert rule editor.

test("links of a revision's traffic", () => {
  assert.equal(promptTrafficQuery("support"), "prompt.id:support");
  assert.equal(
    promptTrafficQuery("support.v2", 3),
    "prompt.id:support.v2 prompt.revision:3",
  );
  const traces = new URLSearchParams(
    promptTracesHash("support", 2).slice("#/traces?".length),
  );
  assert.equal(traces.get("scope"), "spans");
  assert.equal(
    traces.get("q"),
    "prompt.id:support prompt.revision:2 span.kind:request",
  );
  const exp = new URLSearchParams(
    promptExperimentHash("support", "acme", 2).slice("#/evals?".length),
  );
  assert.deepEqual(
    [
      exp.get("tab"),
      exp.get("prompt_id"),
      exp.get("prompt_revision"),
      exp.get("team"),
    ],
    ["experiments", "support", "2", "acme"],
  );
  assert.deepEqual(promptFromHash(promptPageHash("support", 4)), {
    id: "support",
    team: "",
    revision: 4,
  });
  assert.deepEqual(promptFromHash(promptPageHash("support", 4, "acme")), {
    id: "support",
    team: "acme",
    revision: 4,
  });
  assert.deepEqual(promptFromHash("#/prompts?id=support"), {
    id: "support",
    team: "",
    revision: 0,
  });
  assert.equal(promptFromHash("#/prompts?id=a&team=../x").team, "");
  assert.equal(promptFromHash("#/prompts?id=../x"), null);
  assert.deepEqual(promptFromHash("#/prompts?id=a&revision=900"), {
    id: "a",
    team: "",
    revision: 0,
  });
  assert.equal(promptFromHash("#/traces?id=a"), null);
  const path = promptMetricsPath(
    "support",
    24,
    new Date("2026-11-25T12:00:00.500Z"),
  );
  assert.equal(
    path,
    "/prompts/support/metrics?from=2026-11-24T12%3A00%3A00Z&to=2026-11-25T12%3A00%3A00Z",
  );
  assert.equal(
    promptMetricsPath(
      "support",
      24,
      new Date("2026-11-25T12:00:00.500Z"),
      "acme",
    ),
    "/prompts/support/metrics?from=2026-11-24T12%3A00%3A00Z&to=2026-11-25T12%3A00%3A00Z&team=acme",
  );
});

test("figures of the comparison", () => {
  assert.equal(passRateText(null), "—");
  assert.equal(passRateText(0.5), "50.0%");
  assert.equal(averageTokens(10, 0), 0);
  assert.equal(averageTokens(10, 3), 3);
  assert.equal(relativeChange(0, 5), null);
  assert.equal(relativeChange(200, 100), -50);
});

test("the template diff", () => {
  const a = templateText([{ role: "user", content: "Q: {{q}}\nBe brief." }]);
  const b = templateText([
    { role: "user", content: "Q: {{q}}\nBe brief and cite." },
  ]);
  const diff = lineDiff(a, b);
  assert.deepEqual(
    diff.map((l) => l.kind),
    ["same", "same", "removed", "added"],
  );
  assert.equal(diff[3].text, "Be brief and cite.");
  assert.equal(
    lineDiff("x", "x").every((l) => l.kind === "same"),
    true,
  );
});

test("a rule over prompt events is realtime", () => {
  const d = newAlertRuleDraft("team", "acme", "");
  d.name = "prompts";
  d.signal = "prompts";
  d.mode = "scheduled";
  assert.match(alertRuleProblem(d), /realtime/);
  d.mode = "realtime";
  d.filters = [
    { field: "event", op: "eq", values: "prompt_version_published" },
  ];
  assert.equal(alertRuleProblem(d), "");
  const back = alertRuleDraftOf({
    id: "r",
    name: "r",
    scope: "team",
    team_id: "acme",
    disabled: false,
    mode: "realtime",
    signal: "prompts",
    filters: [{ field: "event", values: ["prompt_created"] }],
    applied: {},
  });
  assert.equal(back.signal, "prompts");
});
