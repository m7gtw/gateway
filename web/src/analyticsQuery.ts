import { setOriginQuery } from "./requestOrigin.ts";
import { appendUsageTagQuery } from "./usageTags.ts";
import type { Config, Report } from "./api";

export type AnalyticsFilters = {
  tags?: string;
  tag_dimension?: string;
  range: string;
  from: string;
  to: string;
  principal: string;
  model: string;
  team: string;
  provider: string;
  key_id: string;
  operation: string;
  end_user?: string;
  // One origin (evaluation_tracing); empty is every origin.
  origin?: string;
  // The organization an organization administrator reads whole when no team
  // is chosen. Only the Usage screen sets it; see usageFilters.
  organization?: string;
};
// analyticsOrigins are the origins of a request, in display order.
export const analyticsOrigins = [
  "app",
  "evaluation",
  "experiment",
  "playground",
  "helper",
  "shadow",
  "replay",
];
const analyticsDurations: Record<string, number> = {
  "15m": 900000,
  "1h": 3600000,
  "24h": 86400000,
  "7d": 604800000,
  "30d": 2592000000,
  "90d": 7776000000,
};
export function teamScoped(config: Config | null) {
  return (
    !!config &&
    ["user", "team_viewer", "team_admin"].includes(config.admin_role)
  );
}
export function initialAnalyticsFilters(
  config: Config | null,
): AnalyticsFilters {
  return {
    tags: "",
    tag_dimension: "",
    range: "24h",
    from: "",
    to: "",
    principal: "",
    model: "",
    team: teamScoped(config) ? config?.viewer_team_ids[0] || "" : "",
    provider: "",
    key_id: "",
    operation: "",
  };
}
// readerOrganization is the organization an organization administrator may
// read whole on the usage routes (?organization=<its own>), and "" for every
// other session: a team role has no organization to read, and a gateway-wide
// role reads every team by leaving the team empty.
export function readerOrganization(config: Config | null) {
  return teamScoped(config) ? config?.admin_organization_id || "" : "";
}
// usageFilters are the filters the Usage screen opens with. An
// organization administrator starts on all the teams of its organization;
// everyone else starts as initialAnalyticsFilters says. The screens that read
// one team at a time (delivery receipts) keep initialAnalyticsFilters.
export function usageFilters(config: Config | null): AnalyticsFilters {
  const base = initialAnalyticsFilters(config);
  const organization = readerOrganization(config);
  return organization ? { ...base, team: "", organization } : base;
}
// allTeams says whether the filters read an organization whole.
export const allTeams = (filters: AnalyticsFilters) =>
  !filters.team && !!filters.organization;
export function analyticsWindow(filters: AnalyticsFilters, now = new Date()) {
  const to = filters.range === "custom" ? new Date(filters.to) : now;
  const from =
    filters.range === "custom"
      ? new Date(filters.from)
      : new Date(
          now.getTime() - (analyticsDurations[filters.range] || 86400000),
        );
  if (
    !Number.isFinite(from.getTime()) ||
    !Number.isFinite(to.getTime()) ||
    from >= to ||
    to.getTime() > now.getTime() + 60000 ||
    to.getTime() - from.getTime() > 90 * 86400000
  )
    throw new Error("Select a valid time range of up to 90 days");
  return { from: from.toISOString(), to: to.toISOString() };
}
export function analyticsQuery(filters: AnalyticsFilters, now = new Date()) {
  const q = new URLSearchParams(analyticsWindow(filters, now));
  for (const key of [
    "principal",
    "model",
    "team",
    "provider",
    "key_id",
    "operation",
  ] as const) {
    const value = filters[key];
    if (
      new TextEncoder().encode(value).length > 256 ||
      /[\u0000-\u001f\u007f]/.test(value)
    )
      throw new Error(
        "Analytics filter is too long or contains control characters",
      );
    if (value) q.set(key, value);
  }
  // No team chosen by an organization administrator: its whole organization.
  // The server answers only for the session's own organization.
  if (allTeams(filters)) {
    if (!/^[a-z][a-z0-9_-]{1,63}$/.test(filters.organization as string))
      throw new Error("The organization is not a valid organization ID");
    q.set("organization", filters.organization as string);
  }
  const endUser = filters.end_user?.trim() || "";
  if (endUser) {
    if (endUser.length > 128 || /[\u0000-\u001f\u007f]/.test(endUser))
      throw new Error("End user must be 1–128 printable characters");
    q.set("end_user", endUser);
  }
  // A helper sub-kind is "helper:<kind>".
  if (filters.origin) setOriginQuery(q, filters.origin, analyticsOrigins);
  appendUsageTagQuery(q, filters.tags, filters.tag_dimension);
  return q.toString();
}
export const ratio = (part: number, total: number) =>
  total > 0 ? (part / total) * 100 : null;
// tokenCoverage is the share of the calls that reported a token counter.
// token_reports is counted over every row, helper calls and fallback
// attempts included, as the token sums are; requests leaves those rows out.
// Its denominator is therefore calls: over requests the share passed 100%
// ("Token coverage 100.3%"). Null when nothing was called, when the
// answer carries no calls count, and for counts that contradict each other:
// a share above 100% is never shown.
export const tokenCoverage = (
  reports: number | undefined,
  calls: number | undefined,
) =>
  reports === undefined || calls === undefined || reports > calls
    ? null
    : ratio(reports, calls);
export const measured = (value: number | undefined) =>
  value !== undefined && Number.isFinite(value) ? value : null;

// Missing event buckets represent no persisted events, never evidence of zero
// traffic. Latency remains absent when no event was measured in that bucket.
export function denseTimeline(report: Report): Report["timeline"] {
  const start = new Date(report.from).getTime(),
    end = new Date(report.to).getTime();
  const step = report.bucket_seconds
    ? report.bucket_seconds * 1000
    : end - start > 7 * 86400000
      ? 86400000
      : 3600000;
  if (!Number.isFinite(start) || !Number.isFinite(end) || end <= start)
    return [];
  const byTime = new Map(
    report.timeline.map((p) => [new Date(p.time).getTime(), p]),
  );
  const result: Report["timeline"] = [];
  for (
    let t = Math.floor(start / step) * step;
    t < end && result.length < 2170;
    t += step
  )
    result.push(
      byTime.get(t) || {
        time: new Date(t).toISOString(),
        requests: 0,
        errors: 0,
        input_tokens: 0,
        output_tokens: 0,
        token_reports: 0,
        calls: 0,
      },
    );
  return result;
}

// Rollup-backed values carry p95_latency_ms = 0 with p95_unavailable. Charts
// and rankings treat an absent value as "not measured", so the zero is
// removed here instead of being drawn as a real latency.
export function dropMergedP95(report: Report): Report {
  const clean = <
    T extends { p95_latency_ms?: number; p95_unavailable?: boolean },
  >(
    item: T,
  ): T =>
    item.p95_unavailable ? { ...item, p95_latency_ms: undefined } : item;
  const groups = [
    "by_model",
    "by_provider",
    "by_principal",
    "by_team",
    "by_key",
    "by_operation",
  ] as const;
  const next: Report = { ...report, timeline: report.timeline.map(clean) };
  for (const group of groups) next[group] = report[group].map(clean);
  return next;
}
