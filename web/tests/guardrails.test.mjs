import assert from "node:assert/strict";
import test from "node:test";
import {
  checkTimeoutError,
  guardrailPayload,
  parsePatterns,
} from "../src/guardrails.ts";

test("pattern lines parse into name/regex pairs and report bad lines", () => {
  assert.deepEqual(parsePatterns("ticket=TCK-\\d{6}\n\nlot=L-[0-9]+=x"), {
    patterns: [
      { name: "ticket", regex: "TCK-\\d{6}" },
      { name: "lot", regex: "L-[0-9]+=x" },
    ],
    error: "",
  });
  assert.match(parsePatterns("Bad Name=x").error, /Line 1/);
  assert.match(parsePatterns("ok=").error, /Line 1/);
  assert.match(
    parsePatterns(Array.from({ length: 9 }, (_, i) => `p${i}=x`).join("\n"))
      .error,
    /At most 8/,
  );
});

test("payload omits empty optional lists and trims the name", () => {
  assert.deepEqual(
    guardrailPayload({
      id: "pii",
      name: " PII ",
      mode: "mask",
      detectors: ["email"],
      patterns: [],
      models: [],
      disabled: false,
    }),
    {
      id: "pii",
      name: "PII",
      mode: "mask",
      detectors: ["email"],
      disabled: false,
    },
  );
});

test("stages are sent only when not the input-only default", () => {
  const base = {
    id: "g",
    name: "G",
    mode: "mask",
    detectors: ["email"],
    disabled: false,
  };
  assert.equal(
    guardrailPayload({ ...base, stages: ["input"] }).stages,
    undefined,
  );
  assert.deepEqual(
    guardrailPayload({ ...base, stages: ["input", "output"] }).stages,
    ["input", "output"],
  );
});

test("tool_calls is sent only when it differs from the mode's default on a local input guardrail", () => {
  const base = {
    id: "g",
    name: "G",
    detectors: ["email"],
    disabled: false,
  };
  const sent = (g) => guardrailPayload({ ...base, ...g }).tool_calls;
  assert.equal(sent({ mode: "block", tool_calls: "read" }), undefined);
  assert.equal(sent({ mode: "block", tool_calls: "ignore" }), "ignore");
  assert.equal(sent({ mode: "mask", tool_calls: "ignore" }), undefined);
  assert.equal(sent({ mode: "mask", tool_calls: "read" }), "read");
  assert.equal(
    sent({ mode: "monitor", monitor_action: "mask", tool_calls: "read" }),
    "read",
  );
  assert.equal(
    sent({ mode: "mask", stages: ["output"], tool_calls: "read" }),
    undefined,
  );
  assert.equal(
    sent({
      mode: "block",
      tool_calls: "ignore",
      provider: { type: "moderation", model: "mod" },
    }),
    undefined,
  );
});

test("reversible is sent only for a mask at the input stage, and replaces tool_calls", () => {
  const base = {
    id: "g",
    name: "G",
    detectors: ["email"],
    disabled: false,
    reversible: true,
  };
  const sent = (g) => guardrailPayload({ ...base, ...g });
  assert.equal(sent({ mode: "mask" }).reversible, true);
  assert.equal(
    sent({ mode: "mask", stages: ["input", "output"] }).reversible,
    true,
  );
  assert.equal(sent({ mode: "block" }).reversible, undefined);
  assert.equal(
    sent({ mode: "monitor", monitor_action: "mask" }).reversible,
    undefined,
  );
  assert.equal(
    sent({ mode: "mask", stages: ["output"] }).reversible,
    undefined,
  );
  assert.equal(sent({ mode: "mask", reversible: false }).reversible, undefined);
  // The server refuses tool_calls: ignore on a reversible mask.
  assert.equal(
    sent({ mode: "mask", tool_calls: "ignore" }).tool_calls,
    undefined,
  );
  const presidio = { type: "presidio", endpoint: "http://pii:8080" };
  assert.equal(sent({ mode: "mask", provider: presidio }).reversible, true);
  assert.equal(
    sent({ mode: "mask", provider: { type: "moderation", model: "mod" } })
      .reversible,
    undefined,
  );
});

test("required guardrail modes and optional failure enums retain the explicit contract", () => {
  const base = {
    id: "g",
    name: "G",
    mode: "block",
    detectors: ["email"],
    disabled: false,
  };
  for (const mode of ["mask", "block"])
    assert.equal(guardrailPayload({ ...base, mode }).mode, mode);
  for (const mode of ["", "warn", "MASK"])
    assert.throws(() => guardrailPayload({ ...base, mode }));
  for (const on_error of [undefined, "block", "allow"])
    assert.equal(
      guardrailPayload({
        ...base,
        provider: { type: "presidio", endpoint: "http://synthetic", on_error },
      }).provider.on_error,
      on_error,
    );
  assert.throws(() =>
    guardrailPayload({
      ...base,
      provider: {
        type: "presidio",
        endpoint: "http://synthetic",
        on_error: "ignore",
      },
    }),
  );
});

test("provider guardrails keep the output stage and a trimmed refusal", () => {
  const provider = { type: "moderation", endpoint: "", model: "mod" };
  const base = { id: "g", name: "G", detectors: [], disabled: false };
  const out = guardrailPayload({
    ...base,
    mode: "mask",
    detectors: ["email"],
    stages: ["input", "output"],
    provider,
    refusal: "  Withheld.  ",
  });
  assert.equal(out.mode, "block");
  assert.deepEqual(out.detectors, []);
  assert.deepEqual(out.stages, ["input", "output"]);
  assert.equal(out.refusal, "Withheld.");
  const local = { ...base, detectors: ["email"], stages: ["output"] };
  assert.equal(
    guardrailPayload({ ...local, mode: "block", refusal: "No." }).refusal,
    "No.",
  );
  // A refusal never travels without the output stage, with mask, or blank.
  for (const g of [
    { ...base, mode: "block", stages: ["input"], provider, refusal: "No." },
    { ...local, mode: "mask", refusal: "No." },
    { ...local, mode: "block", refusal: "   " },
  ])
    assert.equal(guardrailPayload(g).refusal, undefined);
});

test("check timeouts take 100ms to 30s in ms or s", () => {
  for (const ok of ["", undefined, "100ms", "0.1s", "2.5s", "30s", "30000ms"])
    assert.equal(checkTimeoutError(ok), "", String(ok));
  for (const bad of ["99ms", "30.5s", "5", "1m", "1s500ms", "-1s", "soon"])
    assert.match(checkTimeoutError(bad), /100ms to 30s/, bad);
});

test("only a Presidio provider keeps mask, as a mode and as what a monitor would do", () => {
  const base = { id: "g", name: "G", detectors: [], disabled: false };
  const presidio = {
    type: "presidio",
    endpoint: "http://synthetic",
    entities: ["PERSON"],
  };
  const moderation = { type: "moderation", endpoint: "", model: "mod" };
  assert.equal(
    guardrailPayload({ ...base, mode: "mask", provider: presidio }).mode,
    "mask",
  );
  assert.equal(
    guardrailPayload({ ...base, mode: "mask", provider: moderation }).mode,
    "block",
  );
  const watching = { ...base, mode: "monitor", monitor_action: "mask" };
  assert.equal(
    guardrailPayload({ ...watching, provider: presidio }).monitor_action,
    "mask",
  );
  assert.equal(
    guardrailPayload({ ...watching, provider: moderation }).monitor_action,
    undefined,
  );
  // A mask never carries a refusal of its own, even on the output stage.
  assert.equal(
    guardrailPayload({
      ...base,
      mode: "mask",
      provider: presidio,
      stages: ["output"],
      refusal: "No.",
    }).refusal,
    undefined,
  );
});
