import assert from "node:assert/strict";
import test from "node:test";
import { readFileSync } from "node:fs";
import {
  providerProtocols,
  readProviderAuth,
  providerAuthPayload,
  resetAuthForProtocol,
  requiresFreshSecret,
} from "../src/providerAuth.ts";
const cases = [
  ["openai", { type: "bearer" }],
  ["openai", { type: "none" }],
  ["openai", { type: "header", header: "X-Key" }],
  [
    "openai",
    {
      type: "azure_entra",
      credential: "managed_identity",
      scope: "https://ai.azure.com/.default",
    },
  ],
  [
    "gemini",
    {
      type: "gcp_adc",
      credential: "auto",
      scope: "https://www.googleapis.com/auth/cloud-platform",
    },
  ],
  [
    "bedrock",
    {
      type: "aws_sigv4",
      credential: "cli",
      profile: "lab",
      service: "bedrock",
      region: "us-east-1",
    },
  ],
  [
    "sagemaker",
    { type: "aws_sigv4", credential: "auto", service: "sagemaker" },
  ],
  [
    "oci",
    {
      type: "oci_api_key",
      profile: "TENANT",
      region: "us-chicago-1",
      compartment:
        "ocid1.compartment.oc1..aaaaaaaabbbbbbbbccccccccddddddddeeeeeeee",
    },
  ],
];
test("all consumed auth fields roundtrip unchanged without mutating metadata", () => {
  for (const [protocol, auth] of cases) {
    const before = structuredClone(auth);
    assert.deepEqual(readProviderAuth(auth, protocol), auth);
    assert.deepEqual(providerAuthPayload(auth, protocol), auth);
    assert.deepEqual(auth, before);
  }
  assert.deepEqual(readProviderAuth(undefined, "openai"), { type: "bearer" });
  assert.deepEqual(readProviderAuth({ type: "", credential: "" }, "openai"), {
    type: "bearer",
  });
});
test("valid aliases, explicit scopes and omitted AWS region survive payload construction", () => {
  for (const credential of [
    "",
    "auto",
    "cli",
    "client_secret",
    "workload_identity",
    "managed_identity",
  ])
    assert.equal(
      providerAuthPayload({ type: "azure_entra", credential }, "openai")
        .credential,
      credential || undefined,
    );
  for (const credential of [
    "",
    "auto",
    "env",
    "web_identity",
    "container",
    "instance",
    "process",
    "cli",
  ])
    assert.equal(
      providerAuthPayload({ type: "aws_sigv4", credential }, "bedrock")
        .credential,
      credential || undefined,
    );
  for (const scope of [
    "https://cognitiveservices.azure.com/.default",
    "https://ai.azure.com/.default",
  ])
    assert.equal(
      providerAuthPayload({ type: "azure_entra", scope }, "openai").scope,
      scope,
    );
  assert.deepEqual(providerAuthPayload({ type: "aws_sigv4" }, "bedrock"), {
    type: "aws_sigv4",
  });
});
test("unknown, malformed and misplaced auth snapshots fail instead of losing fields", () => {
  for (const [protocol, auth] of [
    ["future", undefined],
    ["openai", null],
    ["openai", []],
    ["openai", { type: "future" }],
    ["openai", { type: "header", header: "api-key", credential: "auto" }],
    ["bedrock", { type: "aws_sigv4", scope: "ignored" }],
    ["openai", { type: "azure_entra", credential: {} }],
    ["openai", { type: "bearer", future: "PRIVATE" }],
    ["openai", { type: "header", header: "Host" }],
    ["sagemaker", { type: "bearer" }],
    ["oci", { type: "aws_sigv4" }],
    ["openai", { type: "azure_entra", scope: "PRIVATE" }],
    ["bedrock", { type: "aws_sigv4", service: "sagemaker" }],
  ])
    assert.throws(() => readProviderAuth(auth, protocol), /read-only/);
});
test("protocol changes reset inapplicable options and only original static credentials can be retained", () => {
  assert.deepEqual(resetAuthForProtocol("sagemaker", cases[5][1]), {
    type: "aws_sigv4",
  });
  assert.deepEqual(resetAuthForProtocol("oci", { type: "bearer" }), {
    type: "oci_api_key",
  });
  assert.deepEqual(
    resetAuthForProtocol("openai", { type: "oci_api_key", profile: "TENANT" }),
    { type: "bearer" },
  );
  assert.deepEqual(
    resetAuthForProtocol("cohere", { type: "azure_entra", credential: "cli" }),
    { type: "bearer" },
  );
  for (const oldType of ["bearer", "header"])
    for (const newType of ["bearer", "header"])
      assert.equal(requiresFreshSecret("saved", oldType, newType), false);
  for (const oldType of [
    "none",
    "azure_entra",
    "gcp_adc",
    "aws_sigv4",
    "oci_api_key",
  ])
    for (const newType of ["bearer", "header"])
      assert.equal(requiresFreshSecret("saved", oldType, newType), true);
  assert.equal(requiresFreshSecret("", "bearer", "bearer"), true);
  assert.equal(requiresFreshSecret("saved", "bearer", "none"), false);
});
test("protocol picker exactly matches the administrative OpenAPI protocol enum", () => {
  const spec = readFileSync(
    new URL("../../api/openapi.yaml", import.meta.url),
    "utf8",
  );
  const operation = spec.match(
    /^  \/api\/v1\/admin\/providers\/\{id\}:\n    put:\n((?: {6}.*\n)+)/m,
  );
  assert.ok(operation, "provider PUT operation must be declared");
  const reference = operation[1].match(
    /^      requestBody: \{\$ref: '#\/components\/requestBodies\/([\w.-]+)'\}$/m,
  );
  assert.ok(reference, "provider PUT must reference a request body component");
  const requestBodies = spec
    .split("\ncomponents:\n")[1]
    .split("\n  requestBodies:\n")[1]
    .split(/\n  \S/)[0];
  const body = requestBodies
    .split(/^ {4}(?=\S)/m)
    .find((entry) => entry.startsWith(`${reference[1]}:\n`));
  assert.ok(body, `request body ${reference[1]} must be declared`);
  const match = body.match(/protocol: \{type: string, enum: \[([^\]]+)\]/);
  assert.ok(match, "provider write protocol enum must be declared");
  assert.deepEqual(
    new Set(providerProtocols.map(([id]) => id)),
    new Set(match[1].split(",").map((x) => x.trim())),
  );
  assert.equal(providerProtocols.length, 22);
});

test("invalid edited values produce an actionable validation error without echoing metadata", () => {
  assert.throws(
    () =>
      providerAuthPayload({ type: "aws_sigv4", service: "PRIVATE" }, "bedrock"),
    (error) =>
      error.message ===
      "Authentication options are invalid for the selected type or protocol.",
  );
});

test("explicit bearer intent overrides a cloud preset and retains the static credential path", () => {
  const cloudPresetAuth = { type: "azure_entra" };
  const submitted = providerAuthPayload({ type: "bearer" }, "openai");
  // ApplyPreset inherits its cloud identity only when the auth object is absent.
  const effective = submitted ?? cloudPresetAuth;
  assert.equal(
    effective.type,
    "bearer",
    "an unchanged static connection must not inherit the preset cloud identity",
  );
});

import { trustedParameterCatalog } from "../src/parameterCatalog.ts";
import { bootstrapEnum } from "../src/bootstrapPolicy.ts";
test("V9 choices retain required protocol and intrinsic auth schema without trusting an injected matrix", () => {
  assert.deepEqual(
    [...providerProtocols.map(([id]) => id)].sort(),
    [...bootstrapEnum("providers[].protocol").values].sort(),
  );
  for (const v of [1, 8, 9])
    assert.deepEqual(
      readProviderAuth(
        { type: "header", header: "api-key" },
        "openai",
        trustedParameterCatalog(v),
      ),
      { type: "header", header: "api-key" },
    );
  const c = trustedParameterCatalog(9);
  c.parameters[84].contexts[0].options.push("scope");
  assert.throws(() => readProviderAuth({ type: "bearer" }, "openai", c));
  assert.throws(() => providerAuthPayload({ type: "bearer" }, "openai", c));
  assert.deepEqual(readProviderAuth({ type: "" }, "openai"), {
    type: "bearer",
  });
});
