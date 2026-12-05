import { test } from "node:test";
import assert from "node:assert/strict";
import {
  accountCatalogProvider,
  accountCatalogProviders,
  catalogAliasDraft,
  catalogProvider,
} from "../src/catalogRouting.ts";

test("catalog onboarding requires the configured endpoint to match the selected source", () => {
  const providers = [
    {
      id: "openrouter",
      protocol: "openai",
      base_url: "https://example.com/api/v1",
    },
    {
      id: "router-prod",
      protocol: "openai",
      base_url: "https://openrouter.ai/api/v1/",
    },
    {
      id: "deepinfra",
      protocol: "anthropic",
      base_url: "https://api.deepinfra.com/v1/openai",
    },
    {
      id: "deepinfra-prod",
      protocol: "openai",
      base_url: "https://api.deepinfra.com/v1/openai",
    },
  ];
  assert.equal(catalogProvider("openrouter", providers)?.id, "router-prod");
  assert.equal(catalogProvider("deepinfra", providers)?.id, "deepinfra-prod");
  assert.equal(catalogProvider("cost_map", providers), undefined);
  assert.equal(
    catalogProvider("openrouter", [
      {
        id: "spoof",
        protocol: "openai",
        base_url: "https://openrouter.ai.evil.test/api/v1",
      },
      {
        id: "query",
        protocol: "openai",
        base_url: "https://openrouter.ai/api/v1?redirect=1",
      },
    ]),
    undefined,
  );
});

test("catalog selection preserves the upstream ID but stages a disabled alias", () => {
  const draft = catalogAliasDraft(
    "meta-llama/Llama-4-Scout-17B-16E-Instruct",
    "router-prod",
  );
  assert.deepEqual(draft.targets, [
    {
      provider: "router-prod",
      model: "meta-llama/Llama-4-Scout-17B-16E-Instruct",
    },
  ]);
  assert.equal(draft.id, "");
  assert.equal(draft.disabled, true);
});

test("account discovery matches official API base without enabling alias preparation", () => {
  const providers = [
    {
      id: "spoof",
      protocol: "openai",
      base_url: "https://api.x.ai.evil.test/v1",
    },
    { id: "xai", protocol: "openai", base_url: "https://api.x.ai/v1/" },
    {
      id: "groq",
      protocol: "openai",
      base_url: "https://api.groq.com/openai/v1",
    },
    { id: "openai", protocol: "openai", base_url: "https://api.openai.com/v1" },
    {
      id: "wrong-protocol",
      protocol: "openai",
      base_url: "https://api.anthropic.com/v1",
    },
    {
      id: "anthropic",
      protocol: "anthropic",
      base_url: "https://api.anthropic.com/v1",
    },
    {
      id: "gemini",
      protocol: "gemini",
      base_url: "https://generativelanguage.googleapis.com/v1beta",
    },
  ];
  assert.equal(accountCatalogProvider("xai", providers)?.id, "xai");
  assert.equal(accountCatalogProvider("groq", providers)?.id, "groq");
  assert.equal(accountCatalogProvider("openai", providers)?.id, "openai");
  assert.deepEqual(
    accountCatalogProviders("openai", providers).map((p) => p.id),
    ["openai"],
  );
  assert.deepEqual(accountCatalogProviders("unknown", providers), []);
  assert.deepEqual(
    accountCatalogProviders("openai", [
      {
        id: "empty",
        protocol: "openai",
        base_url: "https://api.openai.com/v1",
        credential_configured: false,
      },
      {
        id: "ready",
        protocol: "openai",
        base_url: "https://api.openai.com/v1",
        credential_configured: true,
      },
    ]).map((p) => p.id),
    ["ready"],
  );
  assert.equal(accountCatalogProvider("anthropic", providers)?.id, "anthropic");
  assert.equal(accountCatalogProvider("gemini", providers)?.id, "gemini");
  assert.equal(catalogProvider("xai", providers), undefined);
});
