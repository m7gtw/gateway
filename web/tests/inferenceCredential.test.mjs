import { test } from "node:test";
import assert from "node:assert/strict";
import { validInferenceCredential } from "../src/inferenceCredential.ts";

test("browser credential bounds support compact access JWTs without relaxing opaque keys or CRLF", () => {
  assert.equal(validInferenceCredential("x".repeat(512)), true);
  assert.equal(validInferenceCredential("x".repeat(513)), false);
  assert.equal(validInferenceCredential("x".repeat(16000) + ".y.z"), true);
  assert.equal(validInferenceCredential("x".repeat(16384) + ".y.z"), false);
  assert.equal(
    validInferenceCredential("a.b.credential\r\nInjected: true"),
    false,
  );
  assert.equal(validInferenceCredential("a.b.c"), false);
});
