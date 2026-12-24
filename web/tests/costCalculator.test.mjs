import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import {
  calculatorRequest,
  readCalculatorQuote,
  selectionKey,
  tokenQuantity,
  mediaQuantity,
  quoteSourceLink,
} from "../src/costCalculator.ts";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
const selection = { source: "openrouter", model_id: "lab/exact" };
const request = () =>
  calculatorRequest(
    selection,
    "text",
    "1000",
    "500",
    "1",
    "per_image",
    undefined,
    "20",
  );
const response = (overrides = {}) => ({
  status: "available",
  currency: "USD",
  basis_id: "a".repeat(64),
  source: "openrouter",
  model_id: "lab/exact",
  stale: false,
  unit: "per_million_text_tokens",
  input_tokens: "1000",
  output_tokens: "500",
  input_per_million: "0.15",
  output_per_million: "0.6",
  requests_per_day: "20",
  total_usd: "0.00045",
  daily_usd: "0.009",
  thirty_day_usd: "0.27",
  known_subtotal_usd: "0.00045",
  known_daily_subtotal_usd: "0.009",
  known_thirty_day_subtotal_usd: "0.27",
  warnings: ["excludes_cache_tiers"],
  coverage: ["base_text_tokens"],
  ...overrides,
});
test("canonical quantities preserve digits beyond JavaScript integer precision", () => {
  assert.deepEqual(
    calculatorRequest(
      {
        source: "configured",
        model_id: "upstream",
        alias: "chat",
        provider_id: "private",
        unit: "per_image",
      },
      "text",
      "999999999999999999",
      "0",
      "1",
      "per_image",
      "a".repeat(64),
      "100",
    ),
    {
      source: "configured",
      model_id: "upstream",
      alias: "chat",
      provider_id: "private",
      input_tokens: "999999999999999999",
      output_tokens: "0",
      requests_per_day: "100",
      expected_basis_id: "a".repeat(64),
    },
  );
  for (const invalid of [
    "",
    "01",
    " 1",
    "-1",
    "1.5",
    "1e3",
    "Infinity",
    "9999999999999999999",
  ])
    assert.equal(tokenQuantity(invalid), false);
  for (const valid of [
    "0",
    "1.00",
    "0.000000001",
    "999999999999999999.123456789",
  ])
    assert.equal(mediaQuantity(valid), true);
  for (const invalid of [".1", "01.2", "1.", "1e-3", "NaN", "1.0000000001"])
    assert.equal(mediaQuantity(invalid), false);
  assert.throws(() =>
    calculatorRequest(selection, "text", "1e3", "0", "1", "per_image"),
  );
  assert.throws(() =>
    calculatorRequest(
      { source: "configured", model_id: "x" },
      "text",
      "1",
      "0",
      "1",
      "per_image",
    ),
  );
});
test("quote decoder preserves exact decimals and fixed projections, not extra private data", () => {
  const raw = response({
    private_secret: "canary",
    total_usd: "0.000000000000000000000001",
    daily_usd: "0.00000000000000000000002",
    thirty_day_usd: "0.0000000000000000000006",
  });
  const parsed = readCalculatorQuote(raw, request());
  assert.equal(parsed.total_usd, "0.000000000000000000000001");
  assert.equal(parsed.thirty_day_usd, "0.0000000000000000000006");
  assert.equal(Object.hasOwn(parsed, "private_secret"), false);
  parsed.warnings.push("mutated");
  assert.deepEqual(raw.warnings, ["excludes_cache_tiers"]);
});
test("partial and unknown never present a fabricated complete total", () => {
  const partial = response({ status: "partial" });
  for (const key of ["total_usd", "daily_usd", "thirty_day_usd"])
    delete partial[key];
  assert.equal(
    readCalculatorQuote(partial, request()).known_subtotal_usd,
    "0.00045",
  );
  const unknown = { ...partial, status: "unknown" };
  delete unknown.known_subtotal_usd;
  delete unknown.known_daily_subtotal_usd;
  delete unknown.known_thirty_day_subtotal_usd;
  assert.equal(readCalculatorQuote(unknown, request()).total_usd, undefined);
  assert.throws(() =>
    readCalculatorQuote({ ...unknown, total_usd: "0" }, request()),
  );
  const disagreement = response({
    confidence: "higher_of_disagreeing",
    warnings: ["sources_disagree"],
  });
  assert.equal(
    readCalculatorQuote(disagreement, request()).total_usd,
    "0.00045",
  );
  assert.deepEqual(readCalculatorQuote(disagreement, request()).warnings, [
    "sources_disagree",
  ]);
  assert.throws(() =>
    readCalculatorQuote({ ...partial, known_subtotal_usd: null }, request()),
  );
  assert.throws(() =>
    readCalculatorQuote(response({ total_usd: 0 }), request()),
  );
  assert.throws(() =>
    readCalculatorQuote(response({ total_usd: "-1" }), request()),
  );
});
test("selection, quantities, units and expected rate identity bind the response", () => {
  for (const override of [
    { source: "cost_map" },
    { model_id: "other" },
    { input_tokens: "999" },
    { requests_per_day: "21" },
    { stale: "false" },
    { warnings: null },
    { fetched_at: "not-a-date" },
    { basis_id: "wrong" },
  ])
    assert.throws(() => readCalculatorQuote(response(override), request()));
  assert.throws(() =>
    readCalculatorQuote(response(), {
      ...request(),
      expected_basis_id: "b".repeat(64),
    }),
  );
  const media = calculatorRequest(
    selection,
    "media",
    "0",
    "0",
    "1.00",
    "per_image",
    undefined,
    "20",
  );
  assert.equal(media.quantity, "1.00");
  assert.equal(
    readCalculatorQuote(response({ unit: "per_image", quantity: "1" }), media)
      .quantity,
    "1",
  );
  assert.throws(() =>
    readCalculatorQuote(
      response({ unit: "per_character", quantity: "1" }),
      media,
    ),
  );
  assert.notEqual(
    selectionKey(selection),
    selectionKey({ ...selection, model_id: "other" }),
  );
});
test("source links cannot turn private credential-bearing or executable URLs into links", () => {
  for (const url of [
    "javascript:alert(1)",
    "http://example.com",
    "https://user:key@example.com",
    "https://example.com/?key=private",
    "https://example.com/#private",
  ])
    assert.equal(quoteSourceLink(url), null);
  assert.equal(
    quoteSourceLink("https://example.com/pricing"),
    "https://example.com/pricing",
  );
});
test("calculator API example requires explicit source model and keeps console token on stdin", () => {
  const endpoint = endpoints.find(
    (entry) => entry.path === "/api/v1/admin/pricing/estimate",
  );
  assert.equal(endpoint.feature, "advisory_cost_calculator");
  const script = exampleFor(endpoint, null, "http://localhost:8080");
  execFileSync("bash", ["-n"], { input: script });
  assert.match(script, /CATALOG_MODEL_ID:\?Choose an exact/);
  assert.match(script, /printf '%s' "\$GATEWAY_ADMIN_TOKEN" \| jq -Rs/);
  assert.match(script, /requests_per_day:\$requests/);
  assert.doesNotMatch(script, /--argjson .*TOKEN|Bearer/);
});

test("a service tier is part of the request and must be echoed by the quote", () => {
  const tiered = calculatorRequest(
    selection,
    "text",
    "1000",
    "500",
    "1",
    "per_image",
    undefined,
    "20",
    "priority",
  );
  assert.equal(tiered.service_tier, "priority");
  assert.equal(request().service_tier, undefined);
  assert.equal(
    calculatorRequest(
      selection,
      "text",
      "1",
      "1",
      "1",
      "per_image",
      undefined,
      "1",
      "default",
    ).service_tier,
    undefined,
  );
  assert.throws(() =>
    calculatorRequest(
      selection,
      "text",
      "1",
      "1",
      "1",
      "per_image",
      undefined,
      "1",
      "scale",
    ),
  );
  const quote = readCalculatorQuote(
    response({ service_tier: "priority" }),
    tiered,
  );
  assert.equal(quote.service_tier, "priority");
  // A quote for another tier, or the standard one, never answers a tier request.
  assert.throws(() => readCalculatorQuote(response(), tiered));
  assert.throws(() =>
    readCalculatorQuote(response({ service_tier: "flex" }), tiered),
  );
  assert.throws(() =>
    readCalculatorQuote(response({ service_tier: "priority" }), request()),
  );
});
