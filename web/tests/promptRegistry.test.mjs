import { entityEnum } from "../src/entityConstraints.ts";
import { test } from "node:test";
import assert from "node:assert/strict";
import {
  promptGuard,
  promptPath,
  samePrompt,
  stringVariables,
  newPrompt,
  rawPromptObject,
  promptMutationBody,
  promptRenderBody,
} from "../src/promptRegistry.ts";
import { promptExampleFor } from "../src/promptExamples.ts";
test("prompt requests use resource version and current reviewed base, not a global config revision", () => {
  assert.deepEqual(promptGuard({ version: 9, base_fingerprint: "reviewed" }), {
    version: 9,
    expected_base_fingerprint: "reviewed",
  });
  assert.equal(promptPath("a/b"), "/prompts/a%2Fb");
  // A prompt is its team's: the team names which one, after any sub-route.
  assert.equal(promptPath("support", "acme"), "/prompts/support?team=acme");
  assert.equal(
    promptPath("support", "acme", "/versions/2"),
    "/prompts/support/versions/2?team=acme",
  );
  assert.equal(promptPath("support", "", "/labels"), "/prompts/support/labels");
  assert.ok(samePrompt({ id: "a", team: "x" }, { id: "a", team: "x" }));
  assert.ok(!samePrompt({ id: "a", team: "x" }, { id: "a", team: "y" }));
  assert.ok(!samePrompt(null, { id: "a", team: "x" }));
  const first = newPrompt(),
    second = newPrompt();
  first.messages[0].content = "changed";
  assert.equal(second.messages[0].content, "{{input}}");
});
test("preview variables are strings only; empty object is valid, null and nested values rejected", () => {
  assert.deepEqual(stringVariables('{"text":"{{literal}}","empty":""}'), {
    text: "{{literal}}",
    empty: "",
  });
  for (const invalid of [
    "null",
    "[]",
    '{"x":null}',
    '{"x":1}',
    '{"x":true}',
    '{"x":{}}',
    '{"x":[]}',
    "bad",
  ])
    assert.throws(() => stringVariables(invalid));
});
test("prompt curl mutations load the current per-prompt guard and render stays independent from inference", () => {
  const render = promptExampleFor(
    { path: "/api/v1/admin/prompts/{id}/render", method: "POST" },
    "http://localhost:8080",
  );
  assert.match(render, /expected_base_fingerprint/);
  assert.match(render, /PROMPT_VARIABLES_FILE/);
  assert.match(render, /X-CSRF-Token/);
  assert.doesNotMatch(
    render,
    /chat\/completions|Authorization: Bearer \$GATEWAY_API_KEY/,
  );
});

test("prompt creation preset is explicit and leaves required profile default null", () => {
  assert.equal(entityEnum("prompts[].schema_profile").default, null);
  assert.equal(newPrompt().schema_profile, "flat_strings_v1");
});

test("typed mutations and previews retain raw unsafe numeric lexemes for server refusal", () => {
  const raw =
    '{"type":"object","properties":{"n":{"type":"number","maximum":9007199254740993}},"additionalProperties":false}';
  const prompt = { ...newPrompt(), schema_profile: "json_schema_v1" };
  const body = promptMutationBody(prompt, { version: 1 }, raw);
  assert.match(body, /9007199254740993/);
  assert.equal(JSON.parse(body).prompt.variables, undefined);
  assert.equal(JSON.parse(body).prompt.schema_profile, "json_schema_v1");
  assert.match(
    promptRenderBody(
      { version: 1 },
      '{"n":0.10000000000000001}',
      "json_schema_v1",
    ),
    /0\.10000000000000001/,
  );
  assert.throws(() => promptRenderBody({}, '{"n":1}', "flat_strings_v1"));
});
test("typed JSON input has bounded structure and no array root", () => {
  for (const raw of [
    "null",
    "[]",
    "bad",
    JSON.stringify({ n: Array(65).fill(1) }),
    JSON.stringify({ n: "x".repeat(8193) }),
    JSON.stringify({ a: { b: { c: { d: { e: { f: 0 } } } } } }),
  ])
    assert.throws(() => rawPromptObject(raw));
  assert.equal(
    rawPromptObject('{"n":null,"b":false,"nested":[{"v":"λ"}]}'),
    '{"n":null,"b":false,"nested":[{"v":"λ"}]}',
  );
});

test("schema transport bounds do not count enum metadata as semantic schema nodes", () => {
  const schema = {
    type: "object",
    properties: Object.fromEntries(
      Array.from({ length: 64 }, (_, i) => [
        "v" + i,
        { type: "string", enum: ["a", "b", "c", "d", "e", "f"] },
      ]),
    ),
    additionalProperties: false,
  };
  assert.equal(
    rawPromptObject(JSON.stringify(schema), true),
    JSON.stringify(schema),
  );
  assert.doesNotThrow(() =>
    JSON.parse(promptRenderBody({}, '{"x":1}', "json_schema_v1")),
  );
});
