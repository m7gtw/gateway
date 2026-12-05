import assert from "node:assert/strict";
import test from "node:test";
import { readRuntimeBootSettings } from "../src/runtimeSettings.ts";

const snapshot = () => ({
  configured: [
    {
      key: "runtime.gc_percent",
      group: "runtime",
      value: "0",
      default: "200",
      source: "yaml",
      restart_required: true,
    },
    {
      key: "runtime.memory_limit_share",
      group: "runtime",
      value: "0.9",
      default: "0.9",
      source: "default",
      restart_required: true,
    },
    {
      key: "runtime.memory_limit_mib",
      group: "runtime",
      value: "0",
      default: "0",
      source: "yaml",
      restart_required: true,
    },
  ],
  applied: {
    gc_percent: 0,
    gc_source: "yaml",
    memory_limit_bytes: "9223372036854775807",
    memory_source: "runtime",
  },
  restart_required: true,
});

test("policy zero/auto stays separate from observed zero pressure and exact unbounded bytes", () => {
  const input = snapshot();
  input.configured.reverse();
  const parsed = readRuntimeBootSettings(input);
  assert.equal(parsed.configured[0].value, "0");
  assert.equal(parsed.configured[0].source, "yaml");
  assert.equal(parsed.configured[1].source, "default");
  assert.equal(parsed.configured[2].source, "yaml");
  assert.equal(parsed.applied.gc_percent, 0);
  assert.equal(parsed.applied.memory_limit_bytes, "9223372036854775807");
  assert.equal(parsed.applied.memory_source, "runtime");
  input.applied.memory_limit_bytes = "0";
  input.applied.memory_source = "environment";
  const pressure = readRuntimeBootSettings(input);
  assert.equal(pressure.applied.memory_limit_bytes, "0");
  assert.equal(pressure.applied.memory_source, "environment");
  assert.equal(parsed.applied.memory_limit_bytes, "9223372036854775807");
  parsed.configured[0].value = "-1";
  assert.equal(input.configured[2].value, "0");
});

test("all approved policy edges and tiny Go exponent shares survive without arbitrary floor", () => {
  for (const [index, valid, invalid] of [
    [0, ["-1", "0", "2147483647"], ["-2", "2147483648", "1.5", "01"]],
    [
      1,
      ["1", "0.5", "5e-324", "1e-10"],
      ["0", "-0.1", "1.00001", "1e-999", "NaN", "Infinity", ".9"],
    ],
    [
      2,
      ["-1", "0", "8796093022207"],
      ["-2", "8796093022208", "1.0", "01", "1MiB"],
    ],
  ]) {
    for (const value of valid) {
      const input = snapshot();
      Object.assign(input.configured[index], { value, source: "yaml" });
      assert.equal(
        readRuntimeBootSettings(input)?.configured[index].value,
        value,
        value,
      );
    }
    for (const value of invalid) {
      const input = snapshot();
      Object.assign(input.configured[index], { value, source: "yaml" });
      assert.equal(readRuntimeBootSettings(input), null, value);
    }
  }
});

test("applied values retain every permitted source, max-int and zero without JS number coercion", () => {
  for (const gc_source of ["default", "yaml", "environment", "runtime"])
    for (const gc_percent of [-1, 0, 200, 2147483647]) {
      const input = snapshot();
      Object.assign(input.applied, { gc_source, gc_percent });
      const parsed = readRuntimeBootSettings(input);
      assert.equal(parsed.applied.gc_source, gc_source);
      assert.equal(parsed.applied.gc_percent, gc_percent);
    }
  for (const memory_source of ["yaml", "derived", "environment", "runtime"])
    for (const memory_limit_bytes of [
      "0",
      "1",
      "9007199254740993",
      "9223372036854775807",
    ]) {
      const input = snapshot();
      Object.assign(input.applied, { memory_source, memory_limit_bytes });
      const parsed = readRuntimeBootSettings(input);
      assert.equal(parsed.applied.memory_source, memory_source);
      assert.equal(parsed.applied.memory_limit_bytes, memory_limit_bytes);
    }
  for (const change of [
    { gc_percent: -2 },
    { gc_percent: 2147483648 },
    { gc_percent: 1.1 },
    { gc_percent: "200" },
    { gc_percent: NaN },
    { gc_source: "derived" },
    { gc_source: "env" },
    { memory_source: "default" },
    ...[
      0,
      9223372036854775807,
      "9223372036854775808",
      "00",
      "-1",
      "1e3",
      "1.0",
      "+1",
      "1\n",
    ].map((memory_limit_bytes) => ({ memory_limit_bytes })),
  ]) {
    const input = snapshot();
    Object.assign(input.applied, change);
    assert.equal(readRuntimeBootSettings(input), null);
  }
});

test("unavailable observations require paired nulls and configured defaults are never applied inference", () => {
  const input = snapshot();
  input.configured.forEach((row) => {
    row.value = null;
    row.source = null;
  });
  Object.assign(input.applied, {
    gc_percent: null,
    gc_source: null,
    memory_limit_bytes: null,
    memory_source: null,
  });
  assert.deepEqual(readRuntimeBootSettings(input), input);
  for (const change of [
    { gc_percent: 200 },
    { gc_source: "runtime" },
    { memory_limit_bytes: "0" },
    { memory_source: "runtime" },
  ]) {
    const value = structuredClone(input);
    Object.assign(value.applied, change);
    assert.equal(readRuntimeBootSettings(value), null);
  }
  for (const change of [{ value: "200" }, { source: "default" }]) {
    const value = structuredClone(input);
    Object.assign(value.configured[0], change);
    assert.equal(readRuntimeBootSettings(value), null);
  }
});

test("bounded schema rejects unknown/private fields and false source defaults, then accepts a fresh valid snapshot", () => {
  for (const mutate of [
    (v) => {
      v.url = "PRIVATE_URL";
    },
    (v) => {
      v.restart_required = false;
    },
    (v) => {
      v.applied.env = "PRIVATE_ENV";
    },
    (v) => {
      delete v.applied.gc_source;
    },
    (v) => {
      v.configured.push(v.configured[0]);
    },
    (v) => {
      v.configured[1] = v.configured[0];
    },
    (v) => {
      v.configured[0].value = "PRIVATE_VALUE";
    },
    (v) => {
      v.configured[0].source = "environment";
    },
    (v) => {
      v.configured[0].group = "server";
    },
    (v) => {
      v.configured[0].key = "runtime.PRIVATE";
    },
    (v) => {
      v.configured[0].default = "100";
    },
    (v) => {
      v.configured[0].source = "default";
    },
    (v) => {
      v.configured[1].value = "0.9\n";
    },
    (v) => {
      v.configured[1].url = "PRIVATE_HOST";
    },
  ]) {
    const value = snapshot();
    mutate(value);
    assert.equal(readRuntimeBootSettings(value), null);
  }
  for (const value of [undefined, null, {}, [], { configured: [] }])
    assert.equal(readRuntimeBootSettings(value), null);
  const value = snapshot();
  value.configured = value.configured.map((row) => ({
    ...row,
    value: row.default,
    source: "default",
  }));
  assert.deepEqual(
    readRuntimeBootSettings(value).configured.map((row) => row.source),
    ["default", "default", "default"],
  );
  value.configured.forEach((row) => {
    row.source = "yaml";
  });
  assert.deepEqual(
    readRuntimeBootSettings(value).configured.map((row) => row.source),
    ["yaml", "yaml", "yaml"],
  );
});

test("runtime generated V5 policy constraints stay distinct from exact observed bytes", async () => {
  const { trustedParameterCatalog } = await import(
    "../src/parameterCatalog.ts"
  );
  const { runtimePolicySettings } = await import("../src/runtimeSettings.ts");
  for (const c of [undefined, ...[1, 2, 3, 4, 5].map(trustedParameterCatalog)])
    assert.deepEqual(readRuntimeBootSettings(snapshot(), c), snapshot());
  const tiny = snapshot();
  tiny.configured[1].value = "5e-324";
  tiny.configured[1].source = "yaml";
  tiny.configured[2].value = "-1";
  tiny.applied = {
    gc_percent: -1,
    gc_source: "environment",
    memory_limit_bytes: "33554433",
    memory_source: "environment",
  };
  const parsed = readRuntimeBootSettings(tiny, trustedParameterCatalog(5));
  assert.equal(parsed.configured[1].value, "5e-324");
  assert.equal(parsed.applied.memory_limit_bytes, "33554433");
  assert.equal(parsed.configured[2].value, "-1");
  for (const mutate of [
    (c) => (c.parameters[32].sentinels[0].value = "0"),
    (c) => (c.parameters[34].maximum = "9223372036854775807"),
    (c) => (c.parameters[33].minimum_exclusive = false),
  ]) {
    const bad = trustedParameterCatalog(5);
    mutate(bad);
    assert.equal(readRuntimeBootSettings(snapshot(), bad), null);
  }
  assert.throws(() => (runtimePolicySettings[0].sentinels[0].value = "0"));
  assert.throws(() =>
    runtimePolicySettings[0].sentinels.push({ value: "0", behavior: "off" }),
  );
  assert.throws(() => (runtimePolicySettings[0].default = "100"));
});
