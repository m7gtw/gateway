import assert from "node:assert/strict";
import test from "node:test";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
import {
  cacheBackendPayload,
  cachePolicySpecs,
  readCacheSettings,
} from "../src/cacheBackend.ts";

const config = { version: 8, models: [], features: {} };
const find = (method, path) =>
  endpoints.find((e) => e.method === method && e.path === path);

test("cache backend example reads the Redis URL from stdin, never argv", () => {
  const example = exampleFor(
    find("PUT", "/api/v1/admin/cache-backend"),
    config,
    "http://localhost:8080",
  );
  assert.match(example, /CACHE_REDIS_URL:\?Set CACHE_REDIS_URL/);
  assert.match(example, /printf '%s' "\$CACHE_REDIS_URL" \| jq -Rs/);
  assert.match(example, /--data-binary @-/);
  assert.match(example, /CONTROL_VERSION=\$\(curl/);
  assert.doesNotMatch(example, /rediss:\/\/user:password@host:6380/);
  assert.doesNotMatch(example, /--data-raw .*url/);
});

test("workload and owner examples use their own optimistic versions", () => {
  const update = exampleFor(
    find("PUT", "/api/v1/admin/workloads/{id}"),
    config,
    "http://localhost:8080",
  );
  assert.match(update, /WORKLOAD_VERSION=\$\(curl .*workloads\/\$WORKLOAD_ID/);
  assert.match(update, /--argjson version "\$WORKLOAD_VERSION"/);
  assert.doesNotMatch(update, /CONTROL_VERSION/);
  const owner = exampleFor(
    find("PUT", "/api/v1/admin/keys/{id}/owner"),
    config,
    "http://localhost:8080",
  );
  assert.match(owner, /KEY_OWNER_VERSION=/);
  assert.match(owner, /OWNER_USER_ID:\?/);
  assert.match(owner, /\/keys\/\$KEY_ID\/owner/);
  assert.doesNotMatch(owner, /CONTROL_VERSION/);
  const create = exampleFor(
    find("POST", "/api/v1/admin/workloads"),
    config,
    "http://localhost:8080",
  );
  assert.match(create, /--arg team "\$TEAM_ID"/);
  assert.doesNotMatch(create, /'\{[^']*"\$TEAM_ID"/);
});

test("memory payload carries no stale remote fields; redis omits an empty URL", () => {
  const draft = {
    backend: "memory",
    namespace: "old",
    addresses: "a:1",
    timeout: "250ms",
    max_entries: 256,
    max_bytes: 1,
    max_response_bytes: 1,
    max_concurrency: 16,
    allow_insecure: true,
    tls_enabled: false,
    tls_server_name: "",
    tls_ca_pem: "",
    url: "redis://x:1/0",
    rotate_content_key: true,
  };
  assert.deepEqual(cacheBackendPayload(draft, 4), {
    version: 4,
    backend: "memory",
    max_entries: 256,
    max_bytes: 1,
    max_response_bytes: 1,
  });
  const redis = cacheBackendPayload(
    { ...draft, backend: "redis", url: "  " },
    4,
  );
  assert.equal("url" in redis, false);
  assert.equal("addresses" in redis, false);
  const memcached = cacheBackendPayload(
    { ...draft, backend: "memcached", addresses: " a:1 , ,b:2 " },
    4,
  );
  assert.deepEqual(memcached.addresses, ["a:1", "b:2"]);
  assert.equal("url" in memcached, false);
});

function safeSettings(kind = "memory", source = "default", installed = false) {
  return cachePolicySpecs.map((spec, index) => {
    const applicable =
      kind !== null && (kind !== "memory" || (index !== 0 && index !== 4));
    const inactive = kind === null || (installed && !applicable);
    return {
      key: spec.key,
      group: "cache",
      value: inactive ? null : spec.default,
      default: spec.default,
      source: inactive ? null : source,
      restart_required: source !== "console",
      applicable,
    };
  });
}
function snapshot() {
  return {
    configured: { backend: "memory", settings: safeSettings() },
    process: {
      backend: "memory",
      enabled: false,
      state: "constructed",
      settings: safeSettings("memory", "default", true),
    },
  };
}

test("cache metadata separates desired and installed policies and inactive memory options", () => {
  const value = snapshot();
  assert.ok(readCacheSettings(value));
  assert.equal(readCacheSettings(value).process.settings[0].value, null);
  value.configured = {
    backend: "redis",
    settings: safeSettings("redis", "console"),
  };
  value.process.state = "pending_retry";
  value.process.enabled = true;
  assert.ok(readCacheSettings(value));
  value.process.backend = "memcached";
  value.process.settings = safeSettings("memcached", "console", true);
  assert.ok(readCacheSettings(value));
  const unknown = snapshot();
  for (const layer of [unknown.configured, unknown.process])
    for (const row of layer.settings) {
      row.value = null;
      row.source = null;
    }
  assert.ok(readCacheSettings(unknown));
});

test("cache metadata rejects malformed private, duplicate, source and applicability snapshots", () => {
  for (const mutate of [
    (v) => {
      v.configured.namespace = "private-canary";
    },
    (v) => {
      v.configured.backend = "private-host";
    },
    (v) => {
      v.process.state = "healthy";
    },
    (v) => {
      v.process.backend = null;
    },
    (v) => {
      v.configured.settings.pop();
    },
    (v) => {
      v.configured.settings[1] = v.configured.settings[2];
    },
    (v) => {
      v.configured.settings[0].value = "http://private-canary";
    },
    (v) => {
      v.configured.settings[1].value = "0256";
    },
    (v) => {
      v.configured.settings[1].value = "257";
    },
    (v) => {
      v.configured.settings[2].source = "environment";
    },
    (v) => {
      v.configured.settings[2].source = "console";
    },
    (v) => {
      v.configured.settings[0].source = null;
    },
    (v) => {
      v.process.settings[0].value = "250ms";
    },
    (v) => {
      v.process.settings[1].applicable = false;
    },
    (v) => {
      v.process.state = "unavailable";
    },
  ]) {
    const value = snapshot();
    mutate(value);
    assert.equal(readCacheSettings(value), null);
  }
});

test("memory oversize bypass is valid and never treated as a remote slot configuration", () => {
  const value = snapshot();
  value.configured.settings[2].value = "2048";
  value.configured.settings[2].source = "yaml";
  assert.ok(readCacheSettings(value));
  value.configured.backend = "redis";
  for (const row of value.configured.settings) row.applicable = true;
  assert.equal(readCacheSettings(value), null);
  const reordered = snapshot();
  reordered.configured.settings.reverse();
  assert.ok(readCacheSettings(reordered));
});

test("cache safe rows reject a present malformed catalog without using compatibility fallback", () => {
  const payload = {
    configured: { backend: "memory", settings: [] },
    process: {
      backend: "memory",
      enabled: false,
      state: "constructed",
      settings: [],
    },
  };
  assert.equal(
    readCacheSettings(payload, { version: 7, parameters: [] }),
    null,
  );
  assert.equal(cachePolicySpecs[0].default, "250ms");
  assert.equal(cachePolicySpecs[1].default, "256");
  assert.equal(cachePolicySpecs[2].default, "33554432");
  assert.equal(cachePolicySpecs[3].default, "65536");
  assert.equal(cachePolicySpecs[4].default, "16");
});
