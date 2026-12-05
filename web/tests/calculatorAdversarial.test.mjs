import { test } from "node:test";
import assert from "node:assert/strict";
import {
  calculatorRequest,
  readCalculatorQuote,
} from "../src/costCalculator.ts";

const request = calculatorRequest(
  { source: "openrouter", model_id: "lab/review" },
  "text",
  "1",
  "1",
  "1",
  "per_image",
  undefined,
  "7",
);
const quote = {
  status: "available",
  currency: "USD",
  basis_id: "a".repeat(64),
  source: "openrouter",
  model_id: "lab/review",
  rate_source: "openrouter",
  input_tokens: "1",
  output_tokens: "1",
  requests_per_day: "7",
  stale: false,
  unit: "per_million_text_tokens",
  input_per_million: "0.1",
  output_per_million: "0.2",
  known_subtotal_usd: "0.0000003",
  total_usd: "0.0000003",
  known_daily_subtotal_usd: "0.0000021",
  daily_usd: "0.0000021",
  known_thirty_day_subtotal_usd: "0.000063",
  thirty_day_usd: "0.000063",
  warnings: ["advisory_only"],
  coverage: ["published_base_rates_only"],
};

test("independent calculator decoder never upgrades partial/unknown into a complete forecast", () => {
  assert.equal(readCalculatorQuote(quote, request).thirty_day_usd, "0.000063");
  const partial = { ...quote, status: "partial", stale: true };
  for (const key of ["total_usd", "daily_usd", "thirty_day_usd"])
    delete partial[key];
  assert.equal(
    readCalculatorQuote(partial, request).known_daily_subtotal_usd,
    "0.0000021",
  );
  assert.throws(() =>
    readCalculatorQuote({ ...partial, total_usd: "0" }, request),
  );
  assert.throws(() =>
    readCalculatorQuote({ ...partial, daily_usd: "0" }, request),
  );
  const unknown = { ...partial, status: "unknown" };
  for (const key of [
    "known_subtotal_usd",
    "known_daily_subtotal_usd",
    "known_thirty_day_subtotal_usd",
  ])
    delete unknown[key];
  assert.equal(readCalculatorQuote(unknown, request).total_usd, undefined);
  assert.throws(() =>
    readCalculatorQuote({ ...unknown, thirty_day_usd: "0" }, request),
  );
  assert.throws(() =>
    readCalculatorQuote({ ...quote, total_usd: 0.0000003 }, request),
  );
  assert.throws(() =>
    readCalculatorQuote({ ...quote, warnings: null }, request),
  );
});

test("independent calculator response is bound to the exact reviewed model, quantities and basis", () => {
  for (const changed of [
    { source: "modelsdev" },
    { model_id: "different/model" },
    { input_tokens: "2" },
    { requests_per_day: "8" },
    { unit: "per_image" },
    { stale: "false" },
    { manual_fallback: "false" },
    { fetched_at: "not-a-date" },
  ])
    assert.throws(() => readCalculatorQuote({ ...quote, ...changed }, request));
  assert.throws(() =>
    readCalculatorQuote(quote, {
      ...request,
      expected_basis_id: "b".repeat(64),
    }),
  );
  const configured = {
    ...request,
    source: "configured",
    alias: "review",
    provider_id: "connection",
  };
  const current = {
    ...quote,
    source: "configured",
    alias: "review",
    provider_id: "connection",
    rate_source: "manual",
  };
  assert.equal(readCalculatorQuote(current, configured).rate_source, "manual");
  assert.throws(() =>
    readCalculatorQuote({ ...current, alias: "other" }, configured),
  );
  assert.throws(() =>
    readCalculatorQuote({ ...current, provider_id: "other" }, configured),
  );
  const privateExtra = readCalculatorQuote(
    { ...quote, unexpected_private_field: "fixture-canary" },
    request,
  );
  assert.equal(Object.hasOwn(privateExtra, "unexpected_private_field"), false);
});
