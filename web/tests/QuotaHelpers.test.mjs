import { test } from "node:test";
import assert from "node:assert/strict";
import {
  quotaAmount,
  quotaLedgerAmount,
  quotaCount,
  quotaDecimal,
  quotaPolicyError,
  parseQuotaRates,
  validQuotaCatalog,
  quotaImageCeilingWarning,
  quotaSettingsError,
} from "../src/QuotaHelpers.ts";
const rate = {
  provider_id: "openai",
  connection: "a".repeat(64),
  model: "synthetic-model",
  revision: "operator-r1",
  input_usd_per_million: "0.000001",
  output_usd_per_million: "9999.000001",
};
test("quota decimal strings preserve precision and distinguish unknown from zero", () => {
  assert.equal(
    quotaAmount("125000000000.000000000001"),
    "US$125,000,000,000.000000000001",
  );
  assert.equal(quotaAmount("0"), "US$0");
  assert.equal(quotaAmount(undefined), "Unavailable");
  for (const value of [
    0,
    NaN,
    "1e4",
    "-1",
    ".5",
    "01",
    "1.0000000000001",
    "Infinity",
    null,
  ])
    assert.equal(quotaDecimal(value), false);
  assert.equal(quotaCount(undefined), "Unavailable");
  assert.equal(quotaCount(0), "0");
  assert.equal(quotaCount(Number.MAX_SAFE_INTEGER + 1), "Unavailable");
});
test("quota policy validates dimension, ID and integer/decimal boundaries without coercion", () => {
  const policy = {
    id: "team_limit",
    subject: "team",
    subject_id: "team_synthetic",
    tpm: 1,
  };
  assert.equal(quotaPolicyError(policy), "");
  assert.notEqual(quotaPolicyError({ ...policy, tpm: undefined }), "");
  for (const tpm of [0, -1, 1.5, Infinity, Number.MAX_SAFE_INTEGER + 1])
    assert.notEqual(quotaPolicyError({ ...policy, tpm }), "");
  assert.equal(
    quotaPolicyError({
      ...policy,
      tpm: undefined,
      budget_usd: "0.000001",
      budget_period: "month",
    }),
    "",
  );
  assert.notEqual(
    quotaPolicyError({ ...policy, budget_usd: "0", budget_period: "day" }),
    "",
  );
  assert.notEqual(quotaPolicyError({ ...policy, budget_usd: "1" }), "");
});
test("approved quota rates retain exact strings and reject ambiguous identity/unknown fields", () => {
  assert.deepEqual(parseQuotaRates(JSON.stringify([rate])), [rate]);
  for (const value of [
    null,
    {},
    [{ ...rate, connection: "" }],
    [{ ...rate, input_usd_per_million: 1 }],
    [{ ...rate, secret: "never" }],
    [rate, rate],
  ])
    assert.throws(() => parseQuotaRates(JSON.stringify(value)));
  assert.deepEqual(parseQuotaRates("[]"), []);
});
test("quota rates carry a long-context tier, one-hour writes and an image ceiling", () => {
  const tiered = {
    ...rate,
    cache_write_1h_usd_per_million: "6",
    long_context: {
      threshold_tokens: 200000,
      input_usd_per_million: "6",
      output_usd_per_million: "22.5",
      cache_read_usd_per_million: "0.6",
    },
    image_input_tokens: 1600,
    max_images: 20,
    image_urls: true,
  };
  assert.deepEqual(parseQuotaRates(JSON.stringify([tiered])), [tiered]);
  for (const value of [
    {
      ...tiered,
      long_context: { ...tiered.long_context, threshold_tokens: 0 },
    },
    {
      ...tiered,
      long_context: { threshold_tokens: 5, input_usd_per_million: "1" },
    },
    { ...tiered, long_context: { ...tiered.long_context, extra: "1" } },
    { ...tiered, image_input_tokens: 1.5 },
    { ...tiered, image_input_tokens: undefined, max_images: 2 },
    {
      ...tiered,
      image_input_tokens: undefined,
      max_images: undefined,
      image_urls: true,
    },
    { ...tiered, image_urls: "yes" },
    { ...tiered, cache_write_1h_usd_per_million: 6 },
    {
      ...rate,
      input_usd_per_million: "0",
      output_usd_per_million: "0",
      unit: "image",
      variant: "1024x1024_standard",
      unit_usd: "0.04",
      image_input_tokens: 1600,
    },
  ])
    assert.throws(() => parseQuotaRates(JSON.stringify([value])));
});
test("GPT Image rates carry image token prices and a per-image output ceiling", () => {
  const image = {
    ...rate,
    image_input_usd_per_million: "8",
    image_output_usd_per_million: "30",
    image_output_tokens: 2000,
    image_input_tokens: 1000,
  };
  assert.deepEqual(parseQuotaRates(JSON.stringify([image])), [image]);
  for (const value of [
    { ...image, image_output_usd_per_million: undefined },
    { ...rate, image_output_tokens: 2000 },
    { ...image, image_output_tokens: 1000001 },
    { ...image, image_input_usd_per_million: 8 },
    {
      ...image,
      service_tiers: {
        flex: { input_usd_per_million: "1", output_usd_per_million: "1" },
      },
    },
    {
      ...rate,
      input_usd_per_million: "0",
      output_usd_per_million: "0",
      unit: "image",
      variant: "1024x1024_standard",
      unit_usd: "0.04",
      image_output_tokens: 2000,
    },
  ])
    assert.throws(() => parseQuotaRates(JSON.stringify([value])));
});
test("quota rates carry a boolean reasoning mark on text rates only", () => {
  const marked = { ...rate, reasoning: true };
  assert.deepEqual(parseQuotaRates(JSON.stringify([marked])), [marked]);
  for (const value of [
    { ...rate, reasoning: "yes" },
    {
      ...rate,
      input_usd_per_million: "0",
      output_usd_per_million: "0",
      unit: "image",
      variant: "1024x1024_standard",
      unit_usd: "0.04",
      reasoning: true,
    },
  ])
    assert.throws(() => parseQuotaRates(JSON.stringify([value])));
});
test("quota rates carry optional cache and audio prices", () => {
  const priced = {
    ...rate,
    cache_read_usd_per_million: "0.3",
    cache_write_usd_per_million: "3.75",
    audio_input_usd_per_million: "32",
    audio_output_usd_per_million: "64",
  };
  assert.deepEqual(parseQuotaRates(JSON.stringify([priced])), [priced]);
  for (const value of [
    { ...rate, cache_read_usd_per_million: 0.3 },
    { ...rate, cache_write_usd_per_million: "-1" },
    { ...rate, cache_read_usd_per_million: "10000.000001" },
    { ...rate, audio_input_usd_per_million: "32" },
    {
      ...rate,
      input_usd_per_million: "0",
      output_usd_per_million: "0",
      unit: "image",
      variant: "1024x1024_standard",
      unit_usd: "0.04",
      cache_read_usd_per_million: "0.3",
    },
  ])
    assert.throws(() => parseQuotaRates(JSON.stringify([value])));
});
test("quota catalog rejects malformed concurrency evidence", () => {
  const catalog = {
    version: 0,
    base_fingerprint: "a".repeat(64),
    policies: [],
    rates: [],
  };
  assert.equal(validQuotaCatalog(catalog), true);
  for (const value of [
    { ...catalog, version: -1 },
    { ...catalog, version: 1.5 },
    { ...catalog, base_fingerprint: "" },
    { ...catalog, policies: null },
  ])
    assert.equal(validQuotaCatalog(value), false);
});

test("quota ledger money distinguishes a missing dimension from measured zero and unknown usage", () => {
  assert.equal(quotaLedgerAmount(false, "0"), "Not applied");
  assert.equal(quotaLedgerAmount(true, "0"), "US$0");
  assert.equal(quotaLedgerAmount(true, undefined), "Unavailable");
  assert.equal(quotaLedgerAmount(undefined, "0"), "Unavailable");
});

test("a TPD-only policy is valid and out-of-range TPD is refused", () => {
  const policy = {
    id: "daily",
    subject: "team",
    subject_id: "platform",
    tpd: 1000,
  };
  assert.equal(quotaPolicyError(policy), "");
  assert.match(quotaPolicyError({ ...policy, tpd: 0 }), /TPD/);
  assert.match(quotaPolicyError({ ...policy, tpd: 100_000_000_001 }), /TPD/);
  assert.match(quotaPolicyError({ ...policy, tpd: undefined }), /TPD ceiling/);
});
test("an image ceiling below the model family's most per image is warned, never refused", () => {
  const warned = (model, image_input_tokens) =>
    quotaImageCeilingWarning({ ...rate, model, image_input_tokens });
  assert.match(warned("amazon.nova-lite-v1:0", 2000), /up to 2621 .*measured/);
  assert.match(warned("us.amazon.nova-lite-v1:0", 2000), /2621/);
  assert.equal(warned("amazon.nova-lite-v1:0", 3000), undefined);
  assert.match(
    warned("us.anthropic.claude-sonnet-4-5-20250929-v1:0", 1600),
    /4784/,
  );
  assert.match(warned("claude-opus-4-7", 1600), /4784/);
  assert.match(warned("gemini-3-pro-preview", 1000), /1120/);
  assert.equal(warned("gemini-2.5-flash", 10), undefined);
  assert.match(warned("gpt-4o-2024-08-06", 1000), /1445/);
  assert.match(warned("gpt-4o-mini", 1600), /48169/);
  assert.equal(warned("gpt-4o-audio", 10), undefined);
  assert.equal(warned("us.amazon.nova-2-lite-v1:0", 230), undefined);
  assert.equal(quotaImageCeilingWarning(rate), undefined);
  // A warned rate still parses: the operator decides.
  const low = {
    ...rate,
    model: "amazon.nova-lite-v1:0",
    image_input_tokens: 2000,
  };
  assert.deepEqual(parseQuotaRates(JSON.stringify([low])), [low]);
});
test("quota settings stay within their bounds, zero taking the default", () => {
  const ok = {
    max_input_tokens: 0,
    max_items: 100000,
    max_tools: 4096,
    max_content_parts: 1,
    overrun_alert_tolerance_percent: 1000,
    overrun_alert_dedupe_seconds: 86400,
  };
  assert.equal(quotaSettingsError(ok), "");
  for (const [key, value] of [
    ["max_input_tokens", 100000001],
    ["max_items", 100001],
    ["max_tools", 4097],
    ["max_content_parts", -1],
    ["overrun_alert_tolerance_percent", 1001],
    ["overrun_alert_dedupe_seconds", 1.5],
  ])
    assert.match(quotaSettingsError({ ...ok, [key]: value }), new RegExp(key));
});
test("a rate's image_floor is ceiling beside an image ceiling only", () => {
  const floored = { ...rate, image_input_tokens: 1600, image_floor: "ceiling" };
  assert.deepEqual(parseQuotaRates(JSON.stringify([floored])), [floored]);
  for (const value of [
    { ...rate, image_floor: "ceiling" },
    { ...floored, image_floor: "none" },
  ])
    assert.throws(() => parseQuotaRates(JSON.stringify([value])));
});

test("service-tier prices are text-rate approvals with named tiers only", () => {
  const tiered = {
    ...rate,
    service_tiers: {
      priority: {
        input_usd_per_million: "2.5",
        output_usd_per_million: "20",
        cache_read_usd_per_million: "0.25",
      },
      flex: { input_usd_per_million: "0.625", output_usd_per_million: "5" },
      // Gemini provisioned throughput.
      provisioned: { input_usd_per_million: "0", output_usd_per_million: "0" },
    },
  };
  assert.deepEqual(parseQuotaRates(JSON.stringify([tiered])), [tiered]);
  for (const service_tiers of [
    { scale: { input_usd_per_million: "1", output_usd_per_million: "1" } },
    { priority: { input_usd_per_million: "1" } },
    { priority: { input_usd_per_million: "1", output_usd_per_million: "1e3" } },
    {
      priority: {
        input_usd_per_million: "1",
        output_usd_per_million: "1",
        audio: "1",
      },
    },
    [],
  ])
    assert.throws(() =>
      parseQuotaRates(JSON.stringify([{ ...rate, service_tiers }])),
    );
  assert.throws(() =>
    parseQuotaRates(
      JSON.stringify([
        {
          ...tiered,
          unit: "image",
          unit_usd: "1",
          variant: "standard",
          input_usd_per_million: "0",
          output_usd_per_million: "0",
        },
      ]),
    ),
  );
});
