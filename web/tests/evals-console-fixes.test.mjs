import test from "node:test";
import assert from "node:assert/strict";
import {
  compareHash,
  compareQuery,
  latestRuns,
  parseCompareHash,
} from "../src/evalsCompareLink.ts";
import {
  csvField,
  pageLabel,
  parsePrefs,
  prefsKey,
  saveView,
  toCSV,
} from "../src/listPrefs.ts";
import {
  exactDecimal,
  formatSignedDelta,
  formatSignedUSD,
  ledgerCostCSV,
} from "../src/format.ts";

// The comparison's address restores it exactly.
test("a comparison link round-trips runs, baseline and both filters", () => {
  const view = {
    runs: ["run_a", "run_b", "run_c"],
    baseline: "run_b",
    items: "regressed",
    score: { score: "correct", op: "eq", value: "false", run: "run_c" },
  };
  const hash = compareHash(view);
  assert.equal(
    hash,
    "#/evals/compare?runs=run_a,run_b,run_c&baseline=run_b&items=regressed&score=correct&op=eq&value=false&score_run=run_c",
  );
  assert.deepEqual(parseCompareHash(hash), view);
  // Defaults: the first run is the baseline, all items, no score filter.
  assert.deepEqual(parseCompareHash("#/evals/compare?runs=a,b"), {
    runs: ["a", "b"],
    baseline: "a",
    items: "all",
    score: null,
  });
  // A name with spaces and an operator survive encoding.
  const spaced = {
    runs: ["a", "b"],
    baseline: "a",
    items: "all",
    score: { score: "tone check", op: "gte", value: "4.5", run: "" },
  };
  assert.deepEqual(parseCompareHash(compareHash(spaced)), spaced);
});

test("a comparison link that cannot be a comparison is ignored", () => {
  for (const hash of [
    "#/evals",
    "#/evals/compare",
    "#/evals/compare?runs=a",
    "#/evals/compare?runs=a,a",
    "#/evals/compare?runs=a,b,c,d,e,f",
    "#/evals/compare?runs=a,b%3Cscript%3E",
    "#/evals/compared?runs=a,b",
  ])
    assert.equal(parseCompareHash(hash), null, hash);
  // An unknown baseline, filter, operator or score run falls back.
  assert.deepEqual(
    parseCompareHash(
      "#/evals/compare?runs=a,b&baseline=x&items=better&score=s&op=like&value=1",
    ),
    { runs: ["a", "b"], baseline: "a", items: "all", score: null },
  );
  assert.equal(
    parseCompareHash(
      "#/evals/compare?runs=a,b&score=s&op=gt&value=1&score_run=z",
    ).score.run,
    "",
  );
});

test("the compare API query carries the score filter", () => {
  const q = new URLSearchParams(
    compareQuery(
      {
        runs: ["a", "b"],
        baseline: "b",
        items: "changed",
        score: { score: "helpfulness", op: "gt", value: "4", run: "a" },
      },
      50,
      100,
    ),
  );
  assert.deepEqual(Object.fromEntries(q), {
    runs: "a,b",
    baseline: "b",
    filter: "changed",
    limit: "50",
    offset: "100",
    score: "helpfulness",
    score_op: "gt",
    score_value: "4",
    score_run: "a",
  });
});

test("latest is the newest run of each dataset", () => {
  const latest = latestRuns([
    { id: "a", dataset_id: "d1", created_at: "2026-11-22T10:00:00Z" },
    { id: "b", dataset_id: "d1", created_at: "2026-11-22T20:30:00+05:30" },
    { id: "c", dataset_id: "d1", created_at: "2026-11-22T14:00:00Z" },
    { id: "d", dataset_id: "d2", created_at: "2026-11-20T10:00:00Z" },
  ]);
  assert.deepEqual([...latest].sort(), ["b", "d"]);
});

// The run-level delta with its sign.
test("signed deltas", () => {
  assert.equal(formatSignedDelta(0.13), "+0.13");
  assert.equal(formatSignedDelta(-0.03), "−0.03");
  assert.equal(formatSignedDelta(-0.001), "0.00");
  assert.equal(formatSignedDelta(0), "0.00");
  assert.equal(formatSignedDelta(0.25 - 0.5), "−0.25");
});

// Preferences, views and CSV.
test("list preferences read only what the list writes", () => {
  assert.notEqual(
    prefsKey("u1", "evals.scores"),
    prefsKey("u2", "evals.scores"),
  );
  assert.deepEqual(parsePrefs(null), {});
  assert.deepEqual(parsePrefs("not json"), {});
  assert.deepEqual(parsePrefs("[1]"), {});
  // No saved column choice keeps the list's default columns.
  assert.equal("hidden" in parsePrefs('{"pageSize":50}'), false);
  const p = parsePrefs(
    JSON.stringify({
      hidden: ["cost", 3],
      pageSize: 33,
      views: [
        {
          name: "Mine",
          hidden: ["usage"],
          filters: { q: "x", n: 1 },
          pageSize: 100,
        },
        { nope: true },
      ],
    }),
  );
  assert.deepEqual(p, {
    hidden: ["cost"],
    pageSize: undefined,
    views: [
      { name: "Mine", hidden: ["usage"], filters: { q: "x" }, pageSize: 100 },
    ],
  });
  const views = saveView(p.views, {
    name: " mine ",
    hidden: [],
    filters: {},
    pageSize: 25,
  });
  assert.equal(views.length, 1);
  assert.equal(views[0].name, "mine");
  assert.equal(
    saveView(views, { name: "  ", hidden: [], filters: {}, pageSize: 25 }),
    views,
  );
});

test("CSV quotes, keeps exact numbers and defuses formulas", () => {
  assert.equal(csvField("plain"), "plain");
  assert.equal(csvField('a "b", c'), '"a ""b"", c"');
  assert.equal(csvField("line\nbreak"), '"line\nbreak"');
  assert.equal(csvField(-0.25), "-0.25");
  assert.equal(csvField("0.00000622"), "0.00000622");
  assert.equal(csvField("=HYPERLINK(1)"), "'=HYPERLINK(1)");
  assert.equal(csvField("-cmd"), "'-cmd");
  assert.equal(csvField(null), "");
  assert.equal(
    toCSV(
      ["A", "B"],
      [
        ["x", 1],
        [null, "y,z"],
      ],
    ),
    'A,B\r\nx,1\r\n,"y,z"',
  );
  assert.equal(pageLabel(25, 25, 60), "26–50 of 60");
  assert.equal(pageLabel(0, 0, 0), "0 of 0");
});

test("ledger costs export as exact USD decimals with their state", () => {
  assert.equal(exactDecimal("0.000006220000000000000000"), "0.00000622");
  assert.equal(exactDecimal("12.000"), "12");
  assert.equal(
    ledgerCostCSV({
      state: "partial",
      known_usd: "0.000001860000",
      requests: 2,
      unvalued_requests: 1,
    }),
    "0.00000186 (partial)",
  );
  assert.equal(
    ledgerCostCSV({
      state: "unknown",
      known_usd: "0",
      requests: 1,
      unvalued_requests: 1,
    }),
    "unknown",
  );
  assert.equal(ledgerCostCSV(undefined), "");
});

// Budget amounts, credits included.
test("signed USD amounts keep every digit", () => {
  assert.equal(formatSignedUSD("1.10"), "US$1.1");
  assert.equal(formatSignedUSD("-0.200"), "-US$0.2");
  assert.equal(formatSignedUSD("0.000008"), "US$0.000008");
  assert.equal(formatSignedUSD(undefined), "Unknown");
});
