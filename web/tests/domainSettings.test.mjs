import assert from "node:assert/strict";
import test from "node:test";
import {
  domainSpecs,
  readDomainPolicy,
  readIntegrationPolicy,
} from "../src/domainSettings.ts";

const rows = (group, source = "default") =>
  domainSpecs[group].map(([key, , fallback]) => ({
    key: `${group}.${key}`,
    group,
    value: fallback,
    default: fallback,
    source,
    restart_required: true,
  }));
const policy = (group) => ({ enabled: false, settings: rows(group) });
const integrations = () => ({
  secret_manager: {
    enabled: false,
    configured: false,
    kind: null,
    settings: rows("secret_manager"),
  },
  log_destinations: {
    enabled: false,
    configured_count: 1,
    entries: [{ type: "http", settings: rows("log_destinations") }],
  },
});

test("known policy defaults, explicit defaults, counts and null factories are distinct", () => {
  for (const group of ["realtime", "vector_stores"]) {
    let input = policy(group);
    assert.equal(
      readDomainPolicy(group, input).settings.length,
      domainSpecs[group].length,
    );
    input.settings.reverse();
    assert.equal(
      readDomainPolicy(group, input).settings[0].key,
      `${group}.${domainSpecs[group][0][0]}`,
    );
    input.settings.forEach((row) => (row.source = "yaml"));
    assert.ok(readDomainPolicy(group, input));
    input.settings.forEach((row) => {
      row.value = null;
      row.source = null;
    });
    assert.ok(readDomainPolicy(group, input));
  }
  const rt = policy("realtime");
  rt.settings[0].value = "30m0s";
  assert.ok(readDomainPolicy("realtime", rt));
  assert.ok(readIntegrationPolicy(integrations()));
  const unknown = integrations();
  unknown.secret_manager.configured = null;
  unknown.log_destinations.configured_count = null;
  unknown.log_destinations.entries = [];
  unknown.secret_manager.settings.forEach((row) => {
    row.value = null;
    row.source = null;
  });
  assert.ok(readIntegrationPolicy(unknown));
});

test("unknown/private fields, wrong shapes, duplicates and unsupported scalars fail closed", () => {
  for (const group of ["realtime", "vector_stores"])
    for (const mutate of [
      (x) => (x.endpoint = "https://private"),
      (x) => x.settings.push({ ...x.settings[0] }),
      (x) => (x.settings[0].value = "private-canary"),
      (x) => (x.settings[0].source = "console"),
      (x) => (x.settings[0].source = null),
      (x) => (x.settings[0].restart_required = false),
      (x) => (x.settings[0].default = "private"),
      (x) => (x.settings[0].extra = "private"),
    ]) {
      const x = policy(group);
      mutate(x);
      assert.equal(readDomainPolicy(group, x), null);
    }
  for (const mutate of [
    (x) => (x.secret_manager.kind = ["hashicorp_vault"]),
    (x) => (x.secret_manager.address = "private"),
    (x) => (x.secret_manager.configured = true),
    (x) => (x.log_destinations.entries[0].type = ["http"]),
    (x) => (x.log_destinations.entries[0].target = "private"),
    (x) => (x.log_destinations.configured_count = 2),
    (x) => (x.log_destinations.entries[0].settings[0].value = "301"),
  ]) {
    const x = integrations();
    mutate(x);
    assert.equal(readIntegrationPolicy(x), null);
  }
  const vector = policy("vector_stores");
  vector.settings[4].source = "yaml";
  vector.settings[4].value = "200";
  assert.equal(readDomainPolicy("vector_stores", vector), null);
});

import { trustedParameterCatalog } from "../src/parameterCatalog.ts";
test("V8 domain readers reject poisoned authority and apply integer floor to odd chunk sizes", () => {
  const v = policy("vector_stores");
  v.settings.find((r) => r.key.endsWith("chunk_chars")).value = "201";
  v.settings.find((r) => r.key.endsWith("chunk_overlap")).value = "100";
  assert.equal(readDomainPolicy("vector_stores", v), null);
  v.settings.find((r) => r.key.endsWith("chunk_overlap")).value = "99";
  for (const row of v.settings) row.source = "yaml";
  assert.ok(readDomainPolicy("vector_stores", v));
  const c = trustedParameterCatalog(8);
  c.parameters[78].maximum_divisor = 3;
  assert.equal(
    readDomainPolicy("vector_stores", policy("vector_stores"), c),
    null,
  );
  assert.equal(readIntegrationPolicy(integrations(), c), null);
  for (const version of [1, 7, 8])
    assert.ok(
      readDomainPolicy(
        "realtime",
        policy("realtime"),
        trustedParameterCatalog(version),
      ),
    );
});
