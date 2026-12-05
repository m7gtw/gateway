import test from "node:test";
import assert from "node:assert/strict";
import {
  matchingParameterCatalog,
  trustedParameterCatalog,
  parameterDefinitions,
} from "../src/parameterCatalog.ts";
import { httpBootSettings } from "../src/bootSettings.ts";
import { lifecycleBootSettings } from "../src/lifecycleSettings.ts";

test("registry metadata accepts only the exact known safe generated subset", () => {
  assert.equal(matchingParameterCatalog(undefined), true);
  const good = trustedParameterCatalog();
  assert.equal(matchingParameterCatalog(good), true);
  good.parameters.reverse();
  good.parameters[0].sources.reverse();
  assert.equal(matchingParameterCatalog(good), true);
  const badCases = [
    null,
    [],
    {},
    { version: true, parameters: [] },
    { version: 13, parameters: trustedParameterCatalog().parameters },
  ];
  for (const bad of badCases)
    assert.equal(matchingParameterCatalog(bad), false);
  const mutations = [
    (c) => c.parameters.pop(),
    (c) => c.parameters.push(c.parameters[0]),
    (c) => (c.parameters[0].key = "__proto__"),
    (c) => (c.parameters[0].group = "private-canary"),
    (c) => (c.parameters[0].kind = "string"),
    (c) => (c.parameters[0].default = "1s"),
    (c) => (c.parameters[0].minimum = "0s"),
    (c) => (c.parameters[0].maximum = "1h"),
    (c) => c.parameters[0].sources.push("console"),
    (c) => delete c.parameters[0].sources[2],
    (c) => (c.parameters[0].sources[0] = "environment"),
    (c) => (c.parameters[0].environment = "PRIVATE_ENV_CANARY"),
    (c) => (c.parameters[0].restart_required = false),
    (c) => delete c.parameters[0].minimum,
    (c) => (c.secret = "private-canary"),
  ];
  for (const mutate of mutations) {
    const c = trustedParameterCatalog();
    mutate(c);
    assert.equal(matchingParameterCatalog(c), false);
  }
  const inherited = Object.create(trustedParameterCatalog());
  assert.equal(matchingParameterCatalog(inherited), false);
});
test("definition and UI exports cannot mutate trusted validation authority", () => {
  const c = trustedParameterCatalog();
  c.parameters[0].minimum = "0s";
  c.parameters[0].sources[0] = "console";
  assert.equal(matchingParameterCatalog(c), false);
  assert.equal(matchingParameterCatalog(trustedParameterCatalog()), true);
  const copy = parameterDefinitions("server");
  copy[0].default = "private-canary";
  copy[0].sources[0] = "console";
  assert.equal(parameterDefinitions("server")[0].default, "30s");
  assert.equal(parameterDefinitions("server")[0].sources[0], "default");
  assert.throws(() => (httpBootSettings[0].minimum = "0s"));
  assert.throws(() => lifecycleBootSettings[0].sources.push("console"));
  // Independent contract oracles, not values derived from the generator.
  assert.deepEqual(
    trustedParameterCatalog(1).parameters.map((x) => [
      x.key,
      x.default,
      x.minimum,
      x.maximum,
    ]),
    [
      ["server.read_timeout", "30s", "5s", "5m"],
      ["server.read_header_timeout", "5s", "1s", "1m"],
      ["server.idle_timeout", "1m", "1s", "30m"],
      ["lifecycle.drain_delay", "2s", "0s", "30s"],
      ["lifecycle.shutdown_timeout", "2m10s", "1s", "5m"],
    ],
  );
});

test("V2 typed network definitions preserve V1 mixed-backend compatibility", () => {
  const v1 = trustedParameterCatalog(1),
    v2 = trustedParameterCatalog(2);
  assert.equal(v1.version, 1);
  assert.equal(v1.parameters.length, 5);
  assert.equal(v2.version, 2);
  assert.equal(v2.parameters.length, 14);
  assert.equal(matchingParameterCatalog(v1), true);
  assert.equal(matchingParameterCatalog(v2), true);
  assert.deepEqual(v2.parameters.slice(0, 5), v1.parameters);
  assert.deepEqual(
    v2.parameters
      .slice(5)
      .map((x) => [x.key, x.kind, x.default, x.minimum, x.maximum]),
    [
      ["network.request_timeout", "duration", "2m", "100ms", "30m"],
      ["network.response_header_timeout", "duration", "30s", "10ms", "5m"],
      ["network.connect_timeout", "duration", "10s", "10ms", "1m"],
      ["network.tls_handshake_timeout", "duration", "10s", "10ms", "1m"],
      ["network.idle_connection_timeout", "duration", "1m30s", "1s", "30m"],
      ["network.max_idle_connections", "integer", "1024", "1", "10000"],
      ["network.max_idle_connections_per_host", "integer", "256", "1", "10000"],
      ["network.force_ipv4", "boolean", false, null, null],
      ["network.inflight_wait", "duration", "2s", "0s", "30s"],
    ],
  );
  for (const mutate of [
    (c) => (c.version = 1),
    (c) => (c.parameters[10].zero_is_default = false),
    (c) => delete c.parameters[10].zero_is_default,
    (c) => (c.parameters[10].default = 1024),
    (c) => (c.parameters[10].minimum = "0"),
    (c) => (c.parameters[10].maximum = "10001"),
    (c) => (c.parameters[12].default = "false"),
    (c) => (c.parameters[12].minimum = "false"),
    (c) => (c.parameters[12].zero_is_default = true),
    (c) => c.parameters[5].sources.push("environment"),
  ]) {
    const c = trustedParameterCatalog();
    mutate(c);
    assert.equal(matchingParameterCatalog(c), false);
  }
  const badLegacy = trustedParameterCatalog(1);
  badLegacy.parameters[0] = v2.parameters[5];
  assert.equal(matchingParameterCatalog(badLegacy), false);
});

test("V3 pool definitions preserve released catalog subsets and distinct zero contracts", () => {
  const v3 = trustedParameterCatalog(3);
  assert.equal(v3.parameters.length, 17);
  assert.equal(matchingParameterCatalog(v3), true);
  for (const [v, n] of [
    [1, 5],
    [2, 14],
  ])
    assert.deepEqual(
      trustedParameterCatalog(v).parameters,
      v3.parameters.slice(0, n),
    );
  assert.deepEqual(
    v3.parameters
      .slice(14)
      .map((d) => [
        d.key,
        d.group,
        d.default,
        d.minimum,
        d.maximum,
        d.zero_is_default,
      ]),
    [
      ["network.max_connections_per_host", "network", "0", "0", "10000", false],
      ["storage.database.max_connections", "database", "10", "1", "1000", true],
      ["storage.database.min_connections", "database", "1", "0", "1000", false],
    ],
  );
  for (const mutate of [
    (c) => (c.parameters[14].zero_is_default = true),
    (c) => delete c.parameters[16].zero_is_default,
    (c) => (c.parameters[15].maximum = "10000"),
    (c) => (c.parameters[16].default = "0"),
    (c) => (c.parameters[14].group = "database"),
    (c) => c.parameters[16].sources.push("environment"),
    (c) => (c.parameters[16].key = c.parameters[15].key),
  ]) {
    const bad = trustedParameterCatalog(3);
    mutate(bad);
    assert.equal(matchingParameterCatalog(bad), false);
  }
  const legacy = trustedParameterCatalog(2);
  legacy.parameters[5] = v3.parameters[14];
  assert.equal(matchingParameterCatalog(legacy), false);
});

test("V4 PostgreSQL durations preserve old catalogs and isolate zero from the positive range", () => {
  const v4 = trustedParameterCatalog(4);
  assert.equal(v4.parameters.length, 26);
  assert.equal(matchingParameterCatalog(v4), true);
  for (const [version, count] of [
    [1, 5],
    [2, 14],
    [3, 17],
  ])
    assert.deepEqual(
      trustedParameterCatalog(version).parameters,
      v4.parameters.slice(0, count),
    );
  assert.deepEqual(
    v4.parameters
      .slice(17)
      .map((d) => [
        d.key,
        d.default,
        d.minimum,
        d.maximum,
        d.zero_is_unlimited,
      ]),
    [
      [
        "storage.database.max_connection_lifetime",
        "30m",
        "1ms",
        "24h0m",
        undefined,
      ],
      [
        "storage.database.max_connection_idle_time",
        "5m",
        "1ms",
        "24h0m",
        undefined,
      ],
      ["storage.database.health_check_period", "1m", "1ms", "24h0m", undefined],
      ["storage.database.connect_timeout", "5s", "1ms", "24h0m", undefined],
      ["storage.database.acquire_timeout", "2s", "1ms", "24h0m", undefined],
      ["storage.database.startup_timeout", "10s", "1ms", "24h0m", undefined],
      ["storage.database.migration_timeout", "1m", "1ms", "24h0m", undefined],
      ["storage.database.statement_timeout", "60s", "1ms", "24h0m", true],
      [
        "storage.database.idle_in_transaction_timeout",
        "60s",
        "1ms",
        "24h0m",
        true,
      ],
    ],
  );
  for (const mutate of [
    (c) => (c.parameters[17].zero_is_unlimited = false),
    (c) => (c.parameters[17].zero_is_unlimited = true),
    (c) => delete c.parameters[24].zero_is_unlimited,
    (c) => (c.parameters[25].zero_is_unlimited = false),
    (c) => (c.parameters[24].minimum = "0s"),
    (c) => (c.parameters[24].default = "1m"),
    (c) => c.parameters[17].sources.push("environment"),
    (c) => (c.parameters[17].private = "PRIVATE_CANARY"),
  ]) {
    const bad = trustedParameterCatalog(4);
    mutate(bad);
    assert.equal(matchingParameterCatalog(bad), false);
  }
  const legacy = trustedParameterCatalog(3);
  legacy.parameters[15] = v4.parameters[17];
  assert.equal(matchingParameterCatalog(legacy), false);
});

test("V5 admission/runtime descriptors preserve raw-policy sentinels and own nested copies", () => {
  const v5 = trustedParameterCatalog(5);
  assert.equal(v5.parameters.length, 35);
  assert.equal(matchingParameterCatalog(v5), true);
  for (const [v, n] of [
    [1, 5],
    [2, 14],
    [3, 17],
    [4, 26],
  ])
    assert.deepEqual(
      trustedParameterCatalog(v).parameters,
      v5.parameters.slice(0, n),
    );
  assert.deepEqual(
    v5.parameters
      .slice(26, 32)
      .map((d) => [
        d.key,
        d.kind,
        d.default,
        d.minimum_positive,
        d.maximum,
        d.fallback,
        d.zero_behavior,
      ]),
    [
      [
        "network.max_inflight_requests",
        "admission_integer",
        "0",
        "1",
        "100000",
        "512",
        "default",
      ],
      [
        "network.max_buffered_request_mib",
        "admission_integer",
        "0",
        "8",
        "65536",
        "256",
        "automatic_when_stream_admission",
      ],
      [
        "network.max_relay_streams",
        "admission_integer",
        "0",
        "1",
        "100000",
        "2048",
        "automatic",
      ],
      [
        "network.max_relay_buffer_mib",
        "admission_integer",
        "0",
        "16",
        "65536",
        "256",
        "automatic",
      ],
      [
        "network.admission_memory_percent",
        "admission_integer",
        "0",
        "1",
        "100",
        "50",
        "default",
      ],
      [
        "network.stream_reservation_kib",
        "admission_integer",
        "0",
        "80",
        "65536",
        "80",
        "default",
      ],
    ],
  );
  assert.deepEqual(v5.parameters[32].sentinels, [
    { value: "-1", behavior: "off" },
  ]);
  assert.deepEqual(v5.parameters[34].sentinels, [
    { value: "-1", behavior: "off" },
    { value: "0", behavior: "automatic" },
  ]);
  assert.equal(v5.parameters[33].minimum_exclusive, true);
  for (const mutate of [
    (c) => (c.parameters[26].default = "512"),
    (c) => (c.parameters[27].minimum_positive = "0"),
    (c) => (c.parameters[28].zero_behavior = "default"),
    (c) => (c.parameters[32].sentinels[0].value = -1),
    (c) => c.parameters[34].sentinels.reverse(),
    (c) => (c.parameters[34].sentinels[0].extra = "PRIVATE_CANARY"),
    (c) => (c.parameters[33].minimum_exclusive = false),
    (c) => c.parameters[33].sources.push("environment"),
  ]) {
    const c = trustedParameterCatalog(5);
    mutate(c);
    assert.equal(matchingParameterCatalog(c), false);
  }
  const copy = trustedParameterCatalog(5);
  copy.parameters[32].sentinels[0].behavior = "changed";
  copy.parameters[34].sentinels.push({ value: "1", behavior: "off" });
  assert.equal(matchingParameterCatalog(trustedParameterCatalog(5)), true);
});

test("V6 exact managed family preserves all earlier descriptor prefixes", () => {
  const v6 = trustedParameterCatalog(6);
  assert.equal(v6.parameters.length, 54);
  for (const [v, n] of [
    [1, 5],
    [2, 14],
    [3, 17],
    [4, 26],
    [5, 35],
  ])
    assert.deepEqual(
      trustedParameterCatalog(v).parameters,
      v6.parameters.slice(0, n),
    );
  assert.equal(
    v6.parameters.slice(35).filter((d) => d.kind === "managed_duration").length,
    14,
  );
  for (const d of v6.parameters.slice(35))
    assert.equal(
      Object.keys(d).length,
      d.kind === "managed_duration" ? 14 : 11,
    );
});

test("V7 cache definitions preserve every released prefix and enum copies", () => {
  const latest = trustedParameterCatalog(7);
  for (const [v, n] of [
    [1, 5],
    [2, 14],
    [3, 17],
    [4, 26],
    [5, 35],
    [6, 54],
  ])
    assert.deepEqual(
      trustedParameterCatalog(v).parameters,
      latest.parameters.slice(0, n),
    );
  assert.equal(latest.parameters.length, 65);
  const count = {
    managed_duration: 14,
    defaulted_integer: 10,
    managed_enum: 8,
    conditional_fraction: 12,
  };
  for (const d of latest.parameters.slice(54))
    assert.equal(Object.keys(d).length, count[d.kind]);
  latest.parameters[64].values[0] = "private";
  assert.equal(matchingParameterCatalog(latest), false);
  assert.deepEqual(trustedParameterCatalog(7).parameters[64].values, [
    "key",
    "team",
  ]);
});
