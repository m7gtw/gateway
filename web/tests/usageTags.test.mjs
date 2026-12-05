import { test } from "node:test";
import assert from "node:assert/strict";
import {
  parseUsageTagFilter,
  appendUsageTagQuery,
  validUsageTagSnapshot,
} from "../src/usageTags.ts";
import {
  analyticsQuery,
  initialAnalyticsFilters,
} from "../src/analyticsQuery.ts";
import { buildLogQuery, defaultLogFilters } from "../src/logQuery.ts";
import {
  durableUsageQuery,
  initialDurableFilters,
} from "../src/durableUsage.ts";
import { usageTagExampleFor } from "../src/usageTagExamples.ts";
test("tag filters reject duplicate decoded names, coercion and excess pairs before fetch", () => {
  for (const text of [
    "null",
    "[]",
    '{"env":null}',
    '{"env":1}',
    '{"env":{}}',
    '{"env":"prod","\\u0065nv":"dev"}',
    '{"env":"prod"} {}',
    '{"env":"a b"}',
    '{"a":"1","b":"2","c":"3","d":"4","e":"5"}',
  ])
    assert.throws(() => parseUsageTagFilter(text));
  assert.deepEqual(
    { ...parseUsageTagFilter('{"env":"retired","app":"batch"}') },
    { env: "retired", app: "batch" },
  );
});
test("all usage query builders preserve four historical AND tags without requiring current taxonomy", () => {
  const tags = JSON.stringify({
    env: "retired",
    app: "batch",
    stage: "old",
    region: "south",
  });
  const now = new Date();
  for (const query of [
    analyticsQuery(
      { ...initialAnalyticsFilters(null), tags, tag_dimension: "env" },
      now,
    ),
    buildLogQuery({ ...defaultLogFilters, tags }, 0, now),
    durableUsageQuery({ ...initialDurableFilters(null), tags }, now),
  ])
    assert.deepEqual(
      JSON.parse(new URLSearchParams(query).get("tags")),
      JSON.parse(tags),
    );
  const q = new URLSearchParams();
  appendUsageTagQuery(q, tags, "env");
  assert.equal(q.get("tag_dimension"), "env");
  assert.throws(() =>
    durableUsageQuery(
      { ...initialDurableFilters(null), tag_dimension: "env" },
      now,
    ),
  );
});
test("malformed policy snapshots cannot become a zero count or crash the editor", () => {
  for (const value of [
    {},
    null,
    { version: 0, effective: null },
    {
      version: 1,
      source: "yaml",
      base_fingerprint: "a".repeat(64),
      effective: { allowed_values: null },
    },
    {
      version: 1,
      source: "yaml",
      base_fingerprint: "a".repeat(64),
      effective: { allowed_values: { env: ["prod", "prod"] } },
    },
  ])
    assert.equal(validUsageTagSnapshot(value), false);
  assert.equal(
    validUsageTagSnapshot({
      version: 1,
      source: "yaml",
      base_fingerprint: "a".repeat(64),
      effective: { allowed_values: {} },
    }),
    true,
  );
});
test("tag policy curl reads current global version and preserves raw reviewed JSON for strict server parsing", () => {
  const value = usageTagExampleFor(
    { method: "PUT", path: "/api/v1/admin/usage-tags" },
    "http://localhost:8080",
  );
  assert.match(value, /POLICY_VERSION=\$\(jq -er .version/);
  assert.match(value, /expected_base_fingerprint/);
  assert.match(value, /cat "\$USAGE_TAG_POLICY_FILE"/);
  assert.match(value, /X-CSRF-Token/);
  assert.doesNotMatch(value, /--slurpfile/);
});
test("team defaults snapshots reject malformed maps, unknown enums and excessive merged metadata", () => {
  const valid = {
    version: 1,
    source: "yaml",
    base_fingerprint: "a".repeat(64),
    effective: {
      allowed_values: { env: ["prod", "dev"] },
      defaults_by_team: { platform: { env: "prod" } },
    },
  };
  assert.equal(validUsageTagSnapshot(valid), true);
  for (const defaults of [
    null,
    [],
    { "bad team": { env: "prod" } },
    { platform: null },
    { platform: {} },
    { platform: { env: "other" } },
    { platform: { unknown: "prod" } },
    { platform: { env: ["prod"] } },
  ])
    assert.equal(
      validUsageTagSnapshot({
        ...valid,
        effective: { ...valid.effective, defaults_by_team: defaults },
      }),
      false,
    );
  assert.equal(
    validUsageTagSnapshot({
      ...valid,
      effective: { ...valid.effective, defaults_by_team: {} },
    }),
    true,
  );
});
