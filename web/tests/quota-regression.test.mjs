import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, writeFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { spawnSync } from "node:child_process";
import { endpoints } from "../src/endpointCatalog.ts";
import { endpointState } from "../src/endpointReference.ts";
import { quotaExampleFor } from "../src/quotaExamples.ts";
import {
  quotaAmount,
  quotaCount,
  parseQuotaRates,
  quotaSettingsError,
} from "../src/QuotaHelpers.ts";
const quotaEndpoints = endpoints.filter((e) =>
  /^\/api\/v1\/admin\/quota-(policies|rates)(\/|$)/.test(e.path),
);
const fingerprint = "a".repeat(64);

test("independent quota examples execute complete session, snapshot, CSRF and mutation envelopes without a network", () => {
  const dir = mkdtempSync(join(tmpdir(), "gateway-quota-curl-review-"));
  try {
    const log = join(dir, "calls.jsonl");
    // This executable replaces curl only. jq and the generated shell run normally.
    writeFileSync(
      join(dir, "curl"),
      `#!/usr/bin/env python3\nimport os,sys,json\na=sys.argv[1:]\nu=a[-1]\nb=sys.stdin.read() if '@-' in a else ''\nwith open(os.environ['QUOTA_REVIEW_LOG'],'a') as f: f.write(json.dumps({'url':u,'args':a,'body':json.loads(b) if b else None})+'\\n')\nif u.endswith('/login'): print(json.dumps({'csrf_token':'synthetic-review-csrf'}))\nelif u.endswith('/quota-policies'): print(json.dumps({'version':17,'base_fingerprint':'${fingerprint}','policies':[{'id':'review_policy','source':'console'}]}))\nelse: print('{}')\n`,
      { mode: 0o700 },
    );
    const policy = {
      id: "review_policy",
      subject: "team",
      subject_id: "team_synthetic",
      tpm: 1234,
      budget_usd: "0.000001",
      budget_period: "day",
    };
    const rates = [
      {
        provider_id: "synthetic",
        connection: "c".repeat(64),
        model: "exact-model",
        input_usd_per_million: "0.000001",
        output_usd_per_million: "2.000001",
        revision: "review-r1",
      },
    ];
    writeFileSync(join(dir, "policy.json"), JSON.stringify(policy));
    writeFileSync(join(dir, "rates.json"), JSON.stringify(rates));
    for (const endpoint of quotaEndpoints) {
      writeFileSync(log, "");
      const example = quotaExampleFor(endpoint, "https://gateway.example");
      const result = spawnSync("sh", ["-s"], {
        input: example,
        encoding: "utf8",
        env: {
          ...process.env,
          PATH: `${dir}:${process.env.PATH}`,
          QUOTA_REVIEW_LOG: log,
          GATEWAY_ADMIN_TOKEN: "synthetic-review-token",
          QUOTA_POLICY_FILE: join(dir, "policy.json"),
          QUOTA_RATES_FILE: join(dir, "rates.json"),
          QUOTA_POLICY_ID: "review_policy",
          CONFIRM_QUOTA_BASE_FINGERPRINT: fingerprint,
        },
      });
      assert.equal(
        result.status,
        0,
        `${endpoint.method} ${endpoint.path}: ${result.stderr}`,
      );
      const calls = readFileSync(log, "utf8")
        .trim()
        .split("\n")
        .map(JSON.parse);
      assert.equal(calls[0].body.token, "synthetic-review-token");
      assert.equal(
        calls[1].url,
        "https://gateway.example/api/v1/admin/quota-policies",
      );
      assert.ok(calls.every((c) => !c.url.includes("synthetic-review-token")));
      if (endpoint.method === "GET") continue;
      const mutation = calls.at(-1);
      assert.equal(mutation.body.version, 17);
      assert.equal(mutation.body.base_fingerprint, fingerprint);
      assert.ok(mutation.args.includes("X-CSRF-Token: synthetic-review-csrf"));
      assert.equal(
        mutation.args[mutation.args.indexOf("-X") + 1],
        endpoint.method,
      );
      if (endpoint.method === "PUT" && endpoint.path.endsWith("/{id}"))
        assert.deepEqual(mutation.body.policy, policy);
      if (endpoint.method === "PUT" && endpoint.path.endsWith("quota-rates"))
        assert.deepEqual(mutation.body.rates, rates);
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("independent quota examples require explicit matching base approval and shell-quote hostile origins", () => {
  const endpoint = quotaEndpoints.find((e) => e.path.endsWith("adopt-base"));
  const example = quotaExampleFor(
    endpoint,
    "https://gateway.example/';touch /tmp/forbidden-review-command;'",
  );
  assert.equal(spawnSync("sh", ["-n"], { input: example }).status, 0);
  assert.match(example, /CONFIRM_QUOTA_BASE_FINGERPRINT/);
  assert.match(
    example,
    /\[ "\$CONFIRM_QUOTA_BASE_FINGERPRINT" = "\$BASE_FINGERPRINT" \]/,
  );
  assert.doesNotMatch(example, /Bearer (sk-|synthetic-review-token)/);
});

test("independent quota amounts preserve twelve decimals and do not coerce missing/negative/invalid usage to zero", () => {
  assert.equal(quotaAmount("0.000000000001"), "US$0.000000000001");
  assert.equal(quotaAmount("0"), "US$0");
  for (const value of [
    undefined,
    null,
    0,
    -1,
    "-1",
    "NaN",
    "1e3",
    "0.0000000000001",
  ])
    assert.equal(quotaAmount(value), "Unavailable");
  for (const value of [
    undefined,
    null,
    -1,
    NaN,
    Infinity,
    1.1,
    Number.MAX_SAFE_INTEGER + 1,
  ])
    assert.equal(quotaCount(value), "Unavailable");
  assert.equal(quotaCount(0), "0");
  assert.throws(() =>
    parseQuotaRates(
      '[{"provider_id":"review","connection":"' +
        fingerprint +
        '","model":"exact","revision":"review-r1","input_usd_per_million":0.1,"output_usd_per_million":"1"}]',
    ),
  );
});

test("independent quota API access obeys roles even if a projected permission is stale", () => {
  for (const role of [
    "admin",
    "operator",
    "viewer",
    "user",
    "team_admin",
    "team_viewer",
  ]) {
    for (const endpoint of quotaEndpoints) {
      const config = {
        features: {
          budget_limits: true,
          tpm_limits: true,
          quota_management: true,
          // The per-child status endpoint also needs its own flag.
          hierarchical_quotas: true,
        },
        permissions: ["quotas:read", "quotas:manage"],
        admin_role: role,
      };
      assert.equal(
        endpointState(endpoint, config),
        ["admin", "operator", "viewer"].includes(role) &&
          (endpoint.method === "GET" || role === "admin")
          ? "Available"
          : "Unavailable for role",
      );
    }
  }
});

test("quota settings preserve raw default selectors, alert zeros and fixed maxima", () => {
  for (const [key, max] of [
    ["max_input_tokens", 100000000],
    ["max_items", 100000],
    ["max_tools", 4096],
    ["max_content_parts", 4096],
    ["overrun_alert_tolerance_percent", 1000],
    ["overrun_alert_dedupe_seconds", 86400],
  ]) {
    for (const value of [-1, 0, 1, max, max + 1, 0.5, NaN, Infinity]) {
      assert.equal(
        quotaSettingsError({ [key]: value }) === "",
        Number.isSafeInteger(value) && value >= 0 && value <= max,
        `${key}:${value}`,
      );
    }
  }
});
