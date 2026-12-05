import { test } from "node:test";
import assert from "node:assert/strict";
import {
  definitionFromFilters,
  filtersFromDefinition,
  measureValue,
  validSavedView,
  widgetRows,
} from "../src/analyticsViews.ts";

const base = {
  tags: "",
  tag_dimension: "",
  range: "24h",
  from: "",
  to: "",
  principal: "",
  model: "",
  team: "",
  provider: "",
  key_id: "",
  operation: "",
};

test("a definition keeps only set filters and normalizes widget charts", () => {
  const def = definitionFromFilters({ ...base, range: "7d", model: " gpt " }, [
    {
      title: " Over time ",
      measure: "requests",
      group_by: "time",
      chart: "bar",
      limit: 4,
    },
    { title: "Models", measure: "tokens", group_by: "model", chart: "line" },
  ]);
  assert.deepEqual(def, {
    schema: 1,
    filters: { range: "7d", model: "gpt" },
    widgets: [
      {
        title: "Over time",
        measure: "requests",
        group_by: "time",
        chart: "line",
      },
      {
        title: "Models",
        measure: "tokens",
        group_by: "model",
        chart: "bar",
        limit: 10,
      },
    ],
  });
});

test("a custom range round-trips through RFC 3339 and keeps the reader's team default", () => {
  const def = definitionFromFilters(
    {
      ...base,
      range: "custom",
      from: "2026-11-01T10:00",
      to: "2026-11-02T10:00",
    },
    [{ title: "T", measure: "requests", group_by: "time", chart: "line" }],
  );
  assert.match(def.filters.from, /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$/);
  const back = filtersFromDefinition(def, { ...base, team: "mine" });
  assert.equal(back.from, "2026-11-01T10:00");
  assert.equal(back.to, "2026-11-02T10:00");
  assert.equal(back.team, "mine");
  const teamed = filtersFromDefinition(
    { schema: 1, filters: { range: "1h", team: "shared" }, widgets: [] },
    { ...base, team: "mine" },
  );
  assert.equal(teamed.team, "shared");
  assert.equal(teamed.from, "");
});

test("unmeasured values stay null and rank last, never as zero", () => {
  const item = {
    name: "a",
    requests: 4,
    errors: 1,
    input_tokens: 0,
    output_tokens: 0,
    success: 3,
    token_reports: 0,
    average_latency_ms: 0,
    p95_latency_ms: 0,
    p95_unavailable: true,
  };
  assert.equal(measureValue(item, "tokens"), null);
  assert.equal(measureValue(item, "latency"), null);
  assert.equal(measureValue(item, "error_rate"), 25);
  assert.equal(
    measureValue({ ...item, requests: 0, errors: 0 }, "error_rate"),
    null,
  );
  const report = {
    by_model: [
      { ...item, name: "unmeasured" },
      {
        ...item,
        name: "big",
        token_reports: 2,
        input_tokens: 50,
        output_tokens: 50,
      },
      {
        ...item,
        name: "small",
        token_reports: 1,
        input_tokens: 1,
        output_tokens: 1,
      },
    ],
  };
  const rows = widgetRows(report, {
    title: "T",
    measure: "tokens",
    group_by: "model",
    chart: "table",
    limit: 2,
  });
  assert.deepEqual(rows, [
    { name: "big", value: 100 },
    { name: "small", value: 2 },
  ]);
});

test("a team role's implicit default team is not pinned into a saved view", () => {
  const widgets = [
    { title: "T", measure: "requests", group_by: "time", chart: "line" },
  ];
  const implicit = definitionFromFilters({ ...base, team: "a" }, widgets, "a");
  assert.equal(implicit.filters.team, undefined);
  const chosen = definitionFromFilters({ ...base, team: "b" }, widgets, "a");
  assert.equal(chosen.filters.team, "b");
});

test("the view validator refuses malformed server answers", () => {
  const view = {
    id: "av_" + "a".repeat(24),
    name: "n",
    description: "",
    owner: "u",
    own: true,
    team: null,
    share_effective: false,
    version: 1,
    created_at: "2026-11-14T00:00:00Z",
    updated_at: "2026-11-14T00:00:00Z",
    can_edit: true,
    can_delete: true,
    definition: {
      schema: 1,
      filters: { range: "24h" },
      widgets: [
        { title: "T", measure: "requests", group_by: "time", chart: "line" },
      ],
    },
  };
  assert.ok(validSavedView(view));
  assert.ok(!validSavedView({ ...view, id: "x" }));
  assert.ok(!validSavedView({ ...view, version: 0 }));
  assert.ok(
    !validSavedView({
      ...view,
      definition: { ...view.definition, widgets: [] },
    }),
  );
  assert.ok(
    !validSavedView({
      ...view,
      definition: {
        ...view.definition,
        widgets: [{ ...view.definition.widgets[0], measure: "cost" }],
      },
    }),
  );
});
