import { fixtures } from "./fixtures.mjs";

// The shared fixtures grown to what a busy installation shows: many rows,
// and names, identifiers and addresses as long as operators really write.
export function busy() {
  const long =
    "for the checkout, fulfilment and reconciliation services of the Latin America region";
  const id = (prefix, i) =>
    `${prefix}_latam_checkout_fulfilment_${String(i).padStart(4, "0")}_0123456789abcdef0123456789abcdef`;
  const teams = Array.from({ length: 24 }, (_, i) => ({
    ...fixtures.teams[i % 2],
    id: id("team", i),
    name:
      i % 3
        ? `Platform engineering ${i}`
        : `Platform engineering and developer experience ${long} ${i}`,
  }));
  const keys = Array.from({ length: 60 }, (_, i) => ({
    ...fixtures.keys[i % 3],
    id: id("key", i),
    alias:
      i % 4 ? `Production assistant ${i}` : `Production assistant ${long} ${i}`,
    principal:
      i % 5
        ? `checkout-service-${i}`
        : `svc-latam-checkout-fulfilment-orchestrator-with-a-long-unbroken-name-${i}`,
    team: teams[i % teams.length].id,
    scopes: [
      "route:models",
      "route:chat",
      "route:embeddings",
      "route:responses",
      "route:images",
      "route:audio",
    ],
    allowed_models: [
      "chat-default",
      "gpt-model-with-a-very-long-versioned-upstream-identifier-0123456789",
      "research-embedding",
    ],
  }));
  const users = Array.from({ length: 40 }, (_, i) => ({
    ...fixtures.users[i % 3],
    id: id("usr", i),
    name:
      i % 4
        ? `Operator ${i}`
        : `Maria Fernanda de Albuquerque Cavalcanti e Vasconcelos Sobrinho ${i}`,
    team_ids: teams.slice(0, (i % 6) + 1).map((team) => team.id),
  }));
  // A page of the request log and of the audit holds at most fifty rows.
  const events = Array.from({ length: 50 }, (_, i) => ({
    ...fixtures.event,
    request_id: id("request", i),
    principal: keys[i % keys.length].principal,
    key_id: keys[i % keys.length].id,
    team: teams[i % teams.length].id,
    model:
      i % 3
        ? "chat-default"
        : "gpt-model-with-a-very-long-versioned-upstream-identifier-0123456789",
    provider: i % 2 ? "openai" : "a-provider-connection-with-a-long-name",
    status: [200, 200, 429, 500, 499][i % 5],
    duration_ms: 185 + i * 317,
    input_tokens: 120 + i * 100_003,
    output_tokens: 40 + i * 9_973,
  }));
  const breakdown = (name, i) => ({
    name,
    requests: 40 + i * 1_000_003,
    errors: 2 + i * 1009,
    input_tokens: 4800 + i * 100_000_007,
    output_tokens: 1600 + i * 10_000_019,
  });
  const many = (list) => list.slice(0, 20).map((name, i) => breakdown(name, i));
  const models = Array.from({ length: 30 }, (_, i) => ({
    ...fixtures.config.models[i % 3],
    id:
      i % 4
        ? `chat-default-${i}`
        : `chat-alias-with-a-very-long-descriptive-name-for-the-latam-region-${i}`,
    targets: [
      ...fixtures.config.models[0].targets,
      {
        provider: "a-provider-connection-with-a-long-name",
        model: `publisher/a-model-identifier-with-a-long-versioned-suffix-2026-10-${i}`,
      },
    ],
  }));
  const providers = Array.from({ length: 20 }, (_, i) => ({
    ...fixtures.config.providers[i % 2],
    id: i % 3 ? `provider-${i}` : `a-provider-connection-with-a-long-name-${i}`,
    base_url: `https://inference-${i}.a-long-subdomain.example.test/v1/deployments/production/region/southamerica-east1/openai`,
  }));
  const config = {
    ...structuredClone(fixtures.config),
    keys,
    models,
    providers,
    mcp_servers: Array.from({ length: 20 }, (_, i) => ({
      ...fixtures.config.mcp_servers[i % 2],
      id: `knowledge-${i}`,
      name: i % 3 ? `Knowledge base ${i}` : `Knowledge base ${long} ${i}`,
      url: `https://mcp-${i}.example.test/a/long/path/to/the/knowledge-base/endpoint/of/the/latam/region`,
      scopes: teams.slice(0, (i % 4) + 1).map((team) => `team:${team.id}`),
    })),
    rate_policies: Array.from({ length: 30 }, (_, i) => ({
      ...fixtures.config.rate_policies[i % 2],
      id:
        i % 3
          ? `platform-rpm-${i}`
          : `a-rate-policy-with-a-long-name-${long.replaceAll(" ", "-")}-${i}`,
      subject_id: i % 2 ? keys[i].id : teams[i % teams.length].id,
      rpm: 120 + i * 100_000,
    })),
    price_book: Array.from({ length: 30 }, (_, i) => ({
      ...fixtures.config.price_book[0],
      provider_id: providers[i % providers.length].id,
      model_id: `publisher/a-model-identifier-with-a-long-versioned-suffix-2026-10-${i}`,
    })),
  };
  return {
    ...fixtures,
    config,
    teams,
    keys,
    users,
    events,
    report: {
      ...fixtures.report,
      summary: {
        ...fixtures.report.summary,
        requests: 1_234_567_890,
        success: 1_234_000_000,
        errors: 567_890,
        input_tokens: 987_654_321_012,
        output_tokens: 123_456_789_012,
      },
      timeline: Array.from({ length: 48 }, (_, i) => ({
        time: new Date(Date.UTC(2026, 9, 22, 15 + i)).toISOString(),
        requests: 40 + ((i * 7919) % 5000),
        errors: (i * 31) % 90,
      })),
      by_model: many(models.map((model) => model.id)),
      by_provider: many(providers.map((provider) => provider.id)),
      by_principal: many(keys.map((key) => key.principal)),
      by_team: many(teams.map((team) => team.id)),
      by_key: many(keys.map((key) => key.id)),
      recent: events.slice(0, 20),
    },
    audit: {
      ...fixtures.audit,
      items: Array.from({ length: 50 }, (_, i) => ({
        ...fixtures.audit.items[0],
        action: i % 3 ? "model.update" : "provider.credential.rotation.confirm",
        target_id:
          i % 2 ? models[i % models.length].id : keys[i % keys.length].id,
        actor: users[i % users.length].id,
        request_id: id("request", i),
      })),
    },
    workloads: {
      ...fixtures.workloads,
      total: 50,
      items: Array.from({ length: 50 }, (_, i) => ({
        ...fixtures.workloads.items[i % 2],
        id: id("wl", i),
        team: teams[i % teams.length].id,
        name: i % 3 ? `Invoice agent ${i}` : `Invoice agent ${long} ${i}`,
        description:
          i % 2
            ? "Nightly reconciliation"
            : `Nightly reconciliation of every invoice issued ${long}, with the retries and the report sent to finance`,
      })),
    },
  };
}
