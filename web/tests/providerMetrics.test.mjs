import assert from "node:assert/strict";
import test from "node:test";
import {
  providerMetricsPathPattern,
  providerMetricsPayload,
  providerMetricsSettingsSummary,
  providerMetricsSummary,
} from "../src/providerMetrics.ts";

// The provider form sends the model server's metrics path and the
// credential choice, and the card says what the last scrape found.
test("the metrics fields are sent only with a path", () => {
  assert.deepEqual(providerMetricsPayload("", true), {});
  assert.deepEqual(providerMetricsPayload("  ", false), {});
  assert.deepEqual(providerMetricsPayload(" /metrics ", false), {
    metrics_path: "/metrics",
  });
  assert.deepEqual(providerMetricsPayload("/metrics", true), {
    metrics_path: "/metrics",
    metrics_credential: true,
  });
});

test("the path pattern is an absolute path on the connection's host", () => {
  const pattern = new RegExp(`^(?:${providerMetricsPathPattern})$`);
  for (const ok of ["/metrics", "/", "/api/v1/metrics", "/m-1_2.3~"])
    assert.equal(pattern.test(ok), true, ok);
  for (const bad of [
    "metrics",
    "http://other.example/metrics",
    "/metrics?x=1",
    "/metrics#a",
    "/a b",
    "/@other",
  ])
    assert.equal(pattern.test(bad), false, bad);
});

test("the provider card says what the last scrape found", () => {
  assert.equal(
    providerMetricsSummary("/metrics", undefined),
    "Metrics /metrics · not scraped yet",
  );
  assert.equal(
    providerMetricsSummary("/metrics", {
      up: true,
      series: 349,
      dropped_series_total: 0,
    }),
    "Metrics /metrics · 349 series",
  );
  assert.equal(
    providerMetricsSummary("/metrics", {
      up: true,
      series: 480,
      dropped_series_total: 120,
    }),
    "Metrics /metrics · 480 series · 120 dropped",
  );
  assert.equal(
    providerMetricsSummary("/metrics", {
      up: false,
      reason: "redirect",
      series: 0,
      dropped_series_total: 0,
    }),
    "Metrics /metrics · scrape failing: the server redirected, which is never followed",
  );
  assert.equal(
    providerMetricsSummary("/metrics", {
      up: false,
      reason: "something_new",
      series: 0,
      dropped_series_total: 0,
    }),
    "Metrics /metrics · scrape failing: unknown reason",
  );
});

test("the effective settings read as one line", () => {
  assert.equal(providerMetricsSettingsSummary({}), "");
  assert.equal(
    providerMetricsSettingsSummary({
      provider_metrics: {
        interval: "15s",
        timeout: "2s",
        max_series: 500,
        allow: ["vllm:", "llamacpp:"],
      },
    }),
    "Model server metrics: scraped every 15s (timeout 2s), up to 500 series per connection, names starting with vllm:, llamacpp:. Set under provider_metrics in the gateway YAML; applied without a restart.",
  );
});
