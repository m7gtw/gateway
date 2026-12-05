import assert from "node:assert/strict";
import test from "node:test";
import {
  identifiersWidening,
  providerLabelsPayload,
  providerLabelsText,
  providerRequestLabelsSummary,
} from "../src/providerRequestLabels.ts";

// The Providers page says which request labels Vertex AI targets
// receive and how their values are written.
const settings = {
  enabled: true,
  organization: "organization",
  team: "cost_center",
  key_id: "key_id",
  values: "policy",
  digest_key: "provider_encryption_key",
  max_labels: 64,
  max_length: 63,
  source: "yaml",
  restart_required: false,
};

test("the summary names the label keys and how values are written", () => {
  assert.equal(providerRequestLabelsSummary({}), "");
  const plain = providerRequestLabelsSummary({
    provider_request_labels: settings,
  });
  assert.match(plain, /organization, cost_center and key_id/);
  assert.match(plain, /identifiers to hashed/);
  assert.match(plain, /provider_request_labels in the gateway YAML/);
  const hashed = providerRequestLabelsSummary({
    provider_request_labels: { ...settings, values: "hashed" },
  });
  assert.match(hashed, /Every value is a digest/);
});

test("a per-process digest key is called out", () => {
  const text = providerRequestLabelsSummary({
    provider_request_labels: {
      ...settings,
      values: "hashed",
      digest_key: "process",
    },
  });
  assert.match(text, /random key of this process/);
});

test("going back to plain identifiers asks for confirmation", () => {
  assert.deepEqual(identifiersWidening("hashed", "plain"), []);
  assert.deepEqual(identifiersWidening("hashed", "hashed"), []);
  assert.deepEqual(identifiersWidening("plain", undefined), []);
  assert.equal(identifiersWidening("plain", "hashed").length, 1);
  assert.equal(identifiersWidening(undefined, "hashed").length, 1);
});

// A connection's static labels round-trip through the editor text,
// and empty text sends nothing, which clears them on save.
test("static request labels round-trip as name: value lines", () => {
  const text = providerLabelsText({ env: "prod", app: "m7gtw" });
  assert.equal(text, "app: m7gtw\nenv: prod");
  assert.deepEqual(providerLabelsPayload(text), {
    request_labels: { app: "m7gtw", env: "prod" },
  });
  assert.deepEqual(providerLabelsPayload("  \n"), {});
  assert.equal(providerLabelsText(undefined), "");
});
