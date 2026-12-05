import test from "node:test";
import assert from "node:assert/strict";
import {
  axisTop,
  chartOf,
  clean,
  content,
  linkable,
  moveTo,
  resized,
  sizeForWidth,
  failureText,
  figure,
  groupsNote,
  label,
  move,
  newWidget,
  parseRoute,
  problems,
  resource,
  retype,
  routeHash,
  scopeNote,
  sharedWith,
  toNumber,
} from "../src/dashboards.ts";

// The model behind the Dashboards screen.

test("a figure is written in its unit and unknown is never zero", () => {
  assert.equal(figure(null, "count"), "No data");
  assert.equal(figure(undefined, "usd"), "No data");
  assert.equal(figure("", "ms"), "No data");
  assert.equal(figure(0, "count"), "0");
  assert.equal(figure("1234.5", "usd"), "$1,234.50");
  assert.equal(figure("0.000123", "usd"), "$0.000123");
  assert.equal(figure(0.875, "ratio"), "87.5%");
  assert.equal(figure(840, "ms"), "840 ms");
  assert.equal(figure(12500, "ms"), "12.5 s");
  assert.equal(figure(2_500_000, "us"), "2.5 s");
  assert.equal(figure(1500, "us"), "1.5 ms");
  assert.equal(figure(123456, "count", true), "123.5K");
  assert.equal(figure(123456, "count"), "123,456");
  assert.equal(toNumber("abc"), null);
});

test("the axis tops at a round number, and a ratio at 1", () => {
  assert.equal(axisTop(0, "count"), 1);
  assert.equal(axisTop(37, "count"), 50);
  assert.equal(axisTop(100, "count"), 100);
  assert.equal(axisTop(0.4, "ratio"), 1);
});

test("a widget is sent without what its type does not read", () => {
  const series = {
    ...newWidget("time_series", "w_abcd"),
    group_by: "model",
    bucket: "hour",
    filters: { model: [" a ", "a", ""], team: [" "], "": ["x"] },
  };
  assert.deepEqual(clean(series), {
    id: "w_abcd",
    type: "time_series",
    title: "Requests over time",
    size: "medium",
    source: "usage",
    metric: "requests",
    group_by: "model",
    chart: "line",
    bucket: "hour",
    filters: { model: ["a"] },
  });
  // A single figure keeps the filters and drops the breakdown.
  const single = clean(retype(series, "single_metric"));
  assert.equal(single.group_by, undefined);
  assert.equal(single.chart, undefined);
  assert.equal(single.bucket, undefined);
  assert.deepEqual(single.filters, { model: ["a"] });
  // A note keeps its title alone.
  assert.deepEqual(clean({ ...retype(series, "markdown"), text: "# hi" }), {
    id: "w_abcd",
    type: "markdown",
    title: "Requests over time",
    size: "full",
    text: "# hi",
  });
  // The traces source takes a query, never filters or a bucket.
  const traces = clean({
    ...resource(series, "traces"),
    query: "status:error",
  });
  assert.equal(traces.filters, undefined);
  assert.equal(traces.bucket, undefined);
  assert.deepEqual(
    [traces.source, traces.metric, traces.scope, traces.query],
    ["traces", "count", "traces", "status:error"],
  );
});

test("problems say what keeps a widget from being saved", () => {
  assert.deepEqual(problems(newWidget("time_series")), []);
  assert.deepEqual(problems({ ...newWidget("markdown"), title: " " }), [
    "Give the widget a title.",
    "Write the note.",
  ]);
  assert.deepEqual(
    problems({ ...newWidget("single_metric"), filters: { model: [" "] } }),
    ["Give the filter on Model at least one value."],
  );
  assert.deepEqual(
    problems({ ...newWidget("single_metric"), filters: { "": ["a"] } }),
    ["Choose the dimension of each filter."],
  );
});

test("widgets move one place and stop at the ends", () => {
  const list = ["a", "b", "c"].map((id) => newWidget("markdown", id));
  assert.deepEqual(
    move(list, "c", -1).map((w) => w.id),
    ["a", "c", "b"],
  );
  assert.equal(move(list, "a", -1), list);
  assert.equal(move(list, "c", 1), list);
  assert.equal(move(list, "zz", 1), list);
});

test("the address carries the dashboard, the builder and the range", () => {
  const id = "db_0123456789abcdef01234567";
  assert.deepEqual(parseRoute("#/dashboards"), {
    id: "",
    edit: false,
    range: "",
  });
  assert.deepEqual(parseRoute(`#/dashboards/${id}/edit`), {
    id,
    edit: true,
    range: "",
  });
  assert.deepEqual(parseRoute(`#/dashboards/${id}?range=7d`), {
    id,
    edit: false,
    range: "7d",
  });
  // An unknown range and a malformed ID are not read.
  assert.equal(parseRoute(`#/dashboards/${id}?range=1y`).range, "");
  assert.equal(parseRoute("#/dashboards/db_nope").id, "");
  assert.equal(routeHash({ id, range: "7d" }), `#/dashboards/${id}?range=7d`);
  assert.equal(routeHash({ id, edit: true }), `#/dashboards/${id}/edit`);
  assert.equal(routeHash({}), "#/dashboards");
});

test("a chart keeps gaps and names its series", () => {
  const data = {
    widget: "w_a",
    type: "time_series",
    source: "usage",
    metric: "cost_usd",
    unit: "usd",
    from: "",
    to: "",
    timezone: "UTC",
    group_by: "model",
    groups_total: 9,
    groups_shown: 2,
    reads: [],
    series: [
      {
        key: "a",
        total: "3.5",
        points: [
          { at: "2026-11-27T10:00:00Z", value: "1.5" },
          { at: "2026-11-27T11:00:00Z", value: null },
          { at: "2026-11-27T12:00:00Z", value: "2" },
        ],
      },
      {
        key: "",
        total: 0,
        points: [{ at: "2026-11-27T11:00:00Z", value: 0 }],
      },
    ],
  };
  const chart = chartOf(data);
  assert.equal(chart.times.length, 3);
  assert.deepEqual(chart.series[0].values, [1.5, null, 2]);
  assert.deepEqual(chart.series[1].values, [null, 0, null]);
  assert.equal(chart.series[1].name, "(none)");
  assert.equal(chart.top, 2);
  assert.equal(chart.empty, false);
  assert.equal(groupsNote(data), "The 2 largest of 9 groups by Model.");
  // Nothing but zeros and gaps is an empty chart, not a flat line.
  assert.equal(chartOf({ ...data, series: [data.series[1]] }).empty, true);
  assert.equal(
    chartOf({ ...data, group_by: "", series: [data.series[0]] }).series[0].name,
    "Cost",
  );
  assert.equal(
    groupsNote({ ...data, groups_total: 2, more_groups: true }),
    "The 2 largest groups by Model; there are more.",
  );
  assert.equal(groupsNote({ ...data, group_by: "" }), "");
});

test("a refusal is a warning and a failure an error", () => {
  assert.equal(failureText(403, "team_forbidden", "x").tone, "warning");
  assert.equal(
    failureText(409, "widget_source_disabled", "Trace explorer is disabled")
      .title,
    "This widget's source is turned off",
  );
  assert.equal(failureText(422, "query_too_costly", "").tone, "warning");
  assert.equal(failureText(422, "widget_query_refused", "bad").text, "bad");
  assert.equal(failureText(503, "storage_unavailable", "").tone, "error");
});

test("labels and the place of a dashboard read as sentences", () => {
  assert.equal(label("p95_latency_ms"), "Latency, p95");
  assert.equal(label("tag:env"), "Tag env");
  assert.equal(label("service_tier"), "Service tier");
  assert.equal(sharedWith({ visibility: "private" }), "Only me");
  assert.equal(sharedWith({ visibility: "team", team: "t" }), "Team t");
  assert.match(
    scopeNote({ visibility: "organization", organization: "o" }),
    /teams of organization o/,
  );
});

test("a table lists its columns, and a link is saved as a link", () => {
  const table = newWidget("table", "w_table");
  assert.deepEqual(clean(table), {
    id: "w_table",
    type: "table",
    title: "Models",
    size: "medium",
    source: "usage",
    metrics: ["requests", "errors"],
    group_by: "model",
    limit: 10,
  });
  // Over traces a table has one metric, and over experiments its rows are
  // the runs.
  const traces = clean(resource(table, "traces"));
  assert.deepEqual(
    [traces.metric, traces.metrics, traces.group_by, traces.limit],
    ["count", undefined, "model", 8],
  );
  const runs = clean(resource(table, "experiments"));
  assert.deepEqual(
    [runs.source, runs.metrics, runs.group_by],
    ["experiments", ["evaluations", "pass_rate"], "experiment_run"],
  );
  assert.deepEqual(problems({ ...table, metrics: [] }), [
    "Choose at least one column.",
  ]);
  assert.deepEqual(problems({ ...table, group_by: "" }), [
    "Choose what the rows are.",
  ]);
  // A time series turned into a table keeps its metric as the column.
  assert.deepEqual(
    retype({ ...newWidget("time_series", "w_a"), metric: "errors" }, "table")
      .metrics,
    ["errors"],
  );
  assert.deepEqual(
    clean({ id: "w_l", library: "lw_1", size: "large", title: "x" }),
    {
      id: "w_l",
      library: "lw_1",
      size: "large",
    },
  );
});

test("a link shows the library's widget with its own id and size", () => {
  const entry = {
    id: "lw_1",
    name: "Errors",
    visibility: "team",
    team: "t",
    definition: { type: "single_metric", title: "Errors", metric: "errors" },
  };
  const link = { id: "w_l", library: "lw_1", size: "full" };
  assert.deepEqual(content(link, { lw_1: entry }), {
    type: "single_metric",
    title: "Errors",
    metric: "errors",
    id: "w_l",
    library: "lw_1",
    size: "full",
  });
  // A link that no longer holds shows nothing, never another widget.
  assert.equal(content(link, {}), null);
  assert.equal(content(link, undefined), null);
  const own = newWidget("markdown", "w_n");
  assert.equal(content(own, {}), own);
  // A shared dashboard links only what its whole audience reads.
  assert.equal(linkable(entry, { visibility: "private" }), true);
  assert.equal(linkable(entry, { visibility: "team", team: "t" }), true);
  assert.equal(linkable(entry, { visibility: "team", team: "u" }), false);
  assert.equal(
    linkable(entry, { visibility: "organization", organization: "o" }),
    false,
  );
  const org = { ...entry, visibility: "organization", organization: "o" };
  assert.equal(
    linkable(org, { visibility: "organization", organization: "o" }),
    true,
  );
  assert.equal(
    linkable(org, { visibility: "organization", organization: "p" }),
    false,
  );
  assert.equal(
    linkable(
      { ...entry, visibility: "private" },
      { visibility: "team", team: "t" },
    ),
    false,
  );
});

test("a drop takes the place of its target, and a resize snaps to a size", () => {
  const list = ["a", "b", "c", "d"].map((id) => newWidget("markdown", id));
  assert.deepEqual(
    moveTo(list, "d", "b").map((w) => w.id),
    ["a", "d", "b", "c"],
  );
  assert.deepEqual(
    moveTo(list, "a", "c").map((w) => w.id),
    ["b", "c", "a", "d"],
  );
  assert.equal(moveTo(list, "a", "a"), list);
  assert.equal(moveTo(list, "zz", "a"), list);
  assert.equal(sizeForWidth(0.1), "small");
  assert.equal(sizeForWidth(0.48), "medium");
  assert.equal(sizeForWidth(0.7), "large");
  assert.equal(sizeForWidth(0.95), "full");
  assert.equal(sizeForWidth(7), "full");
  assert.equal(resized("small", -1), "small");
  assert.equal(resized("medium", 1), "large");
  assert.equal(resized(undefined, 1), "large");
  assert.equal(resized("full", 1), "full");
  // A built-in dashboard has an address of its own.
  assert.equal(parseRoute("#/dashboards/dbb_traffic").id, "dbb_traffic");
});
