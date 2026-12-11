import test from "node:test";
import assert from "node:assert/strict";
import { parseQuotaRates, quotaPhysicalCount } from "../src/QuotaHelpers.ts";
const rate = {
  provider_id: "openai",
  model: "whisper-1",
  connection: "a".repeat(64),
  revision: "approved_audio",
  unit: "audio_second",
  variant: "whisper_duration",
  unit_usd: "0.0001",
};
test("physical rates retain explicit unit/variant and exact decimal strings", () => {
  assert.deepEqual(parseQuotaRates(JSON.stringify([rate])), [rate]);
  assert.equal(
    parseQuotaRates(
      JSON.stringify([
        rate,
        { ...rate, variant: "other_profile", revision: "other_revision" },
      ]),
    ).length,
    2,
  );
  for (const bad of [
    { ...rate, input_usd_per_million: "1" },
    { ...rate, unit: "token" },
    { ...rate, unit_usd: 0.1 },
    { ...rate, variant: "" },
    { ...rate, unit_usd: "0.0000001" },
    { ...rate, unit: null },
  ])
    assert.throws(() => parseQuotaRates(JSON.stringify([bad])));
  assert.throws(() => parseQuotaRates(JSON.stringify([rate, rate])));
});
test("per-call rates name their unit's model and variants, a zero rate included", () => {
  const call = (unit, model, variant, unit_usd = "0.25") => ({
    provider_id: "echo",
    model,
    connection: "b".repeat(64),
    revision: "calls_v1",
    unit,
    variant,
    unit_usd,
  });
  for (const good of [
    call("agent_call", "agent", "a2a"),
    call("agent_call", "agent", "ag_ui", "0"),
    call("tool_call", "github.create_issue", "mcp"),
    call("fine_tuning_job", "gpt-4o-mini", "dpo", "25"),
    call("container", "container", "64g"),
  ])
    assert.deepEqual(parseQuotaRates(JSON.stringify([good])), [good]);
  for (const bad of [
    call("agent_call", "echo", "a2a"),
    call("agent_call", "agent", "grpc"),
    call("tool_call", "lookup", "a2a"),
    call("fine_tuning_job", "gpt-4o-mini", "distill"),
    call("container", "gpt-4o", "1g"),
    call("container", "container", "2g"),
    { ...call("agent_call", "agent", "a2a"), input_usd_per_million: "1" },
  ])
    assert.throws(() => parseQuotaRates(JSON.stringify([bad])));
});
test("physical counts show exact millionths and absence does not become zero", () => {
  assert.equal(quotaPhysicalCount(333333), "0.333333");
  assert.equal(quotaPhysicalCount(1000000), "1");
  assert.equal(quotaPhysicalCount(0), "0");
  assert.equal(quotaPhysicalCount(undefined), "Unavailable");
  assert.equal(quotaPhysicalCount(-1), "Unavailable");
  assert.equal(quotaPhysicalCount(Number.MAX_SAFE_INTEGER + 1), "Unavailable");
});
test("response model approvals are literal, bounded and never coerce into grants", () => {
  const text = {
    provider_id: "openai",
    model: "gpt-4o-mini",
    connection: "a".repeat(64),
    revision: "alias_v1",
    input_usd_per_million: "0.15",
    output_usd_per_million: "0.6",
    response_models: ["gpt-4o-mini-2024-07-18"],
  };
  assert.deepEqual(parseQuotaRates(JSON.stringify([text])), [text]);
  assert.deepEqual(
    parseQuotaRates(JSON.stringify([{ ...text, response_models: [] }]))[0]
      .response_models,
    [],
  );
  for (const value of [
    null,
    "model",
    [1],
    ["*"],
    ["gpt-*"],
    [" "],
    ["x", "x"],
    ["x".repeat(257)],
    Array.from({ length: 9 }, (_, i) => `model-${i}`),
  ])
    assert.throws(() =>
      parseQuotaRates(JSON.stringify([{ ...text, response_models: value }])),
    );
  assert.throws(() =>
    parseQuotaRates(JSON.stringify([{ ...rate, response_models: ["model"] }])),
  );
});
