// Prompt revision on traffic (prompt_tracking): the shapes of
// GET /prompts/{id}/metrics and the pure helpers of the prompt page's
// Traffic panel (links, comparison, the revision diff).

export type PromptRevisionMetrics = {
  revision: number;
  requests: number;
  errors: number;
  error_rate: number;
  avg_latency_ms: number;
  p50_latency_ms: number;
  p95_latency_ms: number;
  input_tokens: number;
  output_tokens: number;
  cost_usd?: string;
  priced_requests: number;
  unpriced_requests: number;
  sources: Record<string, number>;
};

export type PromptEvaluationMetrics = {
  revision: number;
  evaluation: string;
  evaluator_id?: string;
  results: number;
  pass: number;
  fail: number;
  pass_rate: number | null;
  mean_score: number | null;
};

export type PromptExperiment = {
  id: string;
  name: string;
  prompt_revision: number;
  status: string;
  total: number;
  done: number;
  created_at: string;
};

export type PromptMetrics = {
  prompt_id: string;
  team: string;
  from: string;
  to: string;
  cost_visible: boolean;
  truncated: boolean;
  revisions: PromptRevisionMetrics[];
  series: { day: string; revision: number; requests: number }[];
  evaluations?: PromptEvaluationMetrics[];
  evaluations_error?: string;
  experiments?: PromptExperiment[];
};

export const promptTrafficRanges = [
  { id: "24h", label: "24 hours", hours: 24 },
  { id: "7d", label: "7 days", hours: 24 * 7 },
  { id: "30d", label: "30 days", hours: 24 * 30 },
] as const;

/** The metrics path of a prompt over the last hours. */
export function promptMetricsPath(
  id: string,
  hours: number,
  now = new Date(),
  team = "",
) {
  const to = new Date(Math.floor(now.getTime() / 1000) * 1000);
  const from = new Date(to.getTime() - hours * 3600 * 1000);
  const q = new URLSearchParams({
    from: from.toISOString().replace(/\.\d{3}Z$/, "Z"),
    to: to.toISOString().replace(/\.\d{3}Z$/, "Z"),
  });
  if (team) q.set("team", team);
  return `/prompts/${encodeURIComponent(id)}/metrics?${q}`;
}

/** The query of a revision's requests in the query language. */
export function promptTrafficQuery(id: string, revision?: number) {
  // A prompt ID is letters, digits, dots, underscores and hyphens: a
  // bare value of the query language.
  const q = `prompt.id:${/^[A-Za-z0-9._-]+$/.test(id) ? id : JSON.stringify(id)}`;
  return revision && revision > 0 ? `${q} prompt.revision:${revision}` : q;
}

/** The trace explorer over the request spans of a revision. */
export function promptTracesHash(id: string, revision?: number) {
  const p = new URLSearchParams({
    scope: "spans",
    q: promptTrafficQuery(id, revision) + " span.kind:request",
  });
  return `#/traces?${p}`;
}

/** Evals, its experiments tab, with a new experiment of the revision. */
export function promptExperimentHash(
  id: string,
  team: string,
  revision: number,
) {
  const p = new URLSearchParams({
    tab: "experiments",
    prompt_id: id,
    prompt_revision: String(revision),
    team,
  });
  return `#/evals?${p}`;
}

/** The prompt page of a revision, from a trace's prompt chip. */
export function promptPageHash(id: string, revision?: number, team = "") {
  const p = new URLSearchParams({ id });
  if (team) p.set("team", team);
  if (revision && revision > 0) p.set("revision", String(revision));
  return `#/prompts?${p}`;
}

/** Reads #/prompts?id=…&team=…&revision=… (an empty id is none; a
 * prompt is its team's, and a link without a team opens the only prompt
 * with the ID). */
export function promptFromHash(
  hash: string,
): { id: string; team: string; revision: number } | null {
  if (!hash.startsWith("#/prompts?")) return null;
  const p = new URLSearchParams(hash.slice("#/prompts?".length));
  const id = p.get("id") ?? "";
  if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(id)) return null;
  const team = p.get("team") ?? "";
  const revision = Number(p.get("revision") ?? "0");
  return {
    id,
    team: /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(team) ? team : "",
    revision:
      Number.isInteger(revision) && revision > 0 && revision <= 100
        ? revision
        : 0,
  };
}

export const sourceLabels: Record<string, string> = {
  rendered: "rendered (observed)",
  system: "system prompt (observed)",
  declared: "declared (client claim)",
};

/** The pass rate in percent, or a dash when nothing was judged. */
export function passRateText(rate: number | null | undefined) {
  return rate === null || rate === undefined
    ? "—"
    : `${(rate * 100).toFixed(1)}%`;
}

export function averageTokens(total: number, requests: number) {
  return requests > 0 ? Math.round(total / requests) : 0;
}

/** The change from a to b in percent; null when a is zero. */
export function relativeChange(a: number, b: number): number | null {
  if (!a) return null;
  return ((b - a) / a) * 100;
}

export type DiffLine = { kind: "same" | "added" | "removed"; text: string };

/** A line diff of two texts (longest common subsequence), bounded: past
 * 400 lines a side it compares the first 400. */
export function lineDiff(a: string, b: string): DiffLine[] {
  const x = a.split("\n").slice(0, 400);
  const y = b.split("\n").slice(0, 400);
  const n = x.length;
  const m = y.length;
  const lcs: number[][] = Array.from({ length: n + 1 }, () =>
    new Array(m + 1).fill(0),
  );
  for (let i = n - 1; i >= 0; i--)
    for (let j = m - 1; j >= 0; j--)
      lcs[i][j] =
        x[i] === y[j]
          ? lcs[i + 1][j + 1] + 1
          : Math.max(lcs[i + 1][j], lcs[i][j + 1]);
  const out: DiffLine[] = [];
  let i = 0;
  let j = 0;
  while (i < n && j < m) {
    if (x[i] === y[j]) {
      out.push({ kind: "same", text: x[i] });
      i++;
      j++;
    } else if (lcs[i + 1][j] >= lcs[i][j + 1]) {
      out.push({ kind: "removed", text: x[i++] });
    } else {
      out.push({ kind: "added", text: y[j++] });
    }
  }
  while (i < n) out.push({ kind: "removed", text: x[i++] });
  while (j < m) out.push({ kind: "added", text: y[j++] });
  return out;
}

/** The text a revision's template is compared by: one message a block. */
export function templateText(messages: { role: string; content: string }[]) {
  return messages.map((m) => `[${m.role}]\n${m.content}`).join("\n\n");
}

/** The evaluations of one revision, by evaluator. */
export function evaluationsOf(metrics: PromptMetrics, revision: number) {
  return (metrics.evaluations ?? []).filter((e) => e.revision === revision);
}

/** GET /prompt-tracking: the effective YAML block and its sources. */
export type PromptTrackingSettings = {
  prompt_tracking: { render_token_ttl: string; declared_headers: boolean };
  sources: Record<string, string>;
};

/** The settings as one sentence of the Traffic panel. */
export function trackingSettingsText(s: PromptTrackingSettings): string {
  const t = s.prompt_tracking;
  const from = (k: string) =>
    s.sources?.[k] === "configuration" ? "set in the configuration" : "default";
  return `Render tokens stay valid for ${t.render_token_ttl} (${from("render_token_ttl")}); declared headers are ${t.declared_headers ? "recorded" : "ignored"} (${from("declared_headers")}).`;
}
