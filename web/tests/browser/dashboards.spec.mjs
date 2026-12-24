import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { openFold, fixtures } from "./fixtures.mjs";
import { probeLayout } from "./layout-probe.mjs";

// Custom dashboards. The list, one dashboard with its three kinds of
// widget, the builder with its live preview, and versions; what a reader
// without dashboards:save sees, and a gateway with the flag off. Every
// screen is probed in the dark and the light theme at 1440 and 390 px: no
// horizontal scroll, no clipped text, no overlapping controls, no text too
// faint for its ground.

const now = Date.parse("2026-11-27T12:00:00Z");
const iso = (ms) => new Date(now + ms).toISOString();
const clean = { scroll: 0, clipped: [], overlap: [], contrast: [] };

const widgets = () => [
  {
    id: "w_requests",
    type: "single_metric",
    title: "Requests",
    description: "Counted requests of the range",
    size: "small",
    source: "usage",
    metric: "requests",
  },
  {
    id: "w_cost",
    type: "single_metric",
    title: "Spend",
    size: "small",
    source: "usage",
    metric: "cost_usd",
  },
  {
    id: "w_passrate",
    type: "single_metric",
    title: "Helpfulness pass rate",
    size: "small",
    source: "usage",
    metric: "pass_rate",
    filters: { evaluation: ["helpfulness"] },
  },
  {
    id: "w_bymodel",
    type: "time_series",
    title: "Requests by model",
    description: "The five busiest models",
    size: "medium",
    source: "usage",
    metric: "requests",
    group_by: "model",
    chart: "line",
  },
  {
    id: "w_errors",
    type: "time_series",
    title: "Failed traces",
    size: "medium",
    source: "traces",
    metric: "count",
    scope: "traces",
    query: "status:error",
    chart: "bar",
  },
  {
    id: "w_denied",
    type: "time_series",
    title: "Latency of another team",
    size: "medium",
    source: "usage",
    metric: "p95_latency_ms",
    chart: "line",
  },
  {
    id: "w_table",
    type: "table",
    title: "Models side by side",
    size: "large",
    source: "usage",
    metrics: ["requests", "error_rate", "p95_latency_ms", "cost_usd"],
    group_by: "model",
    limit: 10,
  },
  { id: "w_linked", library: "lw_0123456789abcdef01234567", size: "small" },
  {
    id: "w_note",
    type: "markdown",
    title: "How to read this page",
    size: "full",
    text: "# On call\nAsk **platform** first, then read the [runbook](https://example.com/runbook).\n- errors above 2% page someone\n- <img src=x onerror=alert(1)>",
  },
];

const dashboard = (extra = {}) => ({
  id: "db_0123456789abcdef01234567",
  name: "Team overview with a rather long name that has to wrap on a phone",
  description: "Traffic, spend and quality of the platform team",
  owner: "usr_ana",
  own: true,
  visibility: "team",
  team: "team-a",
  definition: { schema: 1, range: "24h", widgets: widgets() },
  widgets: 9,
  version: 2,
  created_at: iso(-86400000),
  updated_at: iso(-3600000),
  updated_by: "usr_ana",
  can_edit: true,
  can_delete: true,
  ...extra,
});

const libraryEntry = (extra = {}) => ({
  id: "lw_0123456789abcdef01234567",
  name: "Errors of the team",
  owner: "usr_ana",
  own: true,
  visibility: "team",
  team: "team-a",
  definition: {
    type: "single_metric",
    title: "Errors of the team",
    source: "usage",
    metric: "errors",
  },
  version: 3,
  updated_at: iso(-7200000),
  updated_by: "usr_ana",
  can_edit: true,
  can_delete: true,
  ...extra,
});

const builtin = () => ({
  id: "dbb_traffic",
  name: "Traffic and errors",
  description:
    "Requests, errors and latency of the last 24 hours, by model and by provider.",
  owner: "gateway",
  own: false,
  visibility: "private",
  definition: {
    schema: 1,
    range: "24h",
    widgets: [widgets()[0], widgets()[3], widgets()[6]],
  },
  widgets: 3,
  version: 1,
  created_at: iso(-86400000),
  updated_at: iso(-86400000),
  updated_by: "gateway",
  can_edit: false,
  can_delete: false,
  builtin: true,
});

const settings = {
  dashboards: {
    per_owner: 50,
    total: 5000,
    widgets_per_dashboard: 24,
    versions_kept: 50,
    library_per_owner: 100,
    library_total: 10000,
  },
  sources: {
    per_owner: "default",
    total: "default",
    widgets_per_dashboard: "configuration",
    versions_kept: "default",
    library_per_owner: "default",
    library_total: "default",
  },
  applies: "restart",
  widget: {
    series: 5,
    experiments: true,
    usage: {
      metrics: [
        "requests",
        "errors",
        "error_rate",
        "total_tokens",
        "cost_usd",
        "p95_latency_ms",
      ],
      dimensions: ["team", "model", "provider", "key_id", "status_class"],
      evaluation_metrics: ["evaluations", "pass_rate", "mean_score"],
      evaluation_dimensions: ["evaluation", "assessment", "experiment_run"],
      tags: true,
    },
    traces: {
      available: true,
      query_language: true,
      scopes: ["traces", "spans"],
      metrics: ["count", "errors", "duration", "tokens", "cost"],
      group_by: ["status", "origin", "team", "model"],
    },
  },
};

function points(scale, gapAt = -1) {
  return Array.from({ length: 24 }, (_, i) => ({
    at: iso(-(24 - i) * 3600000),
    value: i === gapAt ? null : Math.round(scale * (3 + ((i * 7) % 11))),
  }));
}

function answer(w, extra = {}) {
  const base = {
    widget: w.id,
    type: w.type,
    source: w.source,
    metric: w.metric,
    from: iso(-86400000),
    to: iso(0),
    timezone: "UTC",
    reads: ["/api/v1/admin/analytics/query?metrics=" + w.metric],
    ...extra,
  };
  if (w.type === "table") {
    const columns = [w.group_by, ...(w.metrics ?? [w.metric])];
    const value = (m, i) =>
      m === "cost_usd"
        ? String(120.5 - i * 20)
        : m === "error_rate" || m === "pass_rate"
          ? i === 2
            ? null
            : 0.01 * (i + 1)
          : m === "p95_latency_ms"
            ? 840 + i * 100
            : 4000 - i * 900;
    return {
      ...base,
      metric: columns[1],
      unit: "count",
      group_by: w.group_by,
      columns,
      units: {
        requests: "count",
        error_rate: "ratio",
        pass_rate: "ratio",
        p95_latency_ms: "ms",
        cost_usd: "usd",
        evaluations: "count",
      },
      groups_total: 3,
      groups_shown: 3,
      rows: [
        "chat-default",
        "a-model-with-a-rather-long-name-that-has-to-wrap-somewhere",
        "fast",
      ].map((key, i) => [key, ...columns.slice(1).map((m) => value(m, i))]),
    };
  }
  if (w.type === "single_metric") {
    if (w.metric === "cost_usd")
      return { ...base, unit: "usd", value: "1234.5" };
    if (w.metric === "pass_rate")
      return { ...base, unit: "ratio", value: 0.875 };
    if (w.metric === "errors") return { ...base, unit: "count", value: 42 };
    return { ...base, unit: "count", value: 123456 };
  }
  if (w.group_by)
    return {
      ...base,
      unit: "count",
      bucket: "hour",
      group_by: w.group_by,
      groups_total: 23,
      groups_shown: 5,
      series: [
        "chat-default",
        "a-model-with-a-rather-long-name-that-has-to-wrap-somewhere",
        "fast",
        "embed",
        "vision",
      ].map((key, i) => ({
        key,
        total: 400 - i * 60,
        points: points(5 - i, i === 1 ? 7 : -1),
      })),
    };
  return {
    ...base,
    unit: "count",
    bucket: "hour",
    group_by: "",
    groups_total: 1,
    groups_shown: 1,
    series: [{ key: "", total: 96, points: points(1) }],
  };
}

async function setup(
  page,
  {
    width,
    theme = "dark",
    save = true,
    flag = true,
    list = [dashboard()],
  } = {},
) {
  await page.setViewportSize({ width, height: 900 });
  await page.addInitScript(
    (choice) => window.localStorage.setItem("starlight-theme", choice),
    theme,
  );
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    usage_analytics: true,
    custom_dashboards: flag,
    trace_explorer: true,
    span_store: true,
  });
  config.permissions = [
    ...new Set([
      ...config.permissions,
      "dashboards:read",
      ...(save ? ["dashboards:save", "dashboards:share"] : []),
    ]),
  ];
  const state = {
    list: structuredClone(list),
    versions: [
      {
        version: 2,
        name: list[0]?.name ?? "",
        description: "",
        widgets: 9,
        saved_at: iso(-3600000),
        saved_by: "usr_ana",
        current: true,
      },
      {
        version: 1,
        name: "Team overview, first draft",
        description: "",
        widgets: 1,
        saved_at: iso(-86400000),
        saved_by: "usr_rui",
        current: false,
        definition: {
          schema: 1,
          range: "7d",
          widgets: [widgets()[0]],
        },
      },
    ],
  };
  state.library = [libraryEntry()];
  const calls = { writes: [], previews: [], data: [] };
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const method = route.request().method();
    const body = () => JSON.parse(route.request().postData() || "{}");
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    // The Traces screen, with nothing in it: enough for its chart tools.
    if (path === "/traces") {
      const scope = url.searchParams.get("scope") ?? "traces";
      return route.fulfill({
        json: {
          scope,
          lens: "overview",
          engine: "database",
          data: [],
          has_more: false,
          valuation_shown: false,
          evaluations_shown: false,
          evaluation_filter_truncated: false,
          content_shown: false,
        },
      });
    }
    if (path === "/traces/facets")
      return route.fulfill({
        json: {
          scope: url.searchParams.get("scope") ?? "traces",
          total: 0,
          fields: [],
          facets: {},
          histogram: [],
        },
      });
    if (path === "/traces/fields")
      return route.fulfill({ json: { fields: [] } });
    if (path === "/traces/chart")
      return route.fulfill({
        json: {
          scope: url.searchParams.get("scope") ?? "traces",
          from: iso(-86400000),
          to: iso(0),
          query: "",
          metric: "count",
          by: "none",
          unit: "rows",
          step_seconds: 3600,
          series: [],
          metrics: ["count", "errors", "duration", "tokens"],
          groups: ["none", "status", "origin", "team", "model"],
        },
      });
    if (path === "/dashboards/settings")
      return route.fulfill({ json: settings });
    if (path === "/dashboards/preview") {
      const b = body();
      calls.previews.push(b);
      return route.fulfill({ json: answer(b.widget) });
    }
    if (path === "/dashboard-widgets" && method === "GET")
      return route.fulfill({
        json: { items: state.library, own_limit: 100, total_limit: 10000 },
      });
    if (path === "/dashboard-widgets" && method === "POST") {
      const b = body();
      calls.writes.push({ method, path, body: b });
      const made = libraryEntry({
        id: "lw_ffffffffffffffffffffffff",
        name: b.widget.title,
        visibility: b.visibility ?? "private",
        team: b.team,
        definition: b.widget,
        version: 1,
      });
      state.library.push(made);
      return route.fulfill({ status: 201, json: made });
    }
    const lib = /^\/dashboard-widgets\/(lw_[0-9a-f]{24})$/.exec(path);
    if (lib) {
      const entry = state.library.find((x) => x.id === lib[1]);
      if (method === "PUT") {
        const b = body();
        calls.writes.push({ method, path, body: b });
        Object.assign(entry, {
          name: b.widget.title,
          definition: b.widget,
          version: entry.version + 1,
        });
        return route.fulfill({ json: entry });
      }
      if (method === "DELETE") {
        calls.writes.push({ method, path: path + url.search });
        state.library = state.library.filter((x) => x.id !== lib[1]);
        return route.fulfill({ status: 204, body: "" });
      }
      return route.fulfill({ json: entry });
    }
    if (path === "/dashboards/dbb_traffic" && method === "GET")
      return route.fulfill({ json: builtin() });
    const builtinData =
      /^\/dashboards\/dbb_traffic\/widgets\/(w_[a-z0-9]+)\/data$/.exec(path);
    if (builtinData)
      return route.fulfill({
        json: answer(widgets().find((w) => w.id === builtinData[1])),
      });
    if (path === "/dashboards/dbb_traffic/copy" && method === "POST") {
      const b = body();
      calls.writes.push({ method, path, body: b });
      const copied = dashboard({
        id: "db_eeeeeeeeeeeeeeeeeeeeeeee",
        name: b.name,
        visibility: b.visibility ?? "private",
        team: b.team,
        definition: builtin().definition,
        widgets: 3,
        version: 1,
      });
      state.list.push(copied);
      return route.fulfill({ status: 201, json: copied });
    }
    if (path === "/dashboards" && method === "GET")
      return route.fulfill({
        json: {
          builtin: [(({ definition: _d, ...rest }) => rest)(builtin())],
          items: state.list.map(({ definition: _d, ...rest }) => rest),
          truncated: false,
          own_count: state.list.length,
          own_limit: 50,
          total_limit: 5000,
          access: {
            save,
            share_all: false,
            share_teams: save ? ["team-a", "team-b"] : [],
            share_organization: "",
            organizations: false,
          },
        },
      });
    if (path === "/dashboards" && method === "POST") {
      const b = body();
      calls.writes.push({ method, path, body: b });
      const created = dashboard({
        id: "db_ffffffffffffffffffffffff",
        name: b.name,
        description: b.description ?? "",
        visibility: b.visibility ?? "private",
        team: b.team,
        definition: b.definition,
        widgets: 0,
        version: 1,
      });
      state.list.push(created);
      return route.fulfill({ status: 201, json: created });
    }
    const m = /^\/dashboards\/(db_[0-9a-f]{24})(\/.*)?$/.exec(path);
    if (m) {
      const d = state.list.find((x) => x.id === m[1]);
      if (!d)
        return route.fulfill({
          status: 404,
          json: {
            error: {
              code: "dashboard_not_found",
              message: "Dashboard not found",
            },
          },
        });
      const rest = m[2] ?? "";
      if (rest === "" && method === "GET")
        return route.fulfill({
          json: {
            ...d,
            library: Object.fromEntries(state.library.map((e) => [e.id, e])),
          },
        });
      if (rest === "" && method === "PUT") {
        const b = body();
        calls.writes.push({ method, path, body: b });
        Object.assign(d, {
          name: b.name,
          description: b.description,
          visibility: b.visibility,
          team: b.team,
          definition: b.definition,
          widgets: b.definition.widgets.length,
          version: d.version + 1,
        });
        return route.fulfill({ json: d });
      }
      if (rest === "" && method === "DELETE") {
        calls.writes.push({ method, path: path + url.search });
        state.list = state.list.filter((x) => x.id !== d.id);
        return route.fulfill({ status: 204, body: "" });
      }
      if (rest === "/versions")
        return route.fulfill({
          json: {
            items: state.versions.map(({ definition: _d, ...v }) => v),
            kept: 50,
          },
        });
      const restore = /^\/versions\/(\d+)\/restore$/.exec(rest);
      if (restore && method === "POST") {
        calls.writes.push({ method, path, body: body() });
        Object.assign(d, {
          name: "Team overview, first draft",
          definition: state.versions[1].definition,
          widgets: 1,
          version: d.version + 1,
        });
        return route.fulfill({ json: d });
      }
      const version = /^\/versions\/(\d+)$/.exec(rest);
      if (version)
        return route.fulfill({
          json: state.versions.find((v) => String(v.version) === version[1]),
        });
      const data = /^\/widgets\/(w_[a-z0-9]+)\/data$/.exec(rest);
      if (data) {
        calls.data.push({
          widget: data[1],
          ...Object.fromEntries(url.searchParams),
        });
        if (data[1] === "w_denied")
          return route.fulfill({
            status: 403,
            json: {
              error: {
                code: "team_forbidden",
                message: "This team is outside the session membership",
              },
            },
          });
        const all = [
          ...d.definition.widgets,
          ...state.versions[1].definition.widgets,
        ].map((w) =>
          w.library
            ? {
                ...state.library.find((e) => e.id === w.library)?.definition,
                id: w.id,
              }
            : w,
        );
        return route.fulfill({
          json: answer(
            all.find((w) => w.id === data[1]),
            { dashboard: d.id, version: d.version },
          ),
        });
      }
    }
    return route.fulfill({ json: { data: [], items: [] } });
  });
  return calls;
}

async function probe(page) {
  await page.waitForLoadState("networkidle");
  const found = await page.evaluate(probeLayout);
  found.scroll = Math.max(0, found.scroll);
  return found;
}

const id = "db_0123456789abcdef01234567";

test.describe("custom dashboards", () => {
  for (const theme of ["dark", "light"])
    for (const width of [1440, 390]) {
      const at = `${theme} at ${width}px`;

      test(`the list and a dashboard with its widgets, ${at}`, async ({
        page,
      }) => {
        const calls = await setup(page, { width, theme });
        await page.goto("/ui/#/dashboards");
        await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
        const list = page.getByRole("region", { name: "Dashboards" });
        await expect(list.getByText("Team team-a")).toBeVisible();
        await expect(list.getByText("9", { exact: true })).toBeVisible();
        await page.getByText("Limits in effect").click();
        await expect(page.getByText("24 (configuration)")).toBeVisible();
        expect(await probe(page)).toEqual(clean);

        await list.getByRole("button", { name: /^Team overview/ }).click();
        await expect(page).toHaveURL(new RegExp(`#/dashboards/${id}$`));
        await expect(
          page.getByRole("heading", { level: 1, name: /^Team overview/ }),
        ).toBeVisible();
        // A figure in its unit, never a bare number.
        const requests = page.getByRole("region", {
          name: "Requests",
          exact: true,
        });
        await expect(requests.getByText("123.5K")).toBeVisible();
        await expect(
          page.getByRole("region", { name: "Spend" }).getByText("$1,234.50"),
        ).toBeVisible();
        await expect(
          page
            .getByRole("region", { name: "Helpfulness pass rate" })
            .getByText("87.5%"),
        ).toBeVisible();
        // A chart with a legend entry per series and its numbers as a table.
        const byModel = page.getByRole("region", { name: "Requests by model" });
        await expect(
          byModel.getByRole("img", { name: "Requests by model, line chart" }),
        ).toBeVisible();
        await expect(
          byModel.getByRole("list", { name: /series/ }).getByRole("listitem"),
        ).toHaveCount(5);
        await expect(
          byModel.getByText("The 5 largest of 23 groups by Model."),
        ).toBeVisible();
        await byModel.getByText("Show the numbers").click();
        await expect(byModel.getByRole("table")).toBeVisible();
        // A bucket without a value is written out, never drawn as zero.
        await expect(
          byModel.getByRole("cell", { name: "No data" }),
        ).toHaveCount(1);
        await byModel.getByText("Show the numbers").click();
        await expect(
          page
            .getByRole("region", { name: "Failed traces" })
            .getByRole("img", { name: "Failed traces, bar chart" }),
        ).toBeVisible();
        // A refused widget says so in its own place; the others still load.
        const denied = page.getByRole("region", {
          name: "Latency of another team",
        });
        await expect(
          denied.getByText("You may not read this widget"),
        ).toBeVisible();
        await expect(
          denied.getByText("This team is outside the session membership"),
        ).toBeVisible();
        // A note renders Markdown as elements and markup as text.
        const note = page.getByRole("region", {
          name: "How to read this page",
        });
        await expect(
          note.getByRole("heading", { name: "On call" }),
        ).toBeVisible();
        await expect(
          note.getByRole("link", { name: "runbook" }),
        ).toHaveAttribute("href", "https://example.com/runbook");
        await expect(note.locator("img")).toHaveCount(0);
        await expect(
          note.getByText("<img src=x onerror=alert(1)>"),
        ).toBeVisible();
        expect(await probe(page)).toEqual(clean);

        // A range of the reader's own goes to every widget and to the link.
        calls.data.length = 0;
        await page.getByLabel("Time range").selectOption("7d");
        await expect(page).toHaveURL(
          new RegExp(`#/dashboards/${id}\\?range=7d$`),
        );
        await expect
          .poll(() => calls.data.filter((c) => c.range === "7d").length)
          .toBe(8);
        expect(calls.writes).toEqual([]);
      });

      test(`the builder adds a widget with a live preview and saves a version, ${at}`, async ({
        page,
      }) => {
        const calls = await setup(page, { width, theme });
        await page.goto(`/ui/#/dashboards/${id}`);
        await page.getByRole("button", { name: "Edit", exact: true }).click();
        await expect(page).toHaveURL(new RegExp(`#/dashboards/${id}/edit$`));
        const form = page.getByRole("region", { name: "Dashboard builder" });
        await form.getByRole("button", { name: "Dashboard settings" }).click();
        const settings = formDialog(page, "Dashboard settings");
        await expect(settings.getByLabel("Dashboard name")).toHaveValue(
          /Team overview/,
        );
        await expect(
          settings.getByText("Every widget reads team team-a alone"),
        ).toBeVisible();
        await settings
          .getByRole("button", { name: "Done", exact: true })
          .click();
        await expect(form.getByText("9 of 24 widgets")).toBeVisible();
        expect(await probe(page)).toEqual(clean);

        await form.getByRole("button", { name: "Add widget" }).click();
        const dialog = page.getByRole("dialog", { name: "Add widget" });
        await expect(dialog.getByLabel("Widget title")).toHaveValue(
          "Requests over time",
        );
        // The preview follows the form.
        await expect(
          dialog.getByRole("img", { name: "Requests over time, line chart" }),
        ).toBeVisible();
        await dialog.getByLabel("Chart", { exact: true }).selectOption("bar");
        await dialog
          .getByLabel("Group by", { exact: true })
          .selectOption("model");
        await expect(
          dialog.getByRole("img", { name: "Requests over time, bar chart" }),
        ).toBeVisible();
        expect(await probe(page)).toEqual(clean);
        await dialog.getByRole("radio", { name: /Single metric/ }).check();
        await dialog
          .getByLabel("Metric", { exact: true })
          .selectOption("errors");
        await dialog
          .getByLabel("Widget title")
          .fill("Errors of the checkout key");
        await dialog
          .getByLabel("Widget description")
          .fill("What the on-call reads first");
        await dialog.getByRole("button", { name: "Add a filter" }).click();
        await dialog
          .getByLabel("Filter 1", { exact: true })
          .selectOption("key_id");
        await dialog
          .getByLabel("Filter 1: values")
          .fill("key_checkout, key_cart");
        await expect(dialog.getByText("42", { exact: true })).toBeVisible();
        // "42" already shows from the preview before the filter: wait for the
        // preview that carries it (a loaded runner fails a read taken here).
        await expect
          .poll(() => calls.previews.at(-1)?.widget?.filters)
          .toEqual({ key_id: ["key_checkout", "key_cart"] });
        const preview = calls.previews.at(-1);
        expect(preview.widget).toMatchObject({
          type: "single_metric",
          source: "usage",
          metric: "errors",
          title: "Errors of the checkout key",
          filters: { key_id: ["key_checkout", "key_cart"] },
        });
        // The preview is narrowed as the saved dashboard will be.
        expect(preview).toMatchObject({ visibility: "team", team: "team-a" });
        expect(preview.widget.group_by).toBeUndefined();
        expect(await probe(page)).toEqual(clean);
        await dialog.getByRole("button", { name: "Add widget" }).click();
        await expect(dialog).toHaveCount(0);
        await expect(
          page.getByRole("region", { name: "Errors of the checkout key" }),
        ).toBeVisible();
        await expect(
          form.getByText("10 of 24 widgets · unsaved changes"),
        ).toBeVisible();
        // Reorder and remove are part of the draft until it is saved.
        await page
          .getByRole("button", {
            name: "Move Errors of the checkout key earlier",
          })
          .click();
        await page.getByRole("button", { name: "Remove Spend" }).click();
        expect(calls.writes).toEqual([]);
        await form.getByRole("button", { name: "Save", exact: true }).click();
        await expect(page.getByText("Saved as version 3.")).toBeVisible();
        expect(calls.writes).toHaveLength(1);
        const saved = calls.writes[0].body;
        expect(saved.version).toBe(2);
        expect(saved).toMatchObject({ visibility: "team", team: "team-a" });
        expect(
          saved.definition.widgets.map((w) => w.title ?? w.library),
        ).toEqual([
          "Requests",
          "Helpfulness pass rate",
          "Requests by model",
          "Failed traces",
          "Latency of another team",
          "Models side by side",
          "lw_0123456789abcdef01234567",
          "Errors of the checkout key",
          "How to read this page",
        ]);
        // A link is saved as a link: its place and size, nothing it shows.
        expect(saved.definition.widgets.find((w) => w.library)).toEqual({
          id: "w_linked",
          library: "lw_0123456789abcdef01234567",
          size: "small",
        });
        await expect(page).toHaveURL(new RegExp(`#/dashboards/${id}$`));
      });

      test(`versions are listed, viewed and restored, ${at}`, async ({
        page,
      }) => {
        const calls = await setup(page, { width, theme });
        await page.goto(`/ui/#/dashboards/${id}`);
        await page.getByRole("button", { name: "Versions" }).click();
        const drawer = page.getByRole("dialog", { name: "Versions" });
        await expect(drawer.getByText("Version 2 (current)")).toBeVisible();
        await expect(drawer.getByText(/by usr_rui/)).toBeVisible();
        expect(await probe(page)).toEqual(clean);
        calls.data.length = 0;
        await drawer.getByRole("button", { name: "View", exact: true }).click();
        await expect(drawer).toHaveCount(0);
        await expect(page.getByText(/You are viewing version 1/)).toBeVisible();
        await expect(
          page.getByRole("heading", {
            level: 1,
            name: "Team overview, first draft",
          }),
        ).toBeVisible();
        await expect
          .poll(() => calls.data.at(-1))
          .toMatchObject({
            widget: "w_requests",
            version: "1",
          });
        // An old version is read, never edited.
        await expect(
          page.getByRole("button", { name: "Edit", exact: true }),
        ).toHaveCount(0);
        expect(await probe(page)).toEqual(clean);
        await page.getByRole("button", { name: "Versions" }).click();
        await drawer
          .getByRole("button", { name: "Restore", exact: true })
          .click();
        expect(calls.writes).toEqual([]);
        await drawer
          .getByRole("button", { name: "Confirm restore of version 1" })
          .click();
        await expect(page.getByText("Restored as version 3.")).toBeVisible();
        expect(calls.writes).toEqual([
          {
            method: "POST",
            path: `/dashboards/${id}/versions/1/restore`,
            body: { version: 2 },
          },
        ]);
      });
    }

  for (const theme of ["dark", "light"])
    for (const width of [1440, 390]) {
      const at = `${theme} at ${width}px`;

      test(`a table, a library link and a built-in dashboard, ${at}`, async ({
        page,
      }) => {
        const calls = await setup(page, { width, theme });
        await page.goto(`/ui/#/dashboards/${id}`);
        // A table: one row per group, each metric in its unit.
        const table = page
          .getByRole("region", { name: "Models side by side" })
          .getByRole("table", { name: "Models side by side" });
        await expect(table.getByRole("columnheader")).toHaveText([
          "Model",
          "Requests",
          "Error rate",
          "Latency, p95",
          "Cost",
        ]);
        await expect(
          table.getByRole("row").nth(1).getByRole("cell"),
        ).toHaveText(["chat-default", "4,000", "1%", "840 ms", "$120.50"]);
        await expect(table.getByRole("cell", { name: "No data" })).toHaveCount(
          1,
        );
        // A link shows the library's widget, marked as the library's.
        const linked = page.getByRole("region", { name: "Errors of the team" });
        await expect(
          linked.getByText("Library", { exact: true }),
        ).toBeVisible();
        await expect(linked.getByText("42", { exact: true })).toBeVisible();
        expect(await probe(page)).toEqual(clean);

        // Built-in dashboards are listed with the other dashboards and can be copied.
        await page.goto("/ui/#/dashboards");
        const builtins = page.getByRole("region", {
          name: "Dashboards",
          exact: true,
        });
        await expect(
          builtins.getByText("Built in", { exact: true }).first(),
        ).toBeVisible();
        expect(await probe(page)).toEqual(clean);
        await builtins
          .getByRole("button", { name: /^Traffic and errors/ })
          .click();
        await expect(page).toHaveURL(/#\/dashboards\/dbb_traffic$/);
        await expect(
          page.getByText(/Built in: it reads what you may read/),
        ).toBeVisible();
        await expect(
          page.getByRole("button", { name: "Edit", exact: true }),
        ).toHaveCount(0);
        await expect(
          page.getByRole("button", { name: "Versions" }),
        ).toHaveCount(0);
        await expect(
          page
            .getByRole("region", { name: "Requests", exact: true })
            .getByText("123.5K"),
        ).toBeVisible();
        expect(await probe(page)).toEqual(clean);
        await page.getByRole("button", { name: "Copy", exact: true }).click();
        const copy = page.getByRole("dialog", { name: "Copy dashboard" });
        await expect(copy.getByLabel("Name of the copy")).toHaveValue(
          "Traffic and errors",
        );
        await copy.getByLabel("Name of the copy").fill("Platform traffic");
        await copy.getByLabel("Shared with").selectOption("team");
        expect(await probe(page)).toEqual(clean);
        await copy.getByRole("button", { name: "Copy dashboard" }).click();
        await expect(page).toHaveURL(/#\/dashboards\/db_e{24}\/edit$/);
        expect(calls.writes).toEqual([
          {
            method: "POST",
            path: "/dashboards/dbb_traffic/copy",
            body: {
              name: "Platform traffic",
              visibility: "team",
              team: "team-a",
            },
          },
        ]);
      });

      test(`the library, a table in the builder and the experiments source, ${at}`, async ({
        page,
      }) => {
        const calls = await setup(page, { width, theme });
        await page.goto(`/ui/#/dashboards/${id}/edit`);
        const form = page.getByRole("region", { name: "Dashboard builder" });
        // The library lists what the session sees and links it.
        await form.getByRole("button", { name: "Add from library" }).click();
        const drawer = page.getByRole("dialog", { name: "Widget library" });
        await expect(drawer.getByText("Single metric · Errors")).toBeVisible();
        await drawer.getByRole("button", { name: "More information" }).click();
        await expect(
          drawer
            .getByRole("tooltip")
            .filter({ hasText: "1 of 100 library widgets" }),
        ).toBeVisible();
        expect(await probe(page)).toEqual(clean);
        await page.keyboard.press("Escape");
        await expect(drawer.getByRole("tooltip")).toHaveCount(0);
        await drawer
          .getByRole("button", {
            name: "Add Errors of the team to this dashboard",
          })
          .click();
        await expect(drawer).toHaveCount(0);
        await expect(
          form.getByText("10 of 24 widgets · unsaved changes"),
        ).toBeVisible();
        await expect(
          page.getByRole("region", { name: "Errors of the team" }),
        ).toHaveCount(2);

        // A table over experiment results, by run, kept in the library.
        await form.getByRole("button", { name: "Add widget" }).click();
        const dialog = page.getByRole("dialog", { name: "Add widget" });
        await dialog.getByRole("radio", { name: /Table/ }).check();
        await dialog
          .getByLabel("Data", { exact: true })
          .selectOption("experiments");
        await expect(
          dialog.getByRole("list", { name: "Columns" }).getByRole("listitem"),
        ).toHaveText([/Evaluation results/, /Pass rate/]);
        await expect(
          dialog.getByLabel("One row per", { exact: true }),
        ).toHaveValue("experiment_run");
        await dialog.getByLabel("Add a column").selectOption("mean_score");
        await dialog.getByLabel("Widget title").fill("Runs compared");
        await expect(
          dialog.getByRole("table", { name: "Runs compared" }),
        ).toBeVisible();
        expect(calls.previews.at(-1).widget).toMatchObject({
          type: "table",
          source: "experiments",
          metrics: ["evaluations", "pass_rate", "mean_score"],
          group_by: "experiment_run",
          limit: 10,
        });
        expect(await probe(page)).toEqual(clean);
        await dialog.getByRole("button", { name: "Save to library" }).click();
        await expect(dialog).toHaveCount(0);
        await expect(
          page.getByText(/Runs compared is in the library now/),
        ).toBeVisible();
        const made = calls.writes.at(-1);
        expect(made).toMatchObject({
          method: "POST",
          path: "/dashboard-widgets",
          body: { visibility: "team", team: "team-a" },
        });
        // The library keeps what the widget shows, never an id or a size.
        expect(made.body.widget.id).toBeUndefined();
        expect(made.body.widget.size).toBeUndefined();
        expect(made.body.widget.title).toBe("Runs compared");

        // Editing a linked widget edits the library's, for every dashboard.
        await page
          .getByRole("button", { name: "Edit Errors of the team" })
          .first()
          .click();
        const library = page.getByRole("dialog", {
          name: "Edit library widget",
        });
        await expect(
          library.getByText(/saving it changes every dashboard that links it/),
        ).toBeVisible();
        await library.getByLabel("Widget title").fill("Errors, every model");
        await library
          .getByRole("button", { name: "Save library widget" })
          .click();
        await expect(library).toHaveCount(0);
        expect(calls.writes.at(-1)).toMatchObject({
          method: "PUT",
          path: "/dashboard-widgets/lw_0123456789abcdef01234567",
          body: { version: 3, visibility: "team", team: "team-a" },
        });
        await expect(
          page.getByRole("region", { name: "Errors, every model" }),
        ).toHaveCount(2);
        // Unlinking keeps a copy in the dashboard.
        await page
          .getByRole("button", {
            name: "Unlink Errors, every model from the library",
          })
          .first()
          .click();
        await form.getByRole("button", { name: "Save", exact: true }).click();
        await expect(page.getByText("Saved as version 3.")).toBeVisible();
        const saved = calls.writes.at(-1).body.definition.widgets;
        expect(saved.filter((w) => w.library).map((w) => w.library)).toEqual([
          "lw_0123456789abcdef01234567",
          "lw_ffffffffffffffffffffffff",
        ]);
        expect(saved.find((w) => w.id === "w_linked")).toMatchObject({
          type: "single_metric",
          title: "Errors, every model",
          metric: "errors",
        });
      });
    }

  for (const theme of ["dark", "light"])
    for (const width of [1440, 390]) {
      test(`a Traces chart is added to a dashboard, ${theme} at ${width}px`, async ({
        page,
      }) => {
        const calls = await setup(page, { width, theme });
        await page.goto(
          "/ui/#/traces?scope=spans&q=" + encodeURIComponent("status:error"),
        );
        await openFold(page, "Query figures and chart");
        // The chart is on by default; the button sits beside its controls.
        await expect(page.getByLabel("Chart", { exact: true })).toBeChecked();
        await page.getByRole("button", { name: "Add to dashboard" }).click();
        const form = formDialog(page, "Add this chart to a dashboard");
        // The dashboards the session may edit, and a new one.
        await expect(form.getByLabel("Dashboard", { exact: true })).toHaveValue(
          id,
        );
        await expect(form.getByLabel("Widget title")).toHaveValue("Spans");
        await form.getByLabel("Widget title").fill("Failed spans");
        expect(await probe(page)).toEqual(clean);
        await form.getByRole("button", { name: "Add widget" }).click();
        await expect(
          page
            .getByRole("status")
            .filter({ hasText: /Added to Team overview.* as version 3\./ }),
        ).toBeVisible();
        expect(calls.writes).toHaveLength(1);
        const saved = calls.writes[0].body;
        expect(saved.version).toBe(2);
        expect(saved.definition.widgets).toHaveLength(10);
        // The widget keeps the screen's own rows and query.
        expect(saved.definition.widgets.at(-1)).toMatchObject({
          type: "time_series",
          title: "Failed spans",
          source: "traces",
          scope: "spans",
          query: "status:error",
          metric: "count",
          chart: "bar",
        });
        // The links it already had are kept as links.
        expect(
          saved.definition.widgets.find((w) => w.id === "w_linked"),
        ).toEqual({
          id: "w_linked",
          library: "lw_0123456789abcdef01234567",
          size: "small",
        });
        await page.getByRole("link", { name: "Open the dashboard" }).click();
        await expect(page).toHaveURL(new RegExp(`#/dashboards/${id}$`));
        await expect(
          page.getByRole("region", { name: "Failed spans" }),
        ).toBeVisible();
      });
    }

  test("widgets are dragged to another place and resized by their edge", async ({
    page,
  }) => {
    const calls = await setup(page, { width: 1440 });
    await page.goto(`/ui/#/dashboards/${id}/edit`);
    const form = page.getByRole("region", { name: "Dashboard builder" });
    await form.waitFor();
    const order = () =>
      page
        .locator(".dash-grid > section")
        .evaluateAll((all) => all.map((el) => el.getAttribute("data-widget")));
    expect((await order()).slice(0, 3)).toEqual([
      "w_requests",
      "w_cost",
      "w_passrate",
    ]);
    // Drag the third widget onto the first: it takes its place.
    await page
      .locator('[data-widget="w_passrate"] header')
      .dragTo(page.locator('[data-widget="w_requests"]'));
    expect((await order()).slice(0, 3)).toEqual([
      "w_passrate",
      "w_requests",
      "w_cost",
    ]);
    // Resize from the keyboard, then by dragging the edge to the end of
    // the row: the widget starts at the third column, so it takes four.
    const requests = page.locator('[data-widget="w_requests"]');
    await expect(requests).toHaveClass(/dash-size-small/);
    await requests
      .getByRole("button", { name: /^Resize Requests/ })
      .press("ArrowRight");
    await expect(requests).toHaveClass(/dash-size-medium/);
    const handle = requests.getByRole("button", { name: /^Resize Requests/ });
    const grid = await page.locator(".dash-grid").boundingBox();
    const box = await handle.boundingBox();
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    await page.mouse.down();
    await page.mouse.move(grid.x + grid.width - 4, box.y + box.height / 2, {
      steps: 6,
    });
    await page.mouse.up();
    await expect(requests).toHaveClass(/dash-size-large/);
    expect(await probe(page)).toEqual(clean);
    await form.getByRole("button", { name: "Save", exact: true }).click();
    await expect(page.getByText("Saved as version 3.")).toBeVisible();
    const saved = calls.writes[0].body.definition.widgets;
    expect(saved.slice(0, 3).map((w) => w.id)).toEqual([
      "w_passrate",
      "w_requests",
      "w_cost",
    ]);
    expect(saved[1].size).toBe("large");
  });

  test("leaving the builder through the rail asks before it drops changes", async ({
    page,
  }) => {
    await setup(page, { width: 1440 });
    await page.goto(`/ui/#/dashboards/${id}/edit`);
    const form = page.getByRole("region", { name: "Dashboard builder" });
    await form.getByRole("button", { name: "Dashboard settings" }).click();
    const settings = formDialog(page, "Dashboard settings");
    await settings.getByLabel("Dashboard name").fill("Renamed");
    await settings.getByRole("button", { name: "Done", exact: true }).click();
    const rail = page.locator(".sidebar nav");
    let asked = 0;
    page.once("dialog", (d) => {
      asked++;
      void d.dismiss();
    });
    await rail.getByRole("button", { name: "Usage" }).click();
    await form.getByRole("button", { name: "Dashboard settings" }).click();
    await expect(settings.getByLabel("Dashboard name")).toHaveValue("Renamed");
    await settings.getByRole("button", { name: "Done", exact: true }).click();
    await expect(page).toHaveURL(new RegExp(`#/dashboards/${id}/edit$`));
    expect(asked).toBe(1);
    page.once("dialog", (d) => {
      asked++;
      void d.accept();
    });
    await rail.getByRole("button", { name: "Usage" }).click();
    await expect(page).toHaveURL(/#\/analytics$/);
    expect(asked).toBe(2);
    // Without changes the rail asks nothing.
    await page.goto(`/ui/#/dashboards/${id}/edit`);
    await page.getByRole("region", { name: "Dashboard builder" }).waitFor();
    page.once("dialog", () => {
      asked++;
    });
    await rail.getByRole("button", { name: "Usage" }).click();
    await expect(page).toHaveURL(/#\/analytics$/);
    expect(asked).toBe(2);
  });

  test("a new dashboard is created private and opens in the builder", async ({
    page,
  }) => {
    const calls = await setup(page, { width: 1440, list: [] });
    await page.goto("/ui/#/dashboards");
    await expect(page.getByText("No saved dashboards yet.")).toBeVisible();
    await page.getByRole("button", { name: "New dashboard" }).first().click();
    const form = formDialog(page, "New dashboard");
    await form.getByLabel("Dashboard name").fill("On-call board");
    await expect(form.getByLabel("Dashboard description")).toBeHidden();
    await form.getByRole("button", { name: "Create dashboard" }).click();
    await expect(page).toHaveURL(/#\/dashboards\/db_f{24}\/edit$/);
    expect(calls.writes[0].body).toMatchObject({
      name: "On-call board",
      visibility: "private",
      definition: { schema: 1, range: "24h", widgets: [] },
    });
    await expect(
      page.getByText("This dashboard has no widgets yet"),
    ).toBeVisible();
  });

  test("a dashboard is deleted only after its name is confirmed", async ({
    page,
  }) => {
    const calls = await setup(page, { width: 1440 });
    await page.goto(`/ui/#/dashboards/${id}/edit`);
    await page.getByRole("button", { name: "Delete dashboard" }).click();
    expect(calls.writes).toEqual([]);
    await page
      .getByRole("button", {
        name: /^Delete Team overview .* and its versions$/,
      })
      .click();
    await expect(page).toHaveURL(/#\/dashboards$/);
    expect(calls.writes).toEqual([
      { method: "DELETE", path: `/dashboards/${id}?version=2` },
    ]);
  });

  test("unsaved changes are not lost to a slip", async ({ page }) => {
    const calls = await setup(page, { width: 1440 });
    await page.goto(`/ui/#/dashboards/${id}/edit`);
    const form = page.getByRole("region", { name: "Dashboard builder" });
    await form.getByRole("button", { name: "Dashboard settings" }).click();
    const settings = formDialog(page, "Dashboard settings");
    await settings.getByLabel("Dashboard name").fill("Renamed");
    await settings.getByRole("button", { name: "Done", exact: true }).click();
    // Leaving the builder asks first; declining keeps the draft.
    page.once("dialog", (d) => d.dismiss());
    await page.getByRole("button", { name: "All dashboards" }).click();
    await form.getByRole("button", { name: "Dashboard settings" }).click();
    await expect(settings.getByLabel("Dashboard name")).toHaveValue("Renamed");
    await settings.getByRole("button", { name: "Done", exact: true }).click();
    // A widget form with changes ignores Escape; an untouched one closes.
    await form.getByRole("button", { name: "Add widget" }).click();
    const dialog = page.getByRole("dialog", { name: "Add widget" });
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await form.getByRole("button", { name: "Add widget" }).click();
    await dialog.getByLabel("Widget title").fill("Kept");
    await page.keyboard.press("Escape");
    await expect(dialog.getByLabel("Widget title")).toHaveValue("Kept");
    await dialog.getByRole("button", { name: "Cancel" }).click();
    await expect(dialog).toHaveCount(0);
    // Discarding reads the dashboard again, so a later save carries the
    // version that is stored.
    const reads = [];
    page.on("request", (r) => {
      if (r.method() === "GET" && r.url().endsWith(`/dashboards/${id}`))
        reads.push(r.url());
    });
    await form.getByRole("button", { name: "Discard changes" }).click();
    await expect(page).toHaveURL(new RegExp(`#/dashboards/${id}$`));
    await expect.poll(() => reads.length).toBe(1);
    expect(calls.writes).toEqual([]);
  });

  test("a reader without dashboards:save reads and changes nothing", async ({
    page,
  }) => {
    const calls = await setup(page, {
      width: 1440,
      save: false,
      list: [dashboard({ can_edit: false, can_delete: false, own: false })],
    });
    await page.goto("/ui/#/dashboards");
    await expect(
      page.getByRole("region", { name: "Dashboards" }).getByText("Team team-a"),
    ).toBeVisible();
    await expect(
      page.getByRole("button", { name: "New dashboard" }),
    ).toHaveCount(0);
    // The builder's address shows the dashboard, not the builder.
    await page.goto(`/ui/#/dashboards/${id}/edit`);
    await expect(
      page.getByRole("region", { name: "Requests", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("button", { name: "Edit", exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByRole("region", { name: "Dashboard builder" }),
    ).toHaveCount(0);
    await page.getByRole("button", { name: "Versions" }).click();
    await expect(
      page.getByRole("dialog", { name: "Versions" }).getByText("Version 1"),
    ).toBeVisible();
    await expect(page.getByRole("button", { name: "Restore" })).toHaveCount(0);
    expect(calls.writes).toEqual([]);
    expect(calls.previews).toEqual([]);
  });

  test("a dashboard that is not shared with the reader says so", async ({
    page,
  }) => {
    await setup(page, { width: 390, list: [] });
    await page.goto(`/ui/#/dashboards/${id}`);
    await expect(
      page.getByText(
        "This dashboard does not exist, or is not shared with you",
      ),
    ).toBeVisible();
    await page.getByRole("button", { name: "All dashboards" }).click();
    await expect(page).toHaveURL(/#\/dashboards$/);
  });

  test("with the flag off the rail has no Dashboards", async ({ page }) => {
    await setup(page, { width: 1440, flag: false });
    await page.goto("/ui/");
    await expect(page.locator(".sidebar nav")).toBeVisible();
    await expect(
      page.locator(".sidebar nav").getByRole("button", { name: "Usage" }),
    ).toBeVisible();
    await expect(
      page.locator(".sidebar nav").getByRole("button", { name: "Dashboards" }),
    ).toHaveCount(0);
  });
});

// Screenshots for a reader of the task record (not assertions): written
// only when DASHBOARD_SHOTS names a folder.
if (process.env.DASHBOARD_SHOTS) {
  for (const theme of ["dark", "light"])
    for (const width of [1440, 390]) {
      test(`screenshots, ${theme} at ${width}px`, async ({ page }) => {
        await setup(page, { width, theme });
        const shot = (name) =>
          page.screenshot({
            path: `${process.env.DASHBOARD_SHOTS}/${name}-${theme}-${width}.png`,
            fullPage: true,
          });
        await page.goto("/ui/#/dashboards");
        await page.getByRole("region", { name: "Dashboards" }).waitFor();
        await shot("list");
        await page.goto(`/ui/#/dashboards/${id}`);
        await page
          .getByRole("img", { name: "Requests by model, line chart" })
          .waitFor();
        await page.waitForLoadState("networkidle");
        await shot("dashboard");
        await page.getByRole("button", { name: "Edit", exact: true }).click();
        await page.getByRole("button", { name: "Add widget" }).click();
        await page
          .getByRole("img", { name: "Requests over time, line chart" })
          .waitFor();
        await shot("builder");
      });
    }
}
