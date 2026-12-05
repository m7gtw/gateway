import { test } from "node:test";
import assert from "node:assert/strict";
import {
  allTeams,
  analyticsQuery,
  analyticsWindow,
  initialAnalyticsFilters,
  readerOrganization,
  usageFilters,
  denseTimeline,
  ratio,
  tokenCoverage,
} from "../src/analyticsQuery.ts";
const now = new Date("2026-10-23T18:00:00Z");
test("analytics query composes exact routing and identity filters without rewriting IDs", () => {
  const filters = {
    ...initialAnalyticsFilters(null),
    provider: "deepinfra",
    model: "public/model",
    principal: "service-a",
    team: "team_a",
    key_id: "key_a",
    operation: "embeddings",
  };
  const q = new URLSearchParams(analyticsQuery(filters, now));
  assert.equal(q.get("from"), "2026-10-22T18:00:00.000Z");
  for (const key of [
    "provider",
    "model",
    "principal",
    "team",
    "key_id",
    "operation",
  ])
    assert.equal(q.get(key), filters[key]);
});
test("analytics custom range rejects reversed, future, invalid and excessive windows before fetch", () => {
  for (const [from, to] of [
    ["bad", "2026-10-23T18:00:00Z"],
    ["2026-10-24", "2026-10-25"],
    ["2026-10-23T18:00:00Z", "2026-10-23T18:00:00Z"],
    ["2026-01-01", "2026-10-23"],
  ])
    assert.throws(() =>
      analyticsWindow(
        { ...initialAnalyticsFilters(null), range: "custom", from, to },
        now,
      ),
    );
  assert.equal(
    new Date(
      analyticsWindow(
        { ...initialAnalyticsFilters(null), range: "90d" },
        now,
      ).from,
    ).getTime(),
    now.getTime() - 90 * 86400000,
  );
  assert.throws(() =>
    analyticsQuery(
      { ...initialAnalyticsFilters(null), principal: "a\nb" },
      now,
    ),
  );
});
test("team-scoped defaults preserve an explicit membership; global scope does not invent a team", () => {
  assert.equal(
    initialAnalyticsFilters({
      admin_role: "user",
      viewer_team_ids: ["team_allowed"],
    }).team,
    "team_allowed",
  );
  assert.equal(
    initialAnalyticsFilters({ admin_role: "admin", viewer_team_ids: [] }).team,
    "",
  );
});
test("empty stored buckets have zero event counts but no fabricated latency measurement", () => {
  const result = denseTimeline({
    from: "2026-10-23T16:15:00Z",
    to: "2026-10-23T18:00:00Z",
    bucket_seconds: 3600,
    timeline: [
      {
        time: "2026-10-23T17:00:00Z",
        requests: 2,
        errors: 0,
        average_latency_ms: 40,
        p95_latency_ms: 70,
      },
    ],
  });
  assert.equal(result.length, 2);
  assert.equal(result[0].requests, 0);
  assert.equal(result[0].p95_latency_ms, undefined);
  assert.equal(result[1].p95_latency_ms, 70);
  assert.equal(ratio(0, 0), null);
  assert.equal(ratio(0, 4), 0);
});

test("rollup-backed P95 is dropped, never drawn as a zero latency", async () => {
  const { dropMergedP95 } = await import("../src/analyticsQuery.ts");
  const row = (p95, unavailable) => ({
    name: "m",
    requests: 1,
    errors: 0,
    input_tokens: 0,
    output_tokens: 0,
    p95_latency_ms: p95,
    ...(unavailable ? { p95_unavailable: true } : {}),
  });
  const report = {
    from: "2026-10-01T00:00:00Z",
    to: "2026-10-20T00:00:00Z",
    summary: { requests: 1, p95_latency_ms: 0, p95_unavailable: true },
    timeline: [
      {
        time: "2026-10-02T00:00:00Z",
        requests: 1,
        errors: 0,
        p95_latency_ms: 0,
        p95_unavailable: true,
      },
    ],
    by_model: [row(0, true)],
    by_provider: [row(42, false)],
    by_principal: [],
    by_team: [],
    by_key: [],
    by_operation: [],
    recent: [],
  };
  const clean = dropMergedP95(report);
  assert.equal(clean.timeline[0].p95_latency_ms, undefined);
  assert.equal(clean.by_model[0].p95_latency_ms, undefined);
  assert.equal(clean.by_provider[0].p95_latency_ms, 42);
  assert.equal(report.by_model[0].p95_latency_ms, 0, "input is not mutated");
});
test("an organization administrator's Usage reads its organization until a team is chosen", () => {
  const orgAdmin = {
    admin_role: "team_admin",
    admin_organization_id: "org_acme",
    viewer_team_ids: ["team_a", "team_b"],
  };
  assert.equal(readerOrganization(orgAdmin), "org_acme");
  const opening = usageFilters(orgAdmin);
  assert.equal(opening.team, "");
  assert.equal(allTeams(opening), true);
  let q = new URLSearchParams(analyticsQuery(opening, now));
  assert.equal(q.get("organization"), "org_acme");
  assert.equal(q.has("team"), false);
  // A chosen team is read as the team: the organization is not sent.
  q = new URLSearchParams(analyticsQuery({ ...opening, team: "team_b" }, now));
  assert.equal(q.get("team"), "team_b");
  assert.equal(q.has("organization"), false);
  // The screens that read one team keep the first team and no organization.
  assert.equal(initialAnalyticsFilters(orgAdmin).team, "team_a");
  assert.equal(initialAnalyticsFilters(orgAdmin).organization, undefined);
  // A team role has no organization to read, whatever the configuration
  // says; a gateway-wide role reads every team with no organization.
  for (const config of [
    { admin_role: "team_admin", viewer_team_ids: ["team_a"] },
    { admin_role: "team_viewer", viewer_team_ids: ["team_a"] },
    { admin_role: "user", viewer_team_ids: ["team_a"] },
  ]) {
    assert.equal(readerOrganization(config), "");
    assert.deepEqual(usageFilters(config), initialAnalyticsFilters(config));
    assert.equal(
      new URLSearchParams(analyticsQuery(usageFilters(config), now)).has(
        "organization",
      ),
      false,
    );
  }
  const admin = {
    admin_role: "admin",
    admin_organization_id: "org_acme",
    viewer_team_ids: [],
  };
  assert.equal(readerOrganization(admin), "");
  assert.equal(allTeams(usageFilters(admin)), false);
  assert.throws(() =>
    analyticsQuery({ ...opening, organization: "org:acme/x" }, now),
  );
});

// 43 token reports over 40 client requests read 107.5%; the reports
// are counted over the 46 calls.
test("token coverage divides by calls and never passes 100%", () => {
  assert.equal(ratio(43, 40), 107.5);
  assert.equal(tokenCoverage(43, 46)?.toFixed(1), "93.5");
  assert.equal(tokenCoverage(46, 46), 100);
  assert.equal(tokenCoverage(0, 46), 0);
  assert.equal(tokenCoverage(0, 0), null);
  assert.equal(tokenCoverage(3, undefined), null);
  assert.equal(tokenCoverage(undefined, 3), null);
  assert.equal(tokenCoverage(47, 46), null);
});
