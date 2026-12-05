export const revision = "f".repeat(40),
  runID = "r_" + "a".repeat(64);
export const benchmarkSource = {
  source: "terminal_bench_4",
  source_url: "https://www.tbench.ai/?version=4",
  data_url: `https://github.com/harbor-framework/terminal-bench/tree/${revision}/leaderboard/submissions`,
  revision,
  license: "Apache-2.0",
  license_url: `https://raw.githubusercontent.com/harbor-framework/terminal-bench/${revision}/LICENSE`,
  license_notice:
    "Apache License\nVersion 2.0, January 2004\nOriginal source rights retained.",
  attribution: "Terminal-Bench source contributors",
  data_sha256: "b".repeat(64),
  fetched_at: "2026-11-06T18:00:00Z",
  stale: true,
  warnings: ["source_cost_and_duration_completeness_unknown"],
};
export const benchmarkCohort = {
  id: "terminal_bench_4",
  dataset: "terminal-bench/terminal-bench",
  dataset_ref:
    "sha256:39d9f44b40420cde8fdcc087579c0d72a7e14fa3656d603c3f0d22fb35e27732",
  dataset_version: "4.0",
  harness: "Harbor",
  settings: "Official default policy; full per-run settings unknown",
  method:
    "Original configuration cohort, not a controlled model-only head-to-head",
  source_url: `https://raw.githubusercontent.com/harbor-framework/terminal-bench/${revision}/leaderboard/SUBMIT.md`,
};
export const benchmarkRow = (profile = "coding", unknown = false) => ({
  id: runID,
  source_id: "original-run.json",
  source_url: `https://raw.githubusercontent.com/harbor-framework/terminal-bench/${revision}/leaderboard/submissions/original-run.json`,
  model_id: "vendor/orion-model",
  model_name: "Orion Original",
  model_organization: "Research vendor",
  agent: "source-agent",
  agent_version: "1.2.3",
  agent_name: "Original Agent",
  reasoning_effort: null,
  reasoning_label: "Not reported",
  source_date: "2026-08-01",
  trials: 20,
  successes: 10,
  reported_accuracy_percent: "50",
  reported_accuracy_ci95_half_width_percent: "9.5",
  ...(profile === "coding"
    ? {
        coding: {
          numerator: "1000",
          denominator: "20",
          decimal: "50.000000",
          rounding: "half_up_6_decimal_places",
        },
      }
    : {}),
  reported_total_cost_usd: unknown ? "0" : "25",
  cost_coverage: "unknown",
  cost_rounding: "source_reported_aggregate_precision",
  reported_avg_duration_seconds: "123.456789",
  time_coverage: "unknown",
  value:
    profile === "value" && !unknown
      ? {
          status: "available",
          numerator: "1000",
          denominator: "25",
          decimal: "40.000000",
          rounding: "half_up_6_decimal_places",
          unit: "successful_trials_per_100_usd",
        }
      : { status: "unknown", unit: "successful_trials_per_100_usd" },
  warnings: [
    "cost_completeness_unknown",
    "duration_completeness_unknown",
    "evaluation_date_unpublished",
    ...(profile === "coding" ? ["value_profile_not_requested"] : []),
  ],
});
export const benchmarkResponse = (
  query,
  { unknown = false, long = false } = {},
) => {
  const row = benchmarkRow(query.profile, unknown);
  if (query.model_id) row.model_id = query.model_id;
  if (long) {
    row.model_name = "Original " + "unbrokenLabel".repeat(35);
    row.model_id = "vendor/" + "long-model-label".repeat(30);
    row.agent_version = "version-" + "long-version".repeat(25);
    row.reasoning_label = "Published " + "source-label".repeat(20);
  }
  return {
    source: structuredClone(benchmarkSource),
    cohorts: [structuredClone(benchmarkCohort)],
    profile: query.profile,
    cohort: "terminal_bench_4",
    method:
      "Original source configurations; exact fractions; source-reported cost/time incomplete",
    warnings: ["dataset_and_agent_selection_bias"],
    coding_enabled: true,
    value_enabled: true,
    total: 1,
    limit: 50,
    offset: query.offset || 0,
    rows: [row],
  };
};
