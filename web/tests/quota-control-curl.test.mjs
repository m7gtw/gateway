import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, writeFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { spawnSync } from "node:child_process";
import { endpoints, endpointState } from "../src/endpointCatalog.ts";
import { quotaControlExampleFor } from "../src/quotaControlExamples.ts";
import { quotaVideoExampleFor } from "../src/quotaVideoExamples.ts";
const controls = endpoints.filter((e) =>
  /^\/api\/v1\/admin\/quota-(accounts|attributions|alerts|finance)(\/|$)/.test(
    e.path,
  ),
);
const videos = endpoints.filter(
  (e) =>
    e.path.startsWith("/v1/video-jobs") || e.path === "/v1/videos/generations",
);
function harness(run) {
  const dir = mkdtempSync(join(tmpdir(), "quota-control-curl-")),
    log = join(dir, "calls.jsonl"),
    file = join(dir, "body.json");
  writeFileSync(file, '{"id":"synthetic","amount_usd":"0.000000000001"}');
  writeFileSync(
    join(dir, "curl"),
    `#!/usr/bin/env python3\nimport os,sys,json\na=sys.argv[1:];u=a[-1];b=sys.stdin.read() if '@-' in a else ''\nwith open(os.environ['REVIEW_CALLS'],'a') as f:f.write(json.dumps({'url':u,'args':a,'body':json.loads(b) if b else None})+'\\n')\nif u.endswith('/login'): print('{"csrf_token":"review-csrf"}')\nelif 'retention' in u:print(json.dumps({'version':17,'fingerprint':'${"f".repeat(64)}','retain_days':90,'limit':500}))\nelif u.endswith('/quota-accounts'):print(json.dumps({'items':[{'id':'account review','version':8}]}))\nelif u.endswith('/quota-attributions'):print(json.dumps({'items': [{'key_id':'key review','version':9}]*int(os.environ.get('REVIEW_DUPLICATE','1'))}))\nelif '/video-jobs/' in u:print('{"version":13}')\nelse:print('{"version":17}')\n`,
    { mode: 0o700 },
  );
  const env = {
    ...process.env,
    PATH: `${dir}:${process.env.PATH}`,
    REVIEW_CALLS: log,
    GATEWAY_ADMIN_TOKEN: "synthetic-token",
    GATEWAY_API_KEY: "synthetic-inference",
    QUOTA_MUTATION_FILE: file,
    QUOTA_RESOURCE_ID: "account review",
    GATEWAY_KEY_ID: "key review",
    QUOTA_RESERVATION_ID: "a".repeat(32),
    QUOTA_RETAIN_DAYS: "90",
    CONFIRM_LEDGER_FINGERPRINT: "f".repeat(64),
    GATEWAY_VIDEO_MODEL: "video-synthetic",
    VIDEO_IDEMPOTENCY_KEY: "synthetic-intent-1234",
    GATEWAY_VIDEO_JOB_ID: "job review",
  };
  const execute = (code, patch = {}) => {
    writeFileSync(log, "");
    const result = spawnSync("sh", ["-s"], {
      input: code,
      encoding: "utf8",
      env: { ...env, ...patch },
    });
    const calls = readFileSync(log, "utf8")
      .trim()
      .split("\n")
      .filter(Boolean)
      .map(JSON.parse);
    return { result, calls };
  };
  try {
    run({ execute, file });
  } finally {
    rmSync(dir, { force: true, recursive: true });
  }
}
test("control curl executes real jq versions, native envelopes, evidence and exact retention approval", () =>
  harness(({ execute }) => {
    for (const e of controls) {
      const code = quotaControlExampleFor(e, "https://gateway.example"),
        { result, calls } = execute(code);
      assert.equal(result.status, 0, `${e.method} ${e.path}: ${result.stderr}`);
      assert.equal(calls[0].body.token, "synthetic-token");
      const last = calls.at(-1);
      assert.ok(calls.every((c) => !c.url.includes("synthetic-token")));
      if (e.method !== "GET") {
        assert.ok(last.args.includes("X-CSRF-Token: review-csrf"));
        if (e.path.endsWith("/ack")) assert.deepEqual(last.body, {});
        else if (e.path.endsWith("/retention")) {
          assert.equal(last.body.preview.fingerprint, "f".repeat(64));
          assert.equal(last.body.confirmation, "ARCHIVE_TERMINAL_LEDGER");
        } else {
          assert.equal(
            last.body.version,
            e.path.includes("quota-finance")
              ? 17
              : e.method === "PUT"
                ? e.path.includes("accounts")
                  ? 8
                  : 9
                : 0,
          );
          if (/\/(imports|import-native)$/.test(e.path))
            assert.equal(last.body.statement.amount_usd, "0.000000000001");
        }
      }
      if (e.path.endsWith("/evidence"))
        assert.match(last.url, /reservation_id=a{32}$/);
      if (e.path.includes("{key_id}")) assert.match(last.url, /key%20review$/);
    }
  }));
test("curl rejects extra JSON documents and ambiguous attribution snapshots before mutation", () =>
  harness(({ execute, file }) => {
    const e = controls.find((e) => e.path.endsWith("/import-native"));
    writeFileSync(file, '{"id":"first"}\n{"id":"silently discarded"}');
    let r = execute(quotaControlExampleFor(e, "https://gateway.example"));
    assert.notEqual(r.result.status, 0);
    assert.equal(r.calls.filter((c) => c.args.includes("-X")).length, 0);
    writeFileSync(file, '{"id":"one"}');
    const a = controls.find(
      (e) => e.method === "PUT" && e.path.includes("attributions"),
    );
    r = execute(quotaControlExampleFor(a, "https://gateway.example"), {
      REVIEW_DUPLICATE: "2",
    });
    assert.notEqual(r.result.status, 0);
    assert.equal(r.calls.filter((c) => c.args.includes("-X")).length, 0);
  }));
test("video curl uses inference credentials and current job version without console cookie", () =>
  harness(({ execute }) => {
    for (const e of videos) {
      const { result, calls } = execute(
        quotaVideoExampleFor(e, "https://gateway.example"),
      );
      assert.equal(result.status, 0, result.stderr);
      assert.ok(
        calls.every(
          (c) =>
            c.args.includes("Authorization: Bearer synthetic-inference") &&
            !c.args.includes("-b"),
        ),
      );
      const last = calls.at(-1);
      if (e.path.includes("{id}") && e.method !== "GET")
        assert.equal(last.body.version, 13);
      if (e.path === "/v1/videos/generations") {
        assert.equal(last.body.duration, 5);
        assert.ok(last.args.includes("Idempotency-Key: synthetic-intent-1234"));
      }
    }
  }));
test("API access allows read-only archival preview and denies all team financial inventory", () => {
  for (const role of [
    "admin",
    "viewer",
    "operator",
    "user",
    "team_admin",
    "team_viewer",
  ])
    for (const e of controls) {
      const c = {
        admin_role: role,
        permissions: ["quotas:read", "quotas:manage"],
        features: {
          quota_management: true,
          quota_finance: true,
          budget_limits: true,
          tpm_limits: true,
          billing_connectors: true,
        },
      };
      const adminOnly = e.method !== "GET";
      assert.equal(
        endpointState(e, c),
        ["admin", "viewer", "operator"].includes(role) &&
          (!adminOnly || role === "admin")
          ? "Available"
          : "Unavailable for role",
        `${role} ${e.method} ${e.path}`,
      );
    }
});

test("independent finance estimate coverage never treats missing or malformed counts as complete", async () => {
  const { validFinanceReport } = await import("../src/QuotaFinanceTypes.ts");
  const r = {
    version: 1,
    currency: "USD",
    imports: [],
    lines: [],
    net_usd: "0",
    charges_usd: "0",
    credits_usd: "0",
    taxes_usd: "0",
    adjustments_usd: "0",
    linked_estimated_usd: "0",
  };
  assert.equal(validFinanceReport(r), true);
  assert.equal(
    validFinanceReport({
      ...r,
      linked_estimate_lines: 0,
      linked_unestimated_lines: 2,
    }),
    true,
  );
  for (const bad of [null, -1, 1.2, "0", Number.MAX_SAFE_INTEGER + 1])
    for (const field of ["linked_estimate_lines", "linked_unestimated_lines"])
      assert.equal(validFinanceReport({ ...r, [field]: bad }), false);
});
