import test from "node:test";
import assert from "node:assert/strict";
import {
  trustedParameterCatalog,
  matchingParameterCatalog,
} from "../src/parameterCatalog.ts";
import {
  providerNetworkDefinition,
  readNetworkReferences,
  readNetworkAccess,
  normalizeNoProxy,
  networkProfileError,
  readNetworkFacts,
  readNetworkEditor,
  networkPayload,
} from "../src/providerNetwork.ts";
import { readProviderPoolDefinition } from "../src/providerCredentials.ts";
import { systemPromptDefinition } from "../src/modelSystemPrompt.ts";
import { targetWhenDefinition } from "../src/targetWhen.ts";
const metadata = () => trustedParameterCatalog(21),
  definition = () => providerNetworkDefinition(metadata());
const refs = () => ({
  ca_file_env: ["GLOBAL_CA", "OWN_CA"],
  client_cert_file_env: ["OWN_CERT"],
  client_key_file_env: ["OWN_KEY"],
  proxy_url_env: ["GLOBAL_PROXY"],
});
const globalRefs = () => ({ ...refs(), ca_file_env: ["GLOBAL_CA"] });
const facts = (configured = false) => ({
  configured,
  source: configured ? "yaml" : "global",
  inherits_global: !configured,
  ca_configured: false,
  mtls_configured: false,
  proxy_configured: false,
  no_proxy_rules: 0,
  operational_enabled: true,
});
test("V21 appends one closed network definition and preserves earlier editors", () => {
  const c = metadata();
  assert.equal(c.parameters.length, 109);
  assert.equal(matchingParameterCatalog(c), true);
  assert.deepEqual(
    c.parameters.slice(0, 108),
    trustedParameterCatalog(20).parameters,
  );
  assert.equal(trustedParameterCatalog().version, 12);
  assert.ok(definition());
  assert.ok(readProviderPoolDefinition(c));
  assert.ok(systemPromptDefinition(c));
  assert.ok(targetWhenDefinition(c));
  const bad = metadata();
  bad.parameters.at(-1).reference_max_bytes = 129;
  assert.equal(providerNetworkDefinition(bad), null);
  assert.equal(providerNetworkDefinition(trustedParameterCatalog(20)), null);
});
test("reference grants and capability are closed, full-value ENV names and same-slot only", () => {
  const d = definition();
  assert.ok(readNetworkReferences(refs(), d, 2));
  assert.equal(readNetworkReferences(refs(), d, 1), null);
  assert.equal(
    readNetworkAccess({ write: true, global_references: globalRefs() }, d)
      .write,
    true,
  );
  for (const raw of [
    undefined,
    {},
    { write: true },
    { write: false, global_references: globalRefs() },
    {
      write: true,
      global_references: { ...globalRefs(), path: ["PRIVATE_PATH"] },
    },
  ])
    assert.equal(readNetworkAccess(raw, d).write, false);
  for (const name of [
    "OWN_CA\n",
    "A".repeat(129),
    "1ENV",
    "/file/path",
    "https://proxy.example",
  ])
    assert.equal(
      readNetworkReferences({ ...refs(), ca_file_env: [name] }, d, 2),
      null,
    );
  assert.ok(
    networkProfileError({ ca_file_env: "OTHER_PROVIDER_CA" }, d, refs()),
  );
  assert.ok(networkProfileError({ ca_file_env: "OWN_KEY" }, d, refs()));
  assert.ok(
    networkProfileError({ client_cert_file_env: "OWN_CERT" }, d, refs()),
  );
  assert.equal(
    networkProfileError(
      { client_cert_file_env: "OWN_CERT", client_key_file_env: "OWN_KEY" },
      d,
      refs(),
    ),
    "",
  );
});
test("no-proxy finite grammar canonicalizes without DNS or wildcard expansion", () => {
  for (const [raw, want] of [
    ["API.EXAMPLE.COM", "api.example.com"],
    [".Example.COM", ".example.com"],
    ["api.example.com:00443", "api.example.com:443"],
    ["10.0.0.0/8", "10.0.0.0/8"],
    ["2001:0db8::/32", "2001:db8::/32"],
    ["::1", "::1"],
    ["[2001:db8::1]:443", "[2001:db8::1]:443"],
    ["::ffff:192.0.2.1", "192.0.2.1"],
  ])
    assert.equal(normalizeNoProxy(raw), want, raw);
  for (const raw of [
    "",
    " api.example.com",
    "api.example.com ",
    "https://api.example.com",
    "api.example.com/path",
    "host@proxy",
    "*.example.com",
    "*",
    "10.1.0.0/8",
    "10.0.0.0/8:443",
    "::ffff:192.0.2.0/120",
    "[::1]",
    "[::1]:0",
    "host:65536",
    "host:443?x",
    "host\n",
    "bad..host",
    "-host",
    "host.",
    "fe80::1%en0",
  ])
    assert.equal(normalizeNoProxy(raw), null, raw);
  assert.ok(
    networkProfileError(
      { no_proxy: ["EXAMPLE.COM", "example.com"] },
      definition(),
      refs(),
    ),
  );
  assert.ok(
    networkProfileError(
      { no_proxy: Array(65).fill("host") },
      definition(),
      refs(),
    ),
  );
});
test("safe facts are truthful and private writer projection cannot contradict policy", () => {
  assert.ok(readNetworkFacts(facts(), false));
  for (const change of [
    { source: "default" },
    { configured: true },
    { operational_enabled: false },
    { no_proxy_rules: -1 },
    { ca_file_env: "PRIVATE_REF" },
  ])
    assert.equal(readNetworkFacts({ ...facts(), ...change }, false), null);
  const p = {
    network_policy: facts(true),
    network: {},
    network_references: refs(),
  };
  assert.ok(readNetworkEditor(p, definition(), true));
  assert.equal(
    readNetworkEditor({ ...p, network: null }, definition(), true),
    null,
  );
  assert.equal(
    readNetworkEditor(
      { ...p, network: { ca_file_env: "OWN_CA" } },
      definition(),
      true,
    ),
    null,
  );
  assert.equal(
    readNetworkEditor(
      {
        ...p,
        network_references: { ...refs(), ca_file_env: ["OTHER_CA"] },
        network: { ca_file_env: "OWN_CA" },
      },
      definition(),
      true,
    ),
    null,
  );
});
test("omission/null/empty replacement are distinct; no silent fallback on invalid profile", () => {
  assert.deepEqual(networkPayload(false, null, null, null), {});
  assert.deepEqual(networkPayload(true, null, definition(), refs()), {
    network: null,
  });
  assert.deepEqual(networkPayload(true, {}, definition(), refs()), {
    network: {},
  });
  assert.deepEqual(
    networkPayload(
      true,
      { no_proxy: ["API.EXAMPLE.COM"] },
      definition(),
      refs(),
    ),
    { network: { no_proxy: ["api.example.com"] } },
  );
  assert.throws(() =>
    networkPayload(true, { proxy_url_env: "UNADMITTED" }, definition(), refs()),
  );
  for (const p of [
    [],
    { unknown: true },
    { no_proxy: null },
    { ca_file_env: null },
  ])
    assert.ok(networkProfileError(p, definition(), refs()));
});
