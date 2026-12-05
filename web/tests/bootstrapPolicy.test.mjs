import test from "node:test";
import assert from "node:assert/strict";
import { bootstrapEnum, providerAuthPolicy } from "../src/bootstrapPolicy.ts";
import {
  trustedParameterCatalog,
  matchingParameterCatalog,
} from "../src/parameterCatalog.ts";
test("V9 preserves every released prefix and owns the closed contextual schema", () => {
  assert.equal(trustedParameterCatalog(9).parameters.length, 86);
  for (const v of [1, 2, 3, 4, 5, 6, 7, 8, 9])
    assert.equal(matchingParameterCatalog(trustedParameterCatalog(v)), true);
  assert.equal(bootstrapEnum("providers[].protocol").default, null);
  assert.equal(bootstrapEnum("providers[].protocol").presence, "required");
  assert.equal(bootstrapEnum("providers[].protocol").values.length, 21);
  assert.deepEqual(bootstrapEnum("storage.database.tls.mode").values, [
    "dsn",
    "verify_full",
    "disable",
  ]);
  assert.equal(bootstrapEnum("storage.database.tls.mode").default, "dsn");
  assert.deepEqual(bootstrapEnum("providers[].http_version").values, [
    "auto",
    "http1",
    "http2",
  ]);
  const a = providerAuthPolicy();
  assert.equal(a.default, "bearer");
  assert.deepEqual(
    a.contexts.map((c) => c.type),
    [
      "bearer",
      "header",
      "none",
      "azure_entra",
      "gcp_adc",
      "aws_sigv4",
      "oci_api_key",
      "ibm_iam",
      "oauth_client_credentials",
      "client_subscription",
    ],
  );
  assert.deepEqual(a.contexts[5].credentials, [
    "",
    "auto",
    "env",
    "web_identity",
    "container",
    "instance",
    "process",
    "cli",
  ]);
  assert.deepEqual(a.contexts[5].service_overrides, {
    polly: "polly",
    sagemaker: "sagemaker",
  });
  assert.equal(a.contexts[5].default_service, "bedrock");
  assert.equal(a.contexts[0].static_secret, true);
  assert.equal(a.contexts[2].static_secret, false);
  assert.throws(() => a.contexts[5].credentials.push("invented"));
  assert.throws(() => {
    a.contexts[5].service_overrides.sagemaker = "invented";
  });
  assert.throws(() =>
    bootstrapEnum("storage.database.tls.mode").values.push("insecure"),
  );
  const copy = trustedParameterCatalog(9);
  copy.parameters[84].contexts[0].protocols[0] = "invented";
  assert.equal(a.contexts[0].protocols[0], "openai");
  for (const mutate of [
    (c) => (c.parameters[83].default = "openai"),
    (c) =>
      (c.parameters[84].contexts[5].service_overrides.sagemaker = "bedrock"),
    (c) => delete c.parameters[84].contexts[0],
    (c) => delete c.parameters[84].contexts[5].credentials[0],
    (c) => c.parameters[84].contexts[0].options.push("scope"),
    (c) => (c.parameters[84].contexts[0].private = "canary"),
    (c) => (c.parameters[84].contexts[0].service_overrides.bad = "bad"),
    (c) => c.parameters[82].values.push("require"),
  ]) {
    const x = trustedParameterCatalog(9);
    mutate(x);
    assert.equal(matchingParameterCatalog(x), false);
  }
});
