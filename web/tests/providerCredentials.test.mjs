import test from "node:test";
import assert from "node:assert/strict";
import {
  trustedParameterCatalog,
  matchingParameterCatalog,
} from "../src/parameterCatalog.ts";
import {
  readProviderPoolDefinition,
  readProviderCredentialAccess,
  providerPoolAccess,
  readProviderPoolView,
  findProviderPoolView,
  providerPoolDraft,
  providerPoolPayload,
  newProviderCredential,
} from "../src/providerCredentials.ts";
const catalog = () => trustedParameterCatalog(13);
const definition = () => readProviderPoolDefinition(catalog());
const provider = () => ({
  credentials: [
    {
      id: "first",
      weight: 1,
      weight_source: "default",
      cooldown: "1.001s",
      cooldown_source: "console",
      disabled: false,
      credential_configured: true,
      credential_source: "console",
    },
  ],
  primary_credential_id: "first",
  credential_pool_source: "console",
  credential_cooldown_statuses: [401, 429],
  credential_cooldown_statuses_source: "default",
  credential_selection_max_body_bytes: 65536,
  credential_selection_max_body_bytes_source: "default",
});
test("pool metadata V13 is strict, independently copied and keeps default historicalV12", () => {
  assert.equal(trustedParameterCatalog().version, 12);
  assert.equal(readProviderPoolDefinition(undefined), null);
  assert.equal(readProviderPoolDefinition(trustedParameterCatalog(12)), null);
  assert.ok(readProviderPoolDefinition(trustedParameterCatalog(14)));
  const malformedV14 = trustedParameterCatalog(14);
  malformedV14.parameters.find(
    (p) => p.kind === "provider_credential_pool",
  ).weight.default = 2;
  assert.equal(readProviderPoolDefinition(malformedV14), null);
  assert.equal(matchingParameterCatalog(catalog()), true);
  const poisoned = catalog();
  poisoned.parameters.at(-1).weight.default = 2;
  assert.equal(readProviderPoolDefinition(poisoned), null);
  const extra = catalog();
  extra.parameters.at(-1).secret.key = "private";
  assert.equal(matchingParameterCatalog(extra), false);
  const copy = definition();
  copy.cooldown_statuses.default[0] = 500;
  assert.deepEqual(definition().cooldown_statuses.default, [401, 429]);
});
test("safe pool DTO uses exact duration decimals and preserves sources while refusing contradictory or private fields", () => {
  const policy = definition();
  assert.ok(policy);
  for (const value of ["1001ms", "1.001s", "1.003s", "1h0m0s"]) {
    const p = provider();
    p.credentials[0].cooldown = value;
    assert.ok(readProviderPoolView(p, policy), value);
  }
  const mutations = [
    (p) => (p.credentials[0].cooldown = "1.0001s"),
    (p) => (p.credentials[0].cooldown = "1h1ms"),
    (p) => (p.credentials[0].api_key_env = "PRIVATE_REF"),
    (p) => (p.credentials[0].weight = 0),
    (p) => (p.credentials[0].weight = 2),
    (p) => (p.credential_cooldown_statuses = [401, 401]),
    (p) => (p.primary_credential_id = "missing"),
    (p) => (p.credential_selection_max_body_bytes = 1023),
    (p) => (p.credentials[0].credential_source = "unconfigured"),
    (p) => p.credentials.push({ ...p.credentials[0] }),
  ];
  for (const mutate of mutations) {
    const p = provider();
    mutate(p);
    assert.equal(readProviderPoolView(p, policy), null);
  }
});
test("pool writes preserve exact IDs, explicit empty statuses/default selection, blank existing keys and HTTP-safe material", () => {
  const policy = definition(),
    draft = providerPoolDraft(readProviderPoolView(provider(), policy));
  for (const value of ["1.001s", "1001ms", "1h0m0s"]) {
    draft.entries[0].cooldown = value;
    assert.equal(
      providerPoolPayload(draft, policy).provider.credentials[0].cooldown,
      value,
    );
  }
  draft.statuses = "";
  draft.maxBody = "0";
  const payload = providerPoolPayload(draft, policy);
  assert.deepEqual(payload.credential_secrets, {});
  assert.deepEqual(payload.provider.credential_cooldown_statuses, []);
  assert.equal(payload.provider.credential_selection_max_body_bytes, 0);
  draft.entries.push({
    ...newProviderCredential(policy),
    id: "second",
    secret: "synthetic\tkey",
  });
  assert.equal(
    providerPoolPayload(draft, policy).credential_secrets.second,
    "synthetic\tkey",
  );
  for (const value of [
    "synthetic\x01key",
    "synthetic\x7fkey",
    "synthetic\nkey",
    "x".repeat(2049),
  ]) {
    draft.entries[1].secret = value;
    assert.throws(() => providerPoolPayload(draft, policy));
  }
  draft.entries[1].secret = "";
  assert.throws(() => providerPoolPayload(draft, policy));
});

test("pool writer capabilities are closed, parent-bounded and authority-sensitive", () => {
  for (const value of [
    undefined,
    null,
    {},
    [],
    { pool_write: true },
    { pool_write: true, cooldown_write: true, extra: true },
    { pool_write: false, cooldown_write: true },
    { pool_write: "true", cooldown_write: false },
  ])
    assert.deepEqual(readProviderCredentialAccess(value), {
      pool_write: false,
      cooldown_write: false,
    });
  assert.deepEqual(
    readProviderCredentialAccess({ pool_write: true, cooldown_write: false }),
    { pool_write: true, cooldown_write: false },
  );
  assert.notEqual(
    providerPoolAccess(
      {
        features: {},
        permissions: [],
        provider_credential_access: { pool_write: true, cooldown_write: true },
      },
      "same",
    ),
    providerPoolAccess(
      {
        features: {},
        permissions: [],
        provider_credential_access: { pool_write: true, cooldown_write: false },
      },
      "same",
    ),
  );
});
test("the pool view is read from the provider of config.providers with that ID", () => {
  const policy = definition(),
    other = { id: "other" },
    mine = { ...provider(), id: "mine" };
  assert.deepEqual(
    findProviderPoolView([other, mine], "mine", policy),
    readProviderPoolView(mine, policy),
  );
  assert.equal(findProviderPoolView([other], "mine", policy), null);
  assert.equal(findProviderPoolView(undefined, "mine", policy), null);
});
