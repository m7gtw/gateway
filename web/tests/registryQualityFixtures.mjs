export const qualityFlags = {
  general_benchmarks_enabled: true,
  hub_enabled: false,
  docs_enabled: false,
  providers_enabled: true,
  compare_enabled: true,
  cost_comparison_enabled: true,
  coding_benchmarks_enabled: true,
  value_benchmarks_enabled: true,
  lifecycle_enabled: true,
  history_enabled: true,
  rss_enabled: true,
};
export const qualitySource = {
  source: "epoch_eci",
  source_url: "https://epoch.ai/eci",
  data_url: "https://epoch.ai/data/benchmark_data.zip",
  license: "CC BY 4.0",
  license_url: "https://creativecommons.org/licenses/by/4.0/",
  attribution: "Epoch AI original ECI source, CC BY 4.0",
  method: "Original source general ECI; score descending, source ID tie break",
  window: "Cumulative source snapshot; dates published for each model",
  unit: "eci_points",
  data_sha256: "e".repeat(64),
  fetched_at: "2026-11-06T18:00:00Z",
  stale: true,
  warnings: ["sampling_counts_unpublished"],
};
export function qualityRows() {
  return Array.from({ length: 60 }, (_, i) => ({
    rank: i + 1,
    model: `epoch-original-${i + 1}`,
    name: `Original ECI model ${i + 1}`,
    ...(i % 2 === 0 ? { organization: "Published Lab" } : {}),
    score: i === 0 ? "200.123456789123456789" : String(200 - i),
    ...(i === 0
      ? { ci_low: "199.123456789123456789", ci_high: "201.123456789123456789" }
      : {}),
    source_date: "2026-08-01",
  }));
}
export function qualityResponse(
  query,
  { long = false, flags = qualityFlags } = {},
) {
  let rows = qualityRows();
  if (query.organization)
    rows = rows.filter((r) => r.organization === query.organization);
  if (query.q)
    rows = rows.filter((r) =>
      [r.model, r.name, r.organization || ""].some((v) =>
        v.toLowerCase().includes(query.q.toLowerCase()),
      ),
    );
  const total = rows.length;
  rows = rows.slice(query.offset, query.offset + 50);
  if (long && rows.length) {
    rows[0].name = "Original " + "LongUnbrokenLabel".repeat(35);
    rows[0].model = "source-" + "long-model-id".repeat(35);
  }
  return {
    source: structuredClone(qualitySource),
    method: qualitySource.method,
    warnings: ["sampling_counts_unpublished"],
    facets: { organizations: ["Published Lab"] },
    total,
    limit: 50,
    offset: query.offset,
    rows,
    ...flags,
  };
}
