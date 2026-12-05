import { test } from "node:test";
import assert from "node:assert/strict";
import {
  checkReadiness,
  gatewayView,
  GATEWAY_STATUS_INTERVAL_MS,
  TimeoutReason,
} from "../src/gatewayStatus.ts";

test("readiness maps 200, 503, other statuses and network errors", async () => {
  const original = globalThis.fetch;
  try {
    for (const [respond, want] of [
      [() => new Response(null, { status: 200 }), "ready"],
      [() => new Response(null, { status: 503 }), "draining"],
      [() => new Response(null, { status: 502 }), "unavailable"],
      [() => Promise.reject(new TypeError("network")), "unavailable"],
    ]) {
      globalThis.fetch = async (url, init) => {
        assert.equal(url, "/health/ready");
        assert.equal(init.cache, "no-store");
        assert.equal(init.credentials, "omit");
        return respond();
      };
      assert.equal(await checkReadiness(new AbortController().signal), want);
    }
  } finally {
    globalThis.fetch = original;
  }
});

test("a caller abort propagates instead of reporting unavailable", async () => {
  const original = globalThis.fetch;
  try {
    const controller = new AbortController();
    globalThis.fetch = async () => {
      controller.abort();
      throw new DOMException("aborted", "AbortError");
    };
    await assert.rejects(checkReadiness(controller.signal));
  } finally {
    globalThis.fetch = original;
  }
});

test("an old result is shown as stale, never as current", () => {
  const at = 1_800_000_000_000;
  assert.equal(
    gatewayView({ state: "checking", checkedAt: null }, at).short,
    "CHECKING",
  );
  assert.equal(
    gatewayView({ state: "ready", checkedAt: at }, at).label,
    "Gateway ready",
  );
  assert.equal(
    gatewayView(
      { state: "ready", checkedAt: at },
      at + 2 * GATEWAY_STATUS_INTERVAL_MS,
    ).state,
    "ready",
  );
  const old = gatewayView(
    { state: "ready", checkedAt: at },
    at + 2 * GATEWAY_STATUS_INTERVAL_MS + 1,
  );
  assert.equal(old.state, "stale");
  assert.equal(old.short, "STALE");
  assert.match(old.title, /does not check PostgreSQL or providers/);
});

test("a timed-out check reports unavailable instead of freezing the last state", async () => {
  const original = globalThis.fetch;
  try {
    const controller = new AbortController();
    globalThis.fetch = async () => {
      controller.abort(new TimeoutReason("readiness check timed out"));
      throw new DOMException("aborted", "AbortError");
    };
    assert.equal(await checkReadiness(controller.signal), "unavailable");
  } finally {
    globalThis.fetch = original;
  }
});

test("an engaged emergency stop overrides ready, not a failed check", () => {
  const at = 1_800_000_000_000;
  assert.equal(
    gatewayView({ state: "ready", checkedAt: at }, at, true).label,
    "Traffic stopped",
  );
  assert.equal(
    gatewayView({ state: "unavailable", checkedAt: at }, at, true).state,
    "unavailable",
  );
  assert.match(
    gatewayView({ state: "ready", checkedAt: at }, at).title,
    /does not check PostgreSQL/,
  );
});
