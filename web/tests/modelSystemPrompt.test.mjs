import test from "node:test";
import assert from "node:assert/strict";
import { trustedParameterCatalog } from "../src/parameterCatalog.ts";
import {
  systemPromptDefinition,
  systemPromptError,
  equalSystemPrompt,
  systemPromptAccess,
  modelPolicySource,
  configuredModelPolicy,
} from "../src/modelSystemPrompt.ts";
import { targetWhenDefinition } from "../src/targetWhen.ts";
import { moneySubjectDefinition } from "../src/QuotaScopes.ts";
import { readProviderPoolDefinition } from "../src/providerCredentials.ts";
import { rateDefinition } from "../src/ratePolicyState.ts";
const d = () => systemPromptDefinition(trustedParameterCatalog(20)),
  p = { prompt_id: "policy.static", owner_team: "team_platform", revision: 1 };
test("V20 append preserves V19 and existing typed editors", () => {
  assert.equal(trustedParameterCatalog(19).parameters.length, 107);
  assert.equal(trustedParameterCatalog(20).parameters.length, 108);
  assert.equal(systemPromptDefinition(trustedParameterCatalog(19)), null);
  for (const read of [
    targetWhenDefinition,
    moneySubjectDefinition,
    readProviderPoolDefinition,
    rateDefinition,
  ])
    assert.ok(read(trustedParameterCatalog(20)));
  const bad = trustedParameterCatalog(20);
  bad.parameters.at(-1).owner = "any_team";
  assert.equal(systemPromptDefinition(bad), null);
});
test("reference parser is closed, exact-byte bounded and whole-ID anchored", () => {
  assert.equal(systemPromptError(p, d()), "");
  assert.equal(
    systemPromptError({ ...p, owner_team: "é".repeat(64) }, d()),
    "",
  );
  for (const v of [
    null,
    {},
    { ...p, prompt_id: "policy\n" },
    { ...p, prompt_id: "" },
    { ...p, owner_team: "é".repeat(65) },
    { ...p, owner_team: "bad\n" },
    { ...p, revision: 0 },
    { ...p, revision: 101 },
    { ...p, revision: "1" },
    { ...p, position: "" },
    { ...p, position: "append" },
    { ...p, content: "private" },
  ])
    assert.ok(systemPromptError(v, d()));
  assert.equal(equalSystemPrompt(p, { ...p, position: "replace" }, d()), true);
  assert.equal(equalSystemPrompt(p, { ...p, position: "prepend" }, d()), false);
  assert.equal(systemPromptAccess({ write: true }), true);
  assert.equal(systemPromptAccess({ write: true, extra: true }), false);
});
test("configured alias inheritance is preserved even when comparing a staged alias", () => {
  const models = [
    { id: "bound", system_prompt: p },
    { id: "free" },
    { id: "public", alias_of: "bound" },
  ];
  const before = modelPolicySource(models[2], models);
  assert.deepEqual(before.system_prompt, p);
  assert.equal(
    equalSystemPrompt(
      before.system_prompt,
      modelPolicySource({ ...models[2], alias_of: "free" }, models)
        .system_prompt,
      d(),
    ),
    false,
  );
  assert.equal(
    equalSystemPrompt(
      before.system_prompt,
      modelPolicySource({ id: "public", targets: [] }, models).system_prompt,
      d(),
    ),
    false,
  );
  assert.equal(
    equalSystemPrompt(
      before.system_prompt,
      modelPolicySource({ ...models[2], disabled: true }, models).system_prompt,
      d(),
    ),
    true,
  );
});

test("configured wildcard source is captured before an exact shadow is introduced", () => {
  const models = [
    { id: "prefix/*", system_prompt: p },
    { id: "prefix/narrow/*", system_prompt: { ...p, prompt_id: "narrow" } },
  ];
  assert.equal(
    configuredModelPolicy("prefix/name", models).system_prompt.prompt_id,
    p.prompt_id,
  );
  assert.equal(
    configuredModelPolicy("prefix/narrow/name", models).system_prompt.prompt_id,
    "narrow",
  );
  assert.equal(configuredModelPolicy("prefix/../name", models), undefined);
  assert.equal(
    configuredModelPolicy("prefix/name", [...models, { id: "prefix/name" }])
      .system_prompt,
    undefined,
  );
});
