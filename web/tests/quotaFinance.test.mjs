import { test } from "node:test";
import assert from "node:assert/strict";
import {
  financeImportBody,
  validFinanceReport,
} from "../src/QuotaFinanceTypes.ts";
const report = {
  version: 0,
  currency: "USD",
  imports: [],
  lines: [],
  net_usd: "1.000000000001",
  charges_usd: "1.2",
  credits_usd: "-0.2",
  taxes_usd: "0",
  adjustments_usd: "0",
  linked_estimated_usd: "0",
};
test("finance raw import preserves duplicate keys and decimal string precision for strict server validation", () => {
  const raw = '{"id":"one","id":"two","lines":[{"amount_usd":"0.000001"}]}';
  const body = financeImportBody(7, raw);
  assert.equal(body, `{"version":7,"statement":${raw}}`);
  assert.ok(body.includes('"id":"one","id":"two"'));
  for (const v of [-1, 1.5, NaN, Infinity, Number.MAX_SAFE_INTEGER + 1])
    assert.throws(() => financeImportBody(v, "{}"));
  for (const raw of ["null", "[]", "true", "1", '"{}"', "{"])
    assert.throws(() => financeImportBody(0, raw));
  assert.throws(() => financeImportBody(0, " ".repeat(512 * 1024 + 1)));
});
test("finance report rejects numeric/coerced/invalid totals rather than displaying them as actual costs", () => {
  assert.equal(validFinanceReport(report), true);
  for (const value of [0, null, undefined, "NaN", "1e2", "0.0000000000001"]) {
    assert.equal(validFinanceReport({ ...report, net_usd: value }), false);
  }
  assert.equal(validFinanceReport({ ...report, currency: "BRL" }), false);
  assert.equal(validFinanceReport({ ...report, version: -1 }), false);
});
