// Model server metrics (provider_metrics_scrape): the console side of
// providers[].metrics_path and metrics_credential.

// The same shape the server validates: an absolute path of letters, digits
// and ._~/- characters. Parent segments and doubled slashes are refused by
// the server.
export const providerMetricsPathPattern = "/[A-Za-z0-9._~/\\-]{0,255}";

export type ProviderMetricsScrape = {
  up: boolean;
  reason?: string;
  series: number;
  dropped_series_total: number;
};

// The fields sent with a provider save. Both are omitted when no path is
// set, which also clears them on the server.
export function providerMetricsPayload(
  path: string,
  credential: boolean,
): { metrics_path?: string; metrics_credential?: boolean } {
  const trimmed = path.trim();
  if (!trimmed) return {};
  return {
    metrics_path: trimmed,
    ...(credential ? { metrics_credential: true } : {}),
  };
}

const reasons: Record<string, string> = {
  transport: "the server did not answer",
  timeout: "the scrape timed out",
  status: "the server answered with an error status",
  too_large: "the answer was over 1 MiB",
  redirect: "the server redirected, which is never followed",
  credential: "no bearer secret to send",
  invalid_answer: "the answer was not Prometheus text",
  empty_answer: "no series matched the allowed prefixes",
};

// One line for the provider card: what the answering replica's last scrape
// of this connection found.
export function providerMetricsSummary(
  path: string,
  scrape: ProviderMetricsScrape | undefined,
): string {
  if (!scrape) return `Metrics ${path} · not scraped yet`;
  if (!scrape.up)
    return `Metrics ${path} · scrape failing: ${reasons[scrape.reason || ""] || "unknown reason"}`;
  const dropped = scrape.dropped_series_total
    ? ` · ${scrape.dropped_series_total} dropped`
    : "";
  return `Metrics ${path} · ${scrape.series} series${dropped}`;
}

export type ProviderMetricsSettings = {
  interval: string;
  timeout: string;
  max_series: number;
  allow: string[];
};

// The effective provider_metrics block in one line, for the Providers page.
export function providerMetricsSettingsSummary(config: {
  provider_metrics?: ProviderMetricsSettings;
}): string {
  const settings = config.provider_metrics;
  if (!settings) return "";
  const { interval, timeout, max_series, allow } = settings;
  return `Model server metrics: scraped every ${interval} (timeout ${timeout}), up to ${max_series} series per connection, names starting with ${allow.join(", ")}. Set under provider_metrics in the gateway YAML; applied without a restart.`;
}
