import assert from "node:assert/strict";
import test from "node:test";
import {
  readDatabaseBootSettings,
  databaseBootSettings,
} from "../src/databaseSettings.ts";

function snapshot() {
  return {
    configured: [
      ["max_connection_lifetime", "30m", "45m", "yaml"],
      ["max_connection_idle_time", "5m", "5m", "default"],
      ["health_check_period", "1m", "1m", "yaml"],
      ["connect_timeout", "5s", "5s", "default"],
      ["acquire_timeout", "2s", "3s", "yaml"],
      ["startup_timeout", "10s", "10s", "default"],
      ["migration_timeout", "1m", "1m", "default"],
      ["statement_timeout", "60s", "0s", "yaml"],
      ["idle_in_transaction_timeout", "60s", "1m", "default"],
      ["tls.mode", "dsn", "verify_full", "yaml"],
      ["auto_migrate", "true", "false", "environment"],
      ["admission_timeout", "2s", "5s", "yaml"],
    ].map(([key, fallback, value, source]) => ({
      key: `storage.database.${key}`,
      group: "database",
      value,
      default: fallback,
      source,
      restart_required: true,
    })),
    session_defaults: {
      statement_timeout: { value: "2s", source: "connection" },
      idle_in_transaction_timeout: { value: "1m", source: "policy" },
    },
    restart_required: true,
  };
}

test("typed policy and selected connection startup values remain separate with exact provenance", () => {
  const input = snapshot();
  input.configured.reverse();
  const result = readDatabaseBootSettings(input);
  assert.equal(result.configured.length, 12);
  assert.deepEqual(
    result.configured.map((row) => row.source),
    [
      "yaml",
      "default",
      "yaml",
      "default",
      "yaml",
      "default",
      "default",
      "yaml",
      "default",
      "yaml",
      "environment",
      "yaml",
    ],
  );
  assert.equal(result.configured[7].value, "0s");
  assert.deepEqual(result.session_defaults.statement_timeout, {
    value: "2s",
    source: "connection",
  });
  assert.deepEqual(result.session_defaults.idle_in_transaction_timeout, {
    value: "1m",
    source: "policy",
  });
  input.session_defaults.statement_timeout.value = "3s";
  input.configured[2].value = "disable";
  assert.equal(result.session_defaults.statement_timeout.value, "2s");
  assert.equal(result.configured[9].value, "verify_full");
  result.configured[0].source = "default";
  assert.equal(input.configured[11].source, "yaml");
});

test("configured duration boundaries retain zero only for session fallbacks and semantic defaults", () => {
  for (let index = 0; index < 9; index++) {
    for (const value of ["1ms", "24h", ...(index >= 7 ? ["0s"] : [])]) {
      const x = snapshot();
      Object.assign(x.configured[index], { value, source: "yaml" });
      assert.equal(readDatabaseBootSettings(x)?.configured[index].value, value);
    }
    for (const value of [
      "-1ns",
      "24h1ns",
      "",
      ...(index < 7 ? ["0s", "999999ns"] : ["1ns", "500us", "999999ns"]),
    ]) {
      const x = snapshot();
      Object.assign(x.configured[index], { value, source: "yaml" });
      assert.equal(readDatabaseBootSettings(x), null, `${index}:${value}`);
    }
  }
  const fractional = snapshot();
  fractional.configured[7].value = "1.5ms";
  fractional.session_defaults.statement_timeout = {
    value: "1ms",
    source: "policy",
  };
  assert.equal(
    readDatabaseBootSettings(fractional)?.configured[7].value,
    "1.5ms",
  );
  assert.deepEqual(
    readDatabaseBootSettings(fractional)?.session_defaults.statement_timeout,
    { value: "1ms", source: "policy" },
  );
  const equalConnection = snapshot();
  equalConnection.session_defaults.statement_timeout = {
    value: "1m",
    source: "connection",
  };
  assert.equal(
    readDatabaseBootSettings(equalConnection)?.session_defaults
      .statement_timeout.source,
    "connection",
  );
  const x = snapshot();
  x.configured[8].default = "60s";
  x.configured[8].value = "1m0s";
  assert.equal(readDatabaseBootSettings(x)?.configured[8].source, "default");
  x.configured[8].value = "2m";
  assert.equal(readDatabaseBootSettings(x), null);
});

test("TLS is an allowlisted configured policy, never a negotiated-state or private-string field", () => {
  for (const value of ["dsn", "verify_full", "disable"]) {
    const x = snapshot();
    x.configured[9].value = value;
    assert.equal(readDatabaseBootSettings(x)?.configured[9].value, value);
  }
  for (const value of [
    "require",
    "verify-full",
    "PRIVATE_CERT_PATH",
    true,
    "https://PRIVATE_HOST",
  ]) {
    const x = snapshot();
    x.configured[9].value = value;
    assert.equal(readDatabaseBootSettings(x), null);
  }
  const x = snapshot();
  x.configured[9].source = "default";
  assert.equal(readDatabaseBootSettings(x), null);
});

test("selected startup parameters accept only bounded whole-millisecond observations and known sources", () => {
  for (const source of ["policy", "connection"])
    for (const value of ["0s", "1ms", "1m0s", "24h"]) {
      const x = snapshot();
      x.session_defaults.statement_timeout = { value, source };
      assert.deepEqual(
        readDatabaseBootSettings(x)?.session_defaults.statement_timeout,
        { value, source },
      );
    }
  for (const change of [
    { value: "1ns" },
    { value: "-1ms" },
    { value: "24h1ms" },
    { value: "2000" },
    { value: 2000 },
    { value: "PRIVATE_SESSION" },
    { source: "yaml" },
    { source: "environment" },
    { source: "console" },
    { source: null },
    { host: "PRIVATE_HOST" },
  ]) {
    const x = snapshot();
    Object.assign(x.session_defaults.statement_timeout, change);
    assert.equal(readDatabaseBootSettings(x), null);
  }
});

test("unknown unopened and opaque connection captures remain unavailable without policy inference", () => {
  const x = snapshot();
  x.configured = x.configured.map((row) => ({
    ...row,
    value: null,
    source: null,
  }));
  x.session_defaults = {
    statement_timeout: { value: null, source: null },
    idle_in_transaction_timeout: { value: null, source: null },
  };
  assert.deepEqual(readDatabaseBootSettings(x), x);
  const opaque = snapshot();
  opaque.session_defaults.statement_timeout = { value: null, source: null };
  const parsed = readDatabaseBootSettings(opaque);
  assert.equal(parsed.session_defaults.statement_timeout.value, null);
  assert.equal(parsed.configured[7].value, "0s");
  assert.equal(
    parsed.session_defaults.idle_in_transaction_timeout.source,
    "policy",
  );
  for (const row of [x.configured[0], x.session_defaults.statement_timeout]) {
    row.source = "yaml";
    assert.equal(readDatabaseBootSettings(x), null);
    row.source = null;
  }
});

test("malformed snapshots fail closed instead of echoing unknown connection or environment fields", () => {
  for (const x of [
    undefined,
    null,
    {},
    [],
    { ...snapshot(), restart_required: false },
    { ...snapshot(), connection: "PRIVATE_DSN" },
  ])
    assert.equal(readDatabaseBootSettings(x), null);
  for (const mutate of [
    (x) => x.configured.pop(),
    (x) => x.configured.push(x.configured[0]),
    (x) => (x.configured[1] = x.configured[0]),
    (x) => (x.configured[0].group = "network"),
    (x) => (x.configured[0].key = "storage.database.max_connections"),
    (x) => (x.configured[0].default = "1m"),
    (x) => (x.configured[0].source = "connection"),
    (x) => (x.configured[0].value = null),
    (x) => (x.configured[0].env = "PRIVATE_ENV"),
    (x) => delete x.configured[0].restart_required,
    (x) => (x.session_defaults.current_session = "PRIVATE_SESSION"),
    (x) => delete x.session_defaults.statement_timeout,
  ]) {
    const x = snapshot();
    mutate(x);
    assert.equal(readDatabaseBootSettings(x), null);
  }
  assert.ok(readDatabaseBootSettings(snapshot()));
});

test("PostgreSQL inspector consumes trusted V4 definitions with strict legacy compatibility", async () => {
  const { trustedParameterCatalog } = await import(
    "../src/parameterCatalog.ts"
  );
  const { databaseBootSettings } = await import("../src/databaseSettings.ts");
  for (const catalog of [
    undefined,
    trustedParameterCatalog(1),
    trustedParameterCatalog(2),
    trustedParameterCatalog(3),
    trustedParameterCatalog(4),
  ])
    assert.deepEqual(readDatabaseBootSettings(snapshot(), catalog), snapshot());
  assert.equal(databaseBootSettings.length, 12);
  assert.equal(databaseBootSettings[7].default, "60s");
  assert.equal(databaseBootSettings[8].default, "60s");
  assert.equal(databaseBootSettings[9].key, "storage.database.tls.mode");
  assert.equal(databaseBootSettings[10].key, "storage.database.auto_migrate");
  assert.equal(
    databaseBootSettings[11].key,
    "storage.database.admission_timeout",
  );
  assert.throws(() => (databaseBootSettings[0].default = "1m"));
  assert.throws(() => databaseBootSettings[7].sources.push("environment"));
  for (const mutate of [
    (c) => delete c.parameters[24].zero_is_unlimited,
    (c) => (c.parameters[25].zero_is_unlimited = false),
    (c) => (c.parameters[17].zero_is_unlimited = true),
    (c) => (c.parameters[24].minimum = "0s"),
    (c) => (c.parameters[24].default = "1m"),
    (c) => (c.parameters[17].private = "PRIVATE_CANARY"),
  ]) {
    const bad = trustedParameterCatalog(4);
    mutate(bad);
    assert.equal(readDatabaseBootSettings(snapshot(), bad), null);
  }
  const semantic = snapshot();
  semantic.configured[7].default = "1m";
  assert.equal(
    readDatabaseBootSettings(semantic, trustedParameterCatalog(4))
      ?.configured[7].default,
    "60s",
  );
});

import { bootstrapEnum } from "../src/bootstrapPolicy.ts";
test("TLS inspector default and accepted modes come from the fixed schema", () => {
  assert.equal(databaseBootSettings[9].default, "dsn");
  assert.deepEqual(bootstrapEnum("storage.database.tls.mode").values, [
    "dsn",
    "verify_full",
    "disable",
  ]);
});

test("migration_timeout may come from the environment, within its bounds", () => {
  const x = snapshot();
  Object.assign(x.configured[6], { value: "3m", source: "environment" });
  assert.deepEqual(readDatabaseBootSettings(x)?.configured[6], x.configured[6]);
  const beyond = snapshot();
  Object.assign(beyond.configured[6], { value: "25h", source: "environment" });
  assert.equal(readDatabaseBootSettings(beyond), null);
  // No other duration row has that source.
  const other = snapshot();
  Object.assign(other.configured[5], { source: "environment" });
  assert.equal(readDatabaseBootSettings(other), null);
});

test("auto_migrate is a true/false row; no other non-duration row may come from the environment", () => {
  for (const [value, source] of [
    ["true", "default"],
    ["true", "yaml"],
    ["false", "yaml"],
    ["true", "environment"],
    ["false", "environment"],
  ]) {
    const x = snapshot();
    Object.assign(x.configured[10], { value, source });
    assert.deepEqual(
      readDatabaseBootSettings(x)?.configured[10],
      x.configured[10],
    );
  }
  for (const change of [
    { value: "false", source: "default" },
    { value: "yes" },
    { value: true },
    { value: "False" },
    { source: "console" },
    { default: "false" },
  ]) {
    const x = snapshot();
    Object.assign(x.configured[10], change);
    assert.equal(readDatabaseBootSettings(x), null, JSON.stringify(change));
  }
  const x = snapshot();
  x.configured[9].source = "environment";
  assert.equal(readDatabaseBootSettings(x), null);
  const missing = snapshot();
  missing.configured.pop();
  assert.equal(readDatabaseBootSettings(missing), null);
});

test("admission_timeout is the twelfth row, bounded 250ms to 30s with default 2s", () => {
  for (const value of ["250ms", "2s", "30s"]) {
    const x = snapshot();
    x.configured[11].value = value;
    assert.equal(readDatabaseBootSettings(x)?.configured[11].value, value);
  }
  for (const value of ["249ms", "30.001s", "0s", "1m"]) {
    const x = snapshot();
    x.configured[11].value = value;
    assert.equal(readDatabaseBootSettings(x), null, value);
  }
  const defaulted = snapshot();
  Object.assign(defaulted.configured[11], { value: "2s", source: "default" });
  assert.equal(
    readDatabaseBootSettings(defaulted)?.configured[11].source,
    "default",
  );
  const eleven = snapshot();
  eleven.configured.pop();
  assert.equal(readDatabaseBootSettings(eleven), null);
});
