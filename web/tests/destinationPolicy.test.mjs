import assert from "node:assert/strict";
import test from "node:test";
import { applicationIntegerPolicy } from "../src/applicationPolicy.ts";
import {
  readDestinationPolicyState,
  readDestinationRows,
  destinationDraft,
  parseDestinationDraft,
} from "../src/destinationPolicyState.ts";
const flush = Number(
    applicationIntegerPolicy("log_destinations[].flush_seconds").default,
  ),
  batch = Number(
    applicationIntegerPolicy("log_destinations[].max_batch").default,
  );
const row = () => ({
  id: "logs",
  template_id: "approved",
  flush_seconds: flush,
  max_batch: batch,
  prefix: "usage/",
  service: "gateway",
});
const templates = () => [
  { id: "approved", type: "http", target: "https://sink.example/logs" },
];
const snapshot = () => ({
  version: 4,
  override: null,
  effective: [row()],
  templates: templates(),
  source: "yaml",
  restart_required: false,
  applies_to: "new_completions",
  trust_requires_restart: true,
});
test("destination policy keeps connection trust outside its closed editable schema", () => {
  const input = snapshot(),
    parsed = readDestinationPolicyState(input);
  assert.deepEqual(parsed, input);
  input.effective[0].prefix = "changed/";
  input.templates[0].target = "https://other.example";
  assert.equal(parsed.effective[0].prefix, "usage/");
  assert.equal(parsed.templates[0].target, "https://sink.example/logs");
  const zero = { ...row(), flush_seconds: 0, max_batch: 0 };
  assert.deepEqual(
    readDestinationPolicyState({
      ...snapshot(),
      override: [zero],
      source: "console",
    }).override,
    [zero],
  );
  assert.deepEqual(
    readDestinationPolicyState({
      ...snapshot(),
      override: [],
      effective: [],
      source: "console",
    }).effective,
    [],
  );
  for (const type of [
    "s3",
    "gcs",
    "azure_blob",
    "langfuse",
    "datadog",
    "http",
  ]) {
    const v = snapshot();
    v.templates[0].type = type;
    if (type === "datadog") v.templates[0].target = "datadoghq.com";
    assert.ok(readDestinationPolicyState(v));
  }
});
test("destination policy refuses private bindings, malformed targets and contradictory snapshots", () => {
  for (const v of [
    null,
    {},
    [],
    { ...snapshot(), version: -1 },
    { ...snapshot(), version: 2 ** 54 },
    { ...snapshot(), secret: "PRIVATE" },
    { ...snapshot(), trust_requires_restart: false },
    { ...snapshot(), applies_to: "all_old_batches" },
    { ...snapshot(), source: "console" },
    { ...snapshot(), override: [], effective: [] },
  ])
    assert.equal(readDestinationPolicyState(v), null);
  for (const key of [
    "endpoint",
    "auth_header_env",
    "profile",
    "credential",
    "type",
  ]) {
    const r = { ...row(), [key]: "PRIVATE" };
    assert.equal(readDestinationRows([r], templates()), null);
  }
  for (const target of [
    "https://user:PRIVATE@host.example/",
    "https://host.example/?token=PRIVATE",
    "https://host.example/#PRIVATE",
    "PRIVATE",
  ]) {
    const v = snapshot();
    v.templates[0].target = target;
    assert.equal(readDestinationPolicyState(v), null);
  }
  for (const change of [
    { id: "Bad ID" },
    { template_id: "unknown" },
    { prefix: "../private" },
    { prefix: "/absolute" },
    { prefix: "x".repeat(201) },
    { service: "é".repeat(129) },
    { flush_seconds: 301 },
    { max_batch: 5001 },
  ])
    assert.equal(
      readDestinationRows([{ ...row(), ...change }], templates()),
      null,
    );
  const mismatch = {
    ...snapshot(),
    source: "console",
    override: [{ ...row(), max_batch: 7 }],
  };
  assert.equal(readDestinationPolicyState(mismatch), null);
});
test("destination full-list drafts retain explicit zero and reject duplicate IDs and invalid bounds", () => {
  const d = destinationDraft([row()]);
  d[0].flush_seconds = "0";
  d[0].max_batch = "0";
  assert.equal(parseDestinationDraft(d, templates())[0].flush_seconds, 0);
  assert.deepEqual(parseDestinationDraft([], templates()), []);
  assert.equal(parseDestinationDraft([d[0], d[0]], templates()), null);
  for (const n of ["", "-1", "1e2", "01", "1.0", " 1", "5001"]) {
    assert.equal(
      parseDestinationDraft([{ ...d[0], max_batch: n }], templates()),
      null,
    );
  }
  assert.equal(
    readDestinationRows(
      Array.from({ length: 11 }, (_, i) => ({ ...row(), id: "row" + i })),
      templates(),
    ),
    null,
  );
});

test("legacy YAML service is readable without relaxing the managed-write byte limit", () => {
  const v = snapshot();
  v.effective[0].service = "é".repeat(129);
  assert.ok(readDestinationPolicyState(v));
  assert.equal(
    parseDestinationDraft(destinationDraft(v.effective), templates()),
    null,
  );
  assert.equal(
    readDestinationPolicyState({
      ...v,
      override: v.effective,
      source: "console",
    }),
    null,
  );
});

test("JSON row member order does not change the destination contract", () => {
  const v = {
    ...snapshot(),
    source: "console",
    override: [Object.fromEntries(Object.entries(row()).reverse())],
  };
  assert.ok(readDestinationPolicyState(v));
});

test("valid operator template paths keep their existing read contract", () => {
  const v = snapshot();
  v.templates[0].target = "https://sink.example/" + "a".repeat(9000);
  assert.ok(readDestinationPolicyState(v));
});

test("escaped path delimiters remain valid sanitized template targets", () => {
  const v = snapshot();
  v.templates[0].target = "https://sink.example/events%3Fpartition%23section";
  assert.ok(readDestinationPolicyState(v));
  v.templates[0].target = "https://sink.example/events?PRIVATE_QUERY";
  assert.equal(readDestinationPolicyState(v), null);
});
