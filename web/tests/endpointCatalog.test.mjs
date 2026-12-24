import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { spawnSync } from "node:child_process";
import { fixtures } from "./browser/fixtures.mjs";
import { trustedParameterCatalog } from "../src/parameterCatalog.ts";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor, endpointState } from "../src/endpointReference.ts";
import {
  keyRouteCatalogFrom,
  keyRouteScopes as scopesFromRoutes,
} from "../src/keyRouteScopes.ts";

const inferenceFlags = fixtures.config.inference_capability_flags;
const keyRoutes = keyRouteCatalogFrom(endpoints);
const keyRouteScopes = (config) => scopesFromRoutes(config, keyRoutes);

test("endpoint explorer covers every OpenAPI operation", () => {
  const yaml = readFileSync(
    new URL("../../api/openapi.yaml", import.meta.url),
    "utf8",
  );
  const declared = new Set();
  let path = "";
  for (const line of yaml.split("\n")) {
    const p = /^  (\/.+):$/.exec(line);
    if (p) path = p[1];
    const method = /^    (get|head|post|put|patch|delete):$/.exec(line);
    if (method) declared.add(`${method[1].toUpperCase()} ${path}`);
  }
  assert.deepEqual(
    endpoints.map((e) => `${e.method} ${e.path}`).sort(),
    [...declared].sort(),
  );
});

test("key ownership example sends the current managed key timestamp", () => {
  const endpoint = endpoints.find(
    (e) =>
      e.method === "PATCH" && e.path === "/api/v1/admin/keys/{id}/ownership",
  );
  const example = exampleFor(
    endpoint,
    { version: 99, models: [], features: { identity_management: true } },
    "http://localhost:8080",
  );
  assert.match(
    example,
    /KEY_UPDATED_AT=.*\/api\/v1\/admin\/keys.*\.updated_at/,
  );
  assert.match(example, /updated_at:\$stamp\[0\]/);
  assert.match(example, /-X PATCH .*\/keys\/\$KEY_ID\/ownership/);
  assert.doesNotMatch(example, /CONTROL_VERSION/);
});

test("event webhook examples use endpoint versions rather than the control version", () => {
  const path = "/api/v1/admin/event-webhooks/{id}";
  for (const [method, route] of [
    ["DELETE", path],
    ["POST", path + "/rotate"],
  ]) {
    const endpoint = endpoints.find(
      (e) => e.method === method && e.path === route,
    );
    const example = exampleFor(
      endpoint,
      { version: 99, models: [], features: { event_webhooks: true } },
      "http://localhost:8080",
    );
    assert.match(
      example,
      /VERSION=.*\/event-webhooks\/\$WEBHOOK_ID.*jq -er \.version/,
    );
    assert.match(example, /--argjson version "\$VERSION"/);
    assert.doesNotMatch(example, /CONTROL_VERSION/);
  }
});

test("console user update example uses the user's own optimistic version", () => {
  const endpoint = endpoints.find(
    (e) => e.method === "PUT" && e.path === "/api/v1/admin/users/{id}",
  );
  const example = exampleFor(
    endpoint,
    { version: 99, models: [], features: { console_users: true } },
    "http://localhost:8080",
  );
  assert.match(example, /USER_VERSION=\$\(/);
  assert.match(example, /--argjson version "\$USER_VERSION"/);
  assert.match(example, /\/api\/v1\/admin\/users\/\$USER_ID/);
  assert.doesNotMatch(example, /CONTROL_VERSION/);
});

test("team rename example uses the team's own optimistic version", () => {
  const endpoint = endpoints.find(
    (e) => e.method === "PUT" && e.path === "/api/v1/admin/teams/{id}",
  );
  const example = exampleFor(
    endpoint,
    { version: 99, models: [], features: { team_management: true } },
    "http://localhost:8080",
  );
  assert.match(example, /TEAM_VERSION=\$\(/);
  assert.match(example, /--argjson version "\$TEAM_VERSION"/);
  assert.match(example, /\/api\/v1\/admin\/teams\/\$TEAM_ID/);
  assert.doesNotMatch(example, /CONTROL_VERSION/);
});

test("team policy examples use the selected team, current version and explicit alias", () => {
  const config = {
    inference_capability_flags: inferenceFlags,
    version: 99,
    models: [{ id: "public", capabilities: ["chat"], targets: [] }],
    features: { team_policy_management: true },
  };
  for (const method of ["PUT", "DELETE"]) {
    const endpoint = endpoints.find(
      (e) =>
        e.method === method && e.path === "/api/v1/admin/teams/{id}/policy",
    );
    const example = exampleFor(endpoint, config, "http://localhost:8080");
    assert.match(example, /\/api\/v1\/admin\/teams\/\$TEAM_ID\/policy/);
    assert.match(example, /TEAM_VERSION=\$\(/);
    assert.match(example, /--argjson version "\$TEAM_VERSION"/);
    assert.doesNotMatch(example, /CONTROL_VERSION/);
    if (method === "PUT") {
      assert.match(example, /MODEL_ALIAS='public'/);
      assert.match(example, /allowed_models/);
    }
  }
});

test("Gemini examples preserve native body and select the URL model alias", () => {
  const config = {
    inference_capability_flags: inferenceFlags,
    models: [
      {
        id: "gemini-public",
        capabilities: ["generate_content"],
        targets: [{ provider: "gemini", model: "gemini-2.5-flash" }],
      },
    ],
    features: { gemini_generate_content: true },
  };
  const endpoint = endpoints.find(
    (e) => e.path === "/v1beta/models/{model}:streamGenerateContent",
  );
  assert.equal(endpointState(endpoint, config), "Available");
  const example = exampleFor(endpoint, config, "http://localhost:8080");
  assert.match(
    example,
    /\/v1beta\/models\/gemini-public:streamGenerateContent\?alt=sse/,
  );
  assert.match(example, /"contents"/);
  assert.doesNotMatch(example, /"model":"gemini-public"/);
  const unconfigured = exampleFor(
    endpoint,
    { models: [], features: {} },
    "http://localhost:8080",
  );
  assert.match(unconfigured, /\/models\/<model-alias>:streamGenerateContent/);
});

test("OpenAI Responses example uses native input and explicit storage policy", () => {
  const config = {
    inference_capability_flags: inferenceFlags,
    models: [
      {
        id: "responses-public",
        capabilities: ["responses"],
        targets: [{ provider: "openai", model: "gpt-test" }],
      },
    ],
    features: { openai_responses: true },
  };
  const endpoint = endpoints.find((e) => e.path === "/v1/responses");
  assert.equal(endpointState(endpoint, config), "Available");
  const example = exampleFor(endpoint, config, "http://localhost:8080");
  assert.match(example, /\/v1\/responses/);
  assert.match(example, /"model":"responses-public"/);
  assert.match(example, /"input":"Hello from the gateway"/);
  assert.match(example, /"store":false/);
  assert.ok(
    keyRouteScopes(config).some((entry) => entry.scope === "route:responses"),
  );
});

test("System One examples use named questions and require a configured capability", () => {
  const endpoint = endpoints.find((e) => e.path === "/v1/systemone");
  const config = {
    inference_capability_flags: inferenceFlags,
    models: [
      {
        id: "jev-public",
        capabilities: ["systemone"],
        targets: [{ provider: "typesafe", model: "jev" }],
      },
    ],
    features: { systemone_decisions: true },
  };
  assert.equal(endpointState(endpoint, config), "Available");
  const example = exampleFor(endpoint, config, "http://localhost:8080");
  assert.match(example, /\/v1\/systemone/);
  assert.match(example, /"model":"jev-public"/);
  assert.match(example, /"state":"Customer requests a refund today."/);
  assert.match(example, /"refund":\{"type":"noul"/);
  assert.ok(
    keyRouteScopes(config).some((entry) => entry.scope === "route:systemone"),
  );
  assert.notEqual(
    endpointState(endpoint, { models: [], features: {} }),
    "Available",
  );
});

test("key scope choices follow enabled inference routes without duplicate streams", () => {
  const scopes = keyRouteScopes({
    inference_capability_flags: inferenceFlags,
    features: {
      anthropic_messages: true,
      gemini_generate_content: true,
      chat_completions: true,
    },
  });
  assert.equal(
    scopes.filter((entry) => entry.scope === "route:generate_content").length,
    1,
  );
  assert.ok(scopes.some((entry) => entry.scope === "route:messages"));
  assert.ok(scopes.some((entry) => entry.scope === "route:chat"));
  assert.deepEqual(
    scopes.find((entry) => entry.scope === "route:generate_content")?.paths,
    [
      "/v1beta/models/{model}:generateContent",
      "/v1beta/models/{model}:streamGenerateContent",
    ],
  );
  const disabled = keyRouteScopes({
    inference_capability_flags: inferenceFlags,
    features: {},
  });
  assert.deepEqual(
    disabled.map((entry) => entry.scope),
    ["route:models"],
  );
  assert.ok(
    !disabled.some((entry) => entry.scope === "route:generate_content"),
  );
});

test("examples include credentials, request body, and multipart file", () => {
  const config = {
    inference_capability_flags: inferenceFlags,
    models: [
      { id: "chat-default", targets: [{ provider: "openai", model: "gpt" }] },
    ],
    features: { chat_completions: true, embeddings: true },
  };
  const chat = exampleFor(
    endpoints.find((e) => e.path === "/v1/chat/completions"),
    config,
    "http://localhost:8080",
  );
  assert.match(chat, /Authorization: Bearer \$GATEWAY_API_KEY/);
  assert.match(chat, /chat-default/);
  assert.match(chat, /messages/);
  const audio = exampleFor(
    endpoints.find((e) => e.path === "/v1/audio/transcriptions"),
    config,
    "http://localhost:8080",
  );
  assert.match(audio, /file=@audio.wav/);
  const admin = exampleFor(
    endpoints.find(
      (e) => e.path === "/api/v1/admin/keys" && e.method === "POST",
    ),
    config,
    "http://localhost:8080",
  );
  assert.match(admin, /CSRF_TOKEN=/);
  assert.match(admin, /GATEWAY_ADMIN_TOKEN/);
  assert.match(admin, /allowed_models/);
  assert.match(admin, /TEAM_ID:\?Set TEAM_ID to an active team ID/);
  assert.match(admin, /api\/v1\/admin\/teams/);
  assert.match(admin, /--arg team "\$TEAM_ID"/);
  assert.doesNotMatch(admin, /"team":"example-team"/);
  assert.equal(
    endpointState(
      endpoints.find((e) => e.path === "/v1/embeddings"),
      config,
    ),
    "No model configured",
  );
});

test("a staged inference example keeps the selected model literal in its JSON body", () => {
  const endpoint = endpoints.find((e) => e.path === "/v1/chat/completions");
  const model = "test-'\"{{version}}";
  const example = exampleFor(
    JSON.parse(JSON.stringify(endpoint)),
    { models: [{ id: model, targets: [] }], features: {} },
    "http://localhost:8080",
  );
  const argument = example.match(/^\s*--data-raw (.+)$/m)?.[1];
  assert.ok(argument);
  const result = spawnSync("bash", ["-c", `printf '%s' ${argument}`], {
    encoding: "utf8",
  });
  assert.equal(result.status, 0, result.stderr);
  assert.equal(JSON.parse(result.stdout).model, model);
});

test("provider curl uses current version and an environment credential", () => {
  const config = {
    inference_capability_flags: inferenceFlags,
    version: 17,
    models: [],
    features: { provider_management: true },
  };
  const example = exampleFor(
    endpoints.find(
      (e) => e.path === "/api/v1/admin/providers/{id}" && e.method === "PUT",
    ),
    config,
    "http://localhost:8080",
  );
  assert.match(example, /api\/v1\/admin\/providers\/deepinfra/);
  assert.match(example, /CONTROL_VERSION=\$\(curl/);
  assert.match(example, /\$PROVIDER_API_KEY/);
  assert.doesNotMatch(example, /<provider-api-key>/);
  assert.match(example, /printf '%s' "\$PROVIDER_API_KEY" \| jq -Rs/);
  assert.match(example, /--data-binary @-/);
  assert.match(example, /X-CSRF-Token/);
  assert.match(example, /CONTROL_VERSION=\$\(curl/);
});

test("generated curl examples parse as shell and reject missing credentials", () => {
  const config = { version: 8, models: [], features: {} };
  for (const endpoint of endpoints) {
    const example = exampleFor(endpoint, config, "http://localhost:8080");
    const parsed = spawnSync("bash", ["-n"], {
      input: example,
      encoding: "utf8",
    });
    assert.equal(
      parsed.status,
      0,
      `${endpoint.method} ${endpoint.path}: ${parsed.stderr}`,
    );
    if (endpoint.category === "Inference")
      assert.match(example, /GATEWAY_API_KEY:\?Set GATEWAY_API_KEY/);
  }
});

test("admin login sends token on stdin instead of a process argument", () => {
  const example = exampleFor(
    endpoints.find((e) => e.path === "/api/v1/admin/login"),
    { models: [], features: {} },
    "http://localhost:8080",
  );
  assert.match(example, /printf '%s' "\$GATEWAY_ADMIN_TOKEN" \| jq -Rs/);
  assert.match(example, /--data-binary @-/);
  assert.doesNotMatch(example, /--data-raw.*GATEWAY_ADMIN_TOKEN/);
});

test("disabled model does not make a route appear available", () => {
  const endpoint = endpoints.find((e) => e.path === "/v1/embeddings");
  assert.equal(
    endpointState(endpoint, {
      inference_capability_flags: inferenceFlags,
      features: { embeddings: true },
      models: [
        { id: "inactive", disabled: true, capabilities: ["embeddings"] },
      ],
    }),
    "No model configured",
  );
});

test("MCP management curl addresses the same server as its JSON body", () => {
  const example = exampleFor(
    endpoints.find(
      (e) => e.path === "/api/v1/admin/mcp/servers/{id}" && e.method === "PUT",
    ),
    { version: 23, models: [], features: { mcp_management: true } },
    "http://localhost:8080",
  );
  assert.match(example, /api\/v1\/admin\/mcp\/servers\/knowledge-base/);
  assert.match(example, /"id":"knowledge-base"/);
  assert.match(example, /"version":23/);
  assert.match(example, /"disabled":false/);
  assert.match(example, /X-CSRF-Token/);
});

test("inference flags received by the console match the backend capability registry", () => {
  const source = readFileSync(
    new URL("../../internal/config/inference.go", import.meta.url),
    "utf8",
  );
  const registry = Object.fromEntries(
    [...source.matchAll(/^\s*"([a-z_]+)":\s*"([a-z_]+)",$/gm)].map((match) => [
      match[1],
      match[2],
    ]),
  );
  assert.deepEqual(inferenceFlags, registry);
});

test("all inference families disappear from key scopes when flags are omitted or false", () => {
  for (const endpoint of endpoints.filter(
    (e) => e.category === "Inference" && e.capability,
  )) {
    const flag = inferenceFlags[endpoint.capability];
    assert.ok(flag, `missing mapping ${endpoint.capability}`);
    const enabled = {
      inference_capability_flags: inferenceFlags,
      features: { [flag]: true, [endpoint.feature || flag]: true },
      models: [{ id: "configured", capabilities: [endpoint.capability] }],
    };
    if (endpoint.capability === "passthrough") {
      enabled.infrastructure = {
        parameter_catalog: trustedParameterCatalog(22),
      };
      enabled.providers = [{ id: "configured-provider", protocol: "openai" }];
      enabled.models[0].targets = [
        { provider: "configured-provider", model: "reported-model" },
      ];
      enabled.models[0].passthrough = {
        method: endpoint.method,
        upstream_path: "/native/action",
        include_subpath: endpoint.path.endsWith("{suffix}"),
        usage_profile: "none",
        allowed_query_params: [],
      };
    }
    assert.equal(endpointState(endpoint, enabled), "Available");
    assert.ok(
      keyRouteScopes(enabled).some((entry) => entry.scope === endpoint.scope),
    );
    for (const features of [{}, { [flag]: false }]) {
      const disabled = { ...enabled, features };
      assert.equal(endpointState(endpoint, disabled), "Disabled by flag");
      assert.ok(
        !keyRouteScopes(disabled).some(
          (entry) => entry.scope === endpoint.scope,
        ),
      );
    }
  }
});

test("public evals scopes are grantable only with evals_public_api", () => {
  const scopes = (features) =>
    keyRouteScopes({ features, models: [] }).map((entry) => entry.scope);
  const on = scopes({ evals: true, evals_public_api: true });
  assert.ok(on.includes("evals:read") && on.includes("evals:write"));
  const read = keyRouteScopes({
    features: { evals: true, evals_public_api: true },
    models: [],
  }).find((entry) => entry.scope === "evals:read");
  assert.ok(read.paths.includes("/v1/datasets/{name}/items"));
  for (const features of [{ evals: true }, { evals_public_api: false }]) {
    const off = scopes(features);
    assert.ok(!off.includes("evals:read") && !off.includes("evals:write"));
  }
  for (const e of endpoints.filter((e) => e.feature === "evals_public_api"))
    assert.ok(e.scope === "evals:read" || e.scope === "evals:write", e.path);
});

test("missing capability mapping fails closed even if a flag happens to be true", () => {
  const endpoint = endpoints.find((e) => e.path === "/v1/chat/completions");
  const config = {
    features: { chat_completions: true },
    models: [{ id: "chat" }],
  };
  assert.equal(endpointState(endpoint, config), "Disabled by flag");
  assert.ok(
    !keyRouteScopes(config).some((entry) => entry.scope === "route:chat"),
  );
});

test("credential lifecycle and price history examples use their own version cursors", () => {
  const config = { version: 99, features: {}, models: [] };
  for (const endpoint of endpoints.filter(
    (e) => e.feature === "key_rotation",
  )) {
    const curl = exampleFor(endpoint, config, "http://localhost:8080");
    assert.ok(!curl.includes("{credential_id}"));
    assert.ok(curl.includes("$KEY_ID"));
    if (endpoint.method === "POST") {
      assert.ok(curl.includes("$KEY_CREDENTIAL_VERSION"));
      assert.ok(!curl.includes("CONTROL_VERSION="));
    }
  }
  const revision = endpoints.find((e) =>
    e.path.endsWith("/price-book/history/{version}"),
  );
  const curl = exampleFor(revision, config, "http://localhost:8080");
  assert.ok(curl.includes("$PRICE_REVISION"));
  assert.ok(!curl.includes("{version}"));
  const status = endpoints.find((e) => e.path.endsWith("/routing-status"));
  assert.equal(
    endpointState(status, { features: { weighted_routing: true } }),
    "Available",
  );
  assert.equal(
    endpointState(status, { features: { destination_limits: true } }),
    "Available",
  );
  assert.equal(endpointState(status, { features: {} }), "Disabled by flag");
});

test("MCP examples require explicit server, tool and local validated arguments without admin cookies", () => {
  for (const endpoint of endpoints.filter(
    (e) => e.feature === "mcp_execution",
  )) {
    const curl = exampleFor(
      endpoint,
      { models: [], features: { mcp_execution: true } },
      "http://localhost:8080",
    );
    assert.match(curl, /MCP_SERVER_ID:\?/);
    assert.match(curl, /\$GATEWAY_API_KEY/);
    assert.doesNotMatch(curl, /COOKIE_FILE/);
    if (endpoint.method === "POST") {
      assert.match(curl, /MCP_TOOL_NAME:\?/);
      assert.match(curl, /--slurpfile arguments "\$MCP_ARGUMENTS_FILE"/);
    }
  }
});

test("JWT bindings preserve subject version/trust and logout uses form assertion on stdin", () => {
  for (const endpoint of endpoints.filter(
    (e) => e.path === "/api/v1/admin/jwt-bindings" && e.method !== "GET",
  )) {
    const curl = exampleFor(
      endpoint,
      { version: 99, models: [], features: {} },
      "http://localhost:8080",
    );
    assert.match(curl, /--argjson version "\$JWT_BINDING_VERSION"/);
    assert.match(curl, /--arg fingerprint "\$JWT_TRUST_FINGERPRINT"/);
    assert.doesNotMatch(curl, /CONTROL_VERSION/);
  }
  const endpoint = endpoints.find((e) => e.urlEncoded),
    curl = exampleFor(
      endpoint,
      { models: [], features: {} },
      "http://localhost:8080",
    );
  assert.match(curl, /application\/x-www-form-urlencoded/);
  assert.match(curl, /printf '%s' "\$OIDC_LOGOUT_TOKEN"/);
  assert.match(curl, /--data-binary @-/);
  assert.doesNotMatch(curl, /COOKIE_FILE|X-CSRF|Authorization/);
});

test("identity inventory examples reflect action permissions independently of flags", () => {
  for (const [resource, permission] of [
    ["keys", "keys:read"],
    ["teams", "teams:read"],
    ["users", "users:manage"],
  ]) {
    const endpoint = endpoints.find(
      (entry) => entry.path === `/api/v1/admin/${resource}/page`,
    );
    assert.ok(endpoint);
    const config = {
      models: [],
      features: {
        identity_inventory: true,
        identity_management: true,
        team_management: true,
        console_users: true,
      },
      permissions: [],
    };
    assert.equal(endpointState(endpoint, config), "Unavailable for role");
    assert.equal(
      endpointState(endpoint, { ...config, permissions: [permission] }),
      "Available",
    );
    assert.equal(
      endpointState(endpoint, {
        ...config,
        features: {},
        permissions: [permission],
      }),
      "Disabled by flag",
    );
  }
});

test("SCIM examples use the provisioning token, never the console session", () => {
  const scim = endpoints.filter((e) => e.path.startsWith("/scim/"));
  // Users (7), Groups (6) and ResourceTypes.
  assert.equal(scim.length, 14);
  for (const endpoint of scim) {
    const curl = exampleFor(
      endpoint,
      { models: [], features: {} },
      "http://localhost:8080",
    );
    assert.match(curl, /GATEWAY_SCIM_TOKEN:\?/);
    assert.match(curl, /Authorization: Bearer \$GATEWAY_SCIM_TOKEN/);
    assert.doesNotMatch(curl, /COOKIE_FILE|X-CSRF|GATEWAY_ADMIN_TOKEN/);
  }
  const patch = exampleFor(
    scim.find((e) => e.method === "PATCH"),
    { models: [], features: {} },
    "http://localhost:8080",
  );
  assert.match(patch, /-X PATCH/);
  assert.match(
    patch,
    /"active",\s*"value":false|"path":"active","value":false/,
  );
});

test("stream timeout routes use the current global version and CSRF", () => {
  for (const method of ["GET", "PUT", "DELETE"]) {
    const endpoint = endpoints.find(
      (e) => e.path === "/api/v1/admin/stream-timeouts" && e.method === method,
    );
    assert.ok(endpoint);
    assert.equal(endpoint.feature, "stream_timeout_management");
    const curl = exampleFor(
      endpoint,
      {
        version: 99,
        models: [],
        features: { stream_timeouts: true, stream_timeout_management: true },
      },
      "http://localhost:8080",
    );
    if (method !== "GET") {
      assert.match(curl, /CONTROL_VERSION=/);
      assert.match(curl, /X-CSRF-Token/);
      assert.match(curl, /api\/v1\/admin\/config/);
    }
  }
});

test("logging operations show the new management flag and exact global role rights", () => {
  const operations = endpoints.filter(
    (e) => e.path === "/api/v1/admin/logging",
  );
  assert.deepEqual(
    operations.map((e) => e.method),
    ["GET", "PUT", "DELETE"],
  );
  for (const role of [
    "admin",
    "viewer",
    "operator",
    "team_admin",
    "team_viewer",
    "user",
  ]) {
    const permissions =
      role === "admin"
        ? ["logging:read", "logging:manage"]
        : role === "viewer"
          ? ["logging:read"]
          : [];
    const config = {
      features: { logging_management: true },
      admin_role: role,
      permissions,
      models: [],
    };
    for (const endpoint of operations) {
      assert.equal(
        endpointState(endpoint, config),
        role === "admin" || (role === "viewer" && endpoint.method === "GET")
          ? "Available"
          : "Unavailable for role",
      );
      assert.equal(
        endpointState(endpoint, {
          ...config,
          features: { logging_management: false },
        }),
        "Disabled by flag",
      );
      assert.equal(
        endpointState(endpoint, { ...config, permissions: [] }),
        "Unavailable for role",
      );
    }
  }
});

test("Realtime policy operations show the new management flag and exact global role rights", () => {
  const operations = endpoints.filter(
    (e) => e.path === "/api/v1/admin/realtime-policy",
  );
  assert.deepEqual(
    operations.map((e) => e.method),
    ["GET", "PUT", "DELETE"],
  );
  for (const role of [
    "admin",
    "viewer",
    "operator",
    "team_admin",
    "team_viewer",
    "user",
  ]) {
    const permissions =
      role === "admin"
        ? ["realtime:read", "realtime:manage"]
        : role === "viewer"
          ? ["realtime:read"]
          : [];
    const config = {
      features: { realtime_management: true },
      admin_role: role,
      permissions,
      models: [],
    };
    for (const endpoint of operations) {
      assert.equal(
        endpointState(endpoint, config),
        role === "admin" || (role === "viewer" && endpoint.method === "GET")
          ? "Available"
          : "Unavailable for role",
      );
      assert.equal(
        endpointState(endpoint, {
          ...config,
          features: { realtime_management: false },
        }),
        "Disabled by flag",
      );
      assert.equal(
        endpointState(endpoint, { ...config, permissions: [] }),
        "Unavailable for role",
      );
    }
  }
});

test("destination policy examples look up real operator templates and enforce independent rights", () => {
  const ops = endpoints.filter(
    (e) => e.path === "/api/v1/admin/log-destination-policy",
  );
  assert.deepEqual(
    ops.map((e) => e.method),
    ["GET", "PUT", "DELETE"],
  );
  const put = ops.find((e) => e.method === "PUT");
  const curl = exampleFor(
    put,
    { features: { log_destination_management: true }, models: [], version: 3 },
    "http://localhost:8080",
  );
  assert.match(curl, /TEMPLATE_ID=\$\(/);
  assert.match(curl, /\.templates\[0\]\.id/);
  assert.match(curl, /--arg template "\$TEMPLATE_ID"/);
  assert.match(curl, /CONTROL_VERSION=\$\(/);
  assert.doesNotMatch(curl, /api_key_env|auth_header_env|secret_key_env/);
  for (const role of [
    "admin",
    "viewer",
    "operator",
    "team_admin",
    "team_viewer",
    "user",
  ]) {
    const c = {
      features: { log_destination_management: true },
      models: [],
      admin_role: role,
      permissions:
        role === "admin"
          ? ["destinations:read", "destinations:manage"]
          : role === "viewer"
            ? ["destinations:read"]
            : [],
    };
    for (const op of ops) {
      assert.equal(
        endpointState(op, c),
        role === "admin" || (role === "viewer" && op.method === "GET")
          ? "Available"
          : "Unavailable for role",
      );
      assert.equal(
        endpointState(op, {
          ...c,
          features: { log_destination_management: false },
        }),
        "Disabled by flag",
      );
    }
  }
});

test("HTTP restart endpoints have bounded payloads and global role/flag parity", () => {
  const ops = endpoints.filter((e) => e.path === "/api/v1/admin/boot-settings");
  assert.deepEqual(
    ops.map((e) => e.method),
    ["GET", "PUT", "DELETE"],
  );
  const put = ops.find((e) => e.method === "PUT");
  assert.deepEqual(Object.keys(put.body.server), [
    "read_timeout",
    "read_header_timeout",
    "idle_timeout",
    "listen_backlog",
  ]);
  assert.equal(put.body.server.listen_backlog, 4096);
  for (const role of ["admin", "viewer", "operator", "team_admin", "user"]) {
    const c = {
      features: { boot_settings_management: true },
      models: [],
      admin_role: role,
      permissions:
        role === "admin"
          ? ["boot_settings:read", "boot_settings:manage"]
          : role === "viewer"
            ? ["boot_settings:read"]
            : [],
    };
    for (const op of ops) {
      assert.equal(
        endpointState(op, c),
        role === "admin" || (role === "viewer" && op.method === "GET")
          ? "Available"
          : "Unavailable for role",
      );
      assert.equal(
        endpointState(op, {
          ...c,
          features: { boot_settings_management: false },
        }),
        "Disabled by flag",
      );
    }
  }
  const curl = exampleFor(
    put,
    { features: { boot_settings_management: true }, models: [], version: 3 },
    "http://localhost:8080",
  );
  assert.match(curl, /CONTROL_VERSION=\$\(/);
  assert.match(curl, /read_header_timeout/);
});
