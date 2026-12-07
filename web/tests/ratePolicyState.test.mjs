import test from "node:test";
import assert from "node:assert/strict";
import {
  trustedParameterCatalog,
  matchingParameterCatalog,
} from "../src/parameterCatalog.ts";
import {
  rateDefinition,
  rateAccess,
  rateAuthority,
  rateDraft,
  ratePayload,
  validRateDraft,
  policyWritable,
  readRateStatus,
} from "../src/ratePolicyState.ts";
const model = {
  id: "model-hour",
  subject: "model",
  subject_id: "canonical",
  requests_per_window: 60,
  window: "1h",
  disabled: false,
};
const keyModel = {
  ...model,
  id: "key-day",
  subject: "key_model",
  subject_id: "key_fixture",
  model_id: "canonical",
  window: "1d",
};
const legacy = {
  id: "key-minute",
  subject: "key",
  subject_id: "key_fixture",
  rpm: 5,
  max_concurrent: 2,
  disabled: false,
};
const config = () => ({
  version: 7,
  admin_user_id: "admin",
  admin_role: "admin",
  permissions: ["rates:read", "rates:manage"],
  features: {
    rate_limits: true,
    concurrency_limits: true,
    model_rate_limits: true,
    key_model_rate_limits: true,
    long_window_rate_limits: true,
    rate_policy_management: true,
  },
  rate_policy_access: {
    model_write: true,
    keymodel_write: true,
    window_write: true,
  },
  infrastructure: { parameter_catalog: trustedParameterCatalog(14) },
  rate_policies: [model, keyModel, legacy],
});
const status = () => ({
  schema_version: 2,
  configuration_version: 7,
  observed_at: "2026-11-12T12:00:30Z",
  items: [
    {
      ...model,
      disabled: undefined,
      requests_per_window: 60,
      window_start: "2026-11-12T12:00:00Z",
      resets_at: "2026-11-12T13:00:00Z",
      used: 2,
      remaining: 58,
    },
    {
      ...keyModel,
      disabled: undefined,
      window_start: "2026-11-12T00:00:00Z",
      resets_at: "2026-11-13T00:00:00Z",
      used: 3,
      remaining: 57,
    },
  ].map(({ disabled, ...row }) => row),
});
test("V14 append is typed, copied and never substitutes metadata or new-writer authority", () => {
  assert.equal(trustedParameterCatalog().version, 12);
  assert.ok(matchingParameterCatalog(trustedParameterCatalog(13)));
  assert.ok(rateDefinition(trustedParameterCatalog(14)));
  assert.equal(rateDefinition(trustedParameterCatalog(13)), null);
  const bad = trustedParameterCatalog(14);
  bad.parameters.at(-1).requests_per_window.maximum = 999;
  assert.equal(rateDefinition(bad), null);
  assert.equal(rateDefinition(undefined), null);
  const c = config();
  assert.equal(policyWritable(model, c), true);
  c.rate_policy_access.window_write = false;
  assert.equal(policyWritable(model, c), false);
  assert.equal(policyWritable({ ...model, window: "1m" }, c), true);
  assert.equal(policyWritable(legacy, c), true);
  assert.deepEqual(
    rateAccess({
      model_write: false,
      keymodel_write: true,
      window_write: true,
    }),
    { model_write: false, keymodel_write: true, window_write: true },
  );
  for (const value of [
    undefined,
    {},
    {
      model_write: true,
      keymodel_write: true,
      window_write: true,
      unknown: true,
    },
  ])
    assert.deepEqual(rateAccess(value), {
      model_write: false,
      keymodel_write: false,
      window_write: false,
    });
  const before = rateAuthority(c, "csrf");
  c.features.key_model_rate_limits = false;
  assert.notEqual(rateAuthority(c, "csrf"), before);
});
test("new profile payloads omit legacy signals and legacy conversion is explicit", () => {
  const definition = rateDefinition(trustedParameterCatalog(14)),
    draft = rateDraft(keyModel);
  assert.ok(validRateDraft(draft, definition));
  assert.ok(!validRateDraft(draft, null));
  assert.deepEqual(ratePayload(draft, false), {
    id: "key-day",
    subject: "key_model",
    subject_id: "key_fixture",
    requests_per_window: 60,
    window: "1d",
    model_id: "canonical",
    disabled: false,
  });
  for (const mutate of [
    (d) => (d.requests_per_window = 0),
    (d) => (d.requests_per_window = 1000001),
    (d) => (d.window = "2h"),
    (d) => (d.model_id = ""),
    (d) => (d.rpm = 1),
    (d) => (d.max_concurrent = 1),
  ]) {
    const d = { ...draft };
    mutate(d);
    assert.equal(validRateDraft(d, definition), false);
  }
  const old = rateDraft(legacy);
  assert.deepEqual(ratePayload(old, true), {
    id: "key-minute",
    subject: "key",
    subject_id: "key_fixture",
    rpm: 5,
    max_concurrent: 2,
    disabled: false,
    requests_per_window: 0,
    window: "",
    model_id: "",
  });
  assert.ok(!Object.hasOwn(ratePayload(old, false), "window"));
});
test("V2 counters bind full config identity, distinct window and limit; malformed or stale state never invents usage", () => {
  const c = config();
  const result = readRateStatus(status(), c);
  assert.equal(result.items.get("model-hour").window, "1h");
  assert.equal(result.items.get("key-day").resetsAt, "2026-11-13T00:00:00Z");
  for (const mutate of [
    (s) => s.configuration_version++,
    (s) => delete s.observed_at,
    (s) => (s.observed_at = null),
    (s) => (s.items[0].rpm = 60),
    (s) => (s.items[0].subject_id = "alias-of"),
    (s) => (s.items[1].model_id = "foreign"),
    (s) => (s.items[0].window = "1m"),
    (s) => (s.items[0].resets_at = "2026-11-12T12:01:00Z"),
    (s) => (s.items[0].remaining = 59),
    (s) => s.items.push(s.items[0]),
    (s) => (s.items[0].secret = "private"),
    (s) => (s.observed_at = "2026-11-12T13:00:00Z"),
  ]) {
    const raw = status();
    mutate(raw);
    assert.equal(readRateStatus(raw, c), null);
  }
  c.features.long_window_rate_limits = false;
  assert.equal(readRateStatus(status(), c), null);
  const off = config();
  off.features.rate_limits = false;
  assert.ok(
    readRateStatus(
      {
        schema_version: 2,
        configuration_version: 7,
        observed_at: null,
        items: [],
      },
      off,
    ),
  );
  assert.equal(
    readRateStatus(
      {
        schema_version: 2,
        configuration_version: 7,
        observed_at: "2026-11-12T12:00:30Z",
        items: [],
      },
      off,
    ),
    null,
  );
});
test("V1 compatibility only applies legacy minute rows and replica-local concurrency", () => {
  const raw = {
    window_start: "2026-11-12T12:00:00Z",
    resets_at: "2026-11-12T12:01:00Z",
    items: [{ id: "key-minute", rpm: 5, used: 2, remaining: 3 }],
    concurrency: {
      scope: "process",
      process_instance_id: "replica",
      items: [{ id: "key-minute", max_concurrent: 2, in_flight: 3 }],
    },
  };
  assert.equal(readRateStatus(raw, config()).concurrency.items[0].in_flight, 3);
  assert.equal(
    readRateStatus(
      {
        ...raw,
        items: [{ id: "model-hour", rpm: 60, used: 2, remaining: 58 }],
      },
      config(),
    ),
    null,
  );
  assert.equal(readRateStatus({ ...raw, schema_version: 3 }, config()), null);
  const perUser = config();
  perUser.rate_policies = [
    { ...legacy, subject: "end_user", max_concurrent: 0 },
  ];
  assert.equal(
    readRateStatus({ ...raw, concurrency: undefined }, perUser),
    null,
  );
});

test("request-window curl examples negotiate V2 and select current real config identities", async () => {
  const { ratePolicyExample } = await import("../src/ratePolicyExamples.ts");
  const put = ratePolicyExample(
    { method: "PUT", path: "/api/v1/admin/rate-policies/{id}" },
    "http://localhost:8080",
  );
  assert.match(put, /parameter_catalog_version=14/);
  assert.match(put, /--argjson version "\$CONTROL_VERSION"/);
  assert.match(put, /requests_per_window:60,window:"1h"/);
  assert.match(put, /\$MODEL_ALIAS/);
  assert.doesNotMatch(put, /<model-alias>|<team-id>/);
  const get = ratePolicyExample(
    { method: "GET", path: "/api/v1/admin/rate-policies/status" },
    "http://localhost:8080",
  );
  assert.match(get, /status_version=2/);
  const del = ratePolicyExample(
    { method: "DELETE", path: "/api/v1/admin/rate-policies/{id}" },
    "http://localhost:8080",
  );
  assert.match(del, /select\(\.source=="console"\)/);
  assert.match(del, /\$POLICY_PATH/);
});
test("observe-only policies: the draft, the payload and the would-limit status", () => {
  const observed = { ...model, mode: "observe" };
  const draft = rateDraft(observed);
  assert.equal(draft.mode, "observe");
  assert.equal(rateDraft(model).mode, "enforce");
  const definition = rateDefinition(trustedParameterCatalog(14));
  assert.ok(validRateDraft(draft, definition));
  assert.equal(ratePayload(draft, false).mode, "observe");
  // An enforced policy keeps the payload of before.
  assert.ok(!Object.hasOwn(ratePayload(rateDraft(model), false), "mode"));
  // Observe applies to request counts, not to a concurrency cap.
  const legacyObserved = rateDraft({ ...legacy, mode: "observe" });
  assert.equal(validRateDraft(legacyObserved, definition), false);
  legacyObserved.max_concurrent = 0;
  assert.ok(validRateDraft(legacyObserved, definition));
  const c = config();
  c.rate_policies = [observed, keyModel, legacy];
  const raw = status();
  Object.assign(raw.items[0], {
    used: 64,
    remaining: 0,
    mode: "observe",
    would_limit: 4,
    would_limit_15m: 4,
  });
  const result = readRateStatus(raw, c);
  assert.equal(result.items.get("model-hour").wouldLimit, 4);
  assert.equal(result.items.get("model-hour").wouldLimit15m, 4);
  assert.equal(result.items.get("key-day").wouldLimit, undefined);
  for (const mutate of [
    (s) => delete s.items[0].mode,
    (s) => (s.items[0].would_limit = 3),
    (s) => (s.items[0].would_limit_15m = 2),
    (s) => (s.items[1].would_limit = 0),
  ]) {
    const bad = structuredClone(raw);
    mutate(bad);
    assert.equal(readRateStatus(bad, c), null);
  }
});
test("a tenant policy carries the organization's concurrency ceiling; an end-user policy never does", () => {
  const definition = rateDefinition(trustedParameterCatalog(14));
  const tenant = rateDraft({
    id: "acme-ceiling",
    subject: "tenant",
    subject_id: "acme",
    rpm: 0,
    max_concurrent: 200,
    disabled: false,
  });
  assert.ok(validRateDraft(tenant, definition));
  assert.deepEqual(ratePayload(tenant, false), {
    id: "acme-ceiling",
    subject: "tenant",
    subject_id: "acme",
    rpm: 0,
    max_concurrent: 200,
    disabled: false,
  });
  assert.equal(
    validRateDraft({ ...tenant, subject: "end_user" }, definition),
    false,
  );
});
