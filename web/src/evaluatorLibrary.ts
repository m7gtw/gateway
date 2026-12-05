// Evaluators part two (flag code_evaluators): the pure side
// of the template library, the code editor, the decision model's question
// builder and the on-demand runs. The server validates and decides
// everything; these helpers only build what is sent and name what is read.

import type {
  EvaluatorOutput,
  EvaluatorRule,
  EvaluatorScope,
  EvaluatorType,
  EvaluatorRecord,
} from "./evaluators.ts";

export type TemplateFixture = {
  name: string;
  input?: string;
  output?: string;
  expected?: string;
  data?: unknown;
  value?: number;
  label?: string;
  assessment?: string;
  status?: string;
};

// A template as GET /evals/evaluator-templates answers it.
export type LibraryTemplate = {
  id: string;
  name: string;
  description: string;
  category?: string;
  kind?: EvaluatorType;
  scope?: EvaluatorScope;
  example_output?: string;
  prompt?: string;
  output: EvaluatorOutput;
  variables?: string[];
  code?: string;
  rule?: EvaluatorRule;
  multimodal?: boolean;
  placeholders?: string[];
  recommended?: boolean;
  fixtures?: TemplateFixture[];
  // A draft another screen made (Topics) names its team, and the query
  // it targets, which joins the new span evaluator's default filter.
  team_id?: string;
  filter?: string;
  // A copy of one of the team's own evaluators ("Your evaluators").
  copy_of?: string;
};

export type TemplateCategory = { id: string; label: string };

// The kinds a new evaluator may start from scratch as, with one line each.
export const scratchKinds: {
  kind: EvaluatorType;
  label: string;
  help: string;
}[] = [
  {
    kind: "llm_judge",
    label: "LLM judge",
    help: "Explains each verdict; for nuanced questions.",
  },
  {
    kind: "decision",
    label: "Decision model",
    help: "A probability per answer; fast and cheap for simple questions.",
  },
  {
    kind: "code",
    label: "Code",
    help: "Exact checks in JavaScript, in the sandbox; no model call.",
  },
  {
    kind: "rule",
    label: "Rule",
    help: "A ready check (contains, regex, JSON, length); no code, no model.",
  },
];

export const kindLabels: Record<string, string> = {
  llm_judge: "LLM judge",
  decision: "Decision model",
  code: "Code",
  rule: "Rule",
};

// YOURS is the gallery's own category of the team's evaluators.
export const YOURS = "yours";

// copyTemplate is a team evaluator as a template to start a new one from:
// the same definition under a new name, saved as version 1.
export function copyTemplate(ev: EvaluatorRecord): LibraryTemplate {
  return {
    id: "copy:" + ev.id,
    copy_of: ev.id,
    name: `${ev.name}_copy`.slice(0, 80),
    description: ev.description || `A copy of ${ev.name}`,
    category: YOURS,
    kind: ev.code
      ? "code"
      : ev.rule
        ? "rule"
        : ev.type === "decision"
          ? "decision"
          : "llm_judge",
    scope: ev.scope ?? "span",
    prompt: ev.prompt,
    output: ev.output,
    code: ev.code,
    rule: ev.rule,
    multimodal: ev.multimodal,
    team_id: ev.team_id,
    filter: ev.filter,
    example_output: ev.output.data_type,
  };
}

// filterTemplates keeps the templates of a category (all for "") whose
// name, description or kind contains the search.
export function filterTemplates(
  templates: LibraryTemplate[],
  category: string,
  search: string,
): LibraryTemplate[] {
  const q = search.trim().toLowerCase();
  return templates.filter(
    (t) =>
      (!category || (t.category ?? "") === category) &&
      (!q ||
        [t.name, t.description, kindLabels[t.kind ?? "llm_judge"] ?? ""].some(
          (x) => x.toLowerCase().includes(q),
        )),
  );
}

// categoryCounts counts the templates of each category, all of them under
// "".
export function categoryCounts(
  templates: LibraryTemplate[],
): Record<string, number> {
  const out: Record<string, number> = { "": templates.length };
  for (const t of templates) {
    const c = t.category ?? "";
    out[c] = (out[c] ?? 0) + 1;
  }
  return out;
}

// recommendedTemplates are the starting points an empty Evaluators page
// offers: the library's recommended ones, else the first three.
export function recommendedTemplates(
  templates: LibraryTemplate[],
): LibraryTemplate[] {
  const picked = templates.filter((t) => t.recommended);
  return (picked.length ? picked : templates).slice(0, 3);
}

// unfilled names the placeholders a text still holds.
export function unfilled(text: string | undefined): string[] {
  return [...(text ?? "").matchAll(/<<FILL:\s*([^>]*)>>/g)].map((m) =>
    m[1].trim(),
  );
}

// --- the code editor ---

// formatCode re-indents a source by its braces, brackets and parentheses,
// two spaces a level, and trims trailing spaces; strings, template
// literals, regular expressions and comments are not looked into beyond
// their quotes.
export function formatCode(source: string): string {
  const lines = source.replace(/\t/g, "  ").split("\n");
  let depth = 0;
  const out: string[] = [];
  for (const raw of lines) {
    const line = raw.trim();
    if (!line) {
      out.push("");
      continue;
    }
    const code = stripLiterals(line);
    const leading = (code.match(/^[}\])]+/) || [""])[0].length;
    out.push("  ".repeat(Math.max(0, depth - leading)) + line);
    for (const c of code) {
      if (c === "{" || c === "[" || c === "(") depth++;
      else if (c === "}" || c === "]" || c === ")")
        depth = Math.max(0, depth - 1);
    }
  }
  while (out.length && out[out.length - 1] === "") out.pop();
  return out.join("\n") + "\n";
}

function stripLiterals(line: string): string {
  return line
    .replace(/\/\/.*$/, "")
    .replace(/"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|`(?:[^`\\]|\\.)*`/g, '""')
    .replace(/\/(?:[^/\\\n]|\\.)+\/[gimsuy]*/g, "/x/");
}

// lineNumbers is the gutter of a source.
export function lineNumbers(source: string): string {
  const n = Math.max(1, source.split("\n").length);
  return Array.from({ length: n }, (_, i) => String(i + 1)).join("\n");
}

// --- the decision model's state ---

export type StateField = { key: string; path: string; label: string };

// stateFields are what a decision model's state may hold, as the prompt's
// variables: the request, the answer and fields of the span.
export const stateFields: StateField[] = [
  { key: "input", path: "input", label: "The request (input)" },
  { key: "output", path: "output", label: "The answer (output)" },
  { key: "model", path: "span.model", label: "The model alias" },
  { key: "status", path: "span.status", label: "The span status" },
  { key: "duration_ms", path: "span.duration_ms", label: "Duration (ms)" },
  { key: "tags", path: "span.tags", label: "Request tags" },
];

// stateText writes the state of a decision model from the chosen fields:
// one JSON object whose values are the prompt's variables.
export function stateText(keys: string[]): string {
  const chosen = stateFields.filter((f) => keys.includes(f.key));
  if (!chosen.length) return "";
  return (
    "{" +
    chosen.map((f) => `${JSON.stringify(f.key)}: {{${f.path}}}`).join(", ") +
    "}"
  );
}

// stateKeysOf reads the chosen fields back from a state.
export function stateKeysOf(prompt: string): string[] {
  return stateFields
    .filter((f) => prompt.includes(`{{${f.path}}}`))
    .map((f) => f.key);
}

// stateSize says what a state sends, for a sample: fields and characters.
export function stateSize(
  prompt: string,
  sample: Record<string, string>,
): { fields: number; chars: number } {
  let text = prompt;
  for (const [path, value] of Object.entries(sample))
    text = text.split(`{{${path}}}`).join(value);
  return { fields: stateKeysOf(prompt).length, chars: text.length };
}

// --- results of a test ---

export type ValueBar = {
  label: string;
  count: number;
  assessment: "pass" | "fail" | "none";
};

// valueHistogram counts the values of a test's rows (a number or a label),
// each bar coloured by the assessment of its rows; rows with no value
// (skipped, error) are counted apart.
export function valueHistogram(
  rows: {
    status: string;
    value?: number;
    string_value?: string;
    assessment?: string;
  }[],
): { bars: ValueBar[]; notEvaluated: number } {
  const bars = new Map<string, ValueBar>();
  let notEvaluated = 0;
  for (const r of rows) {
    if (r.status !== "ok") {
      notEvaluated++;
      continue;
    }
    const label =
      r.string_value ||
      (r.value === undefined ? "—" : String(Number(r.value.toFixed(4))));
    const a = (r.assessment as ValueBar["assessment"]) || "none";
    const bar = bars.get(label) ?? { label, count: 0, assessment: a };
    bar.count++;
    if (bar.assessment !== a) bar.assessment = "none";
    bars.set(label, bar);
  }
  return {
    bars: [...bars.values()].sort(
      (x, y) => y.count - x.count || x.label.localeCompare(y.label),
    ),
    notEvaluated,
  };
}

// --- on-demand runs ---

export type RunProgress = {
  pending: number;
  running: number;
  done: number;
  failed: number;
  cancelled: number;
  outcomes: Record<string, number>;
  finished: boolean;
};

export type OnDemandRun = {
  id: string;
  evaluator_id: string;
  evaluator_version: number;
  team_id: string;
  source: "selection" | "query" | "trace";
  query?: string;
  targets: number;
  queued: number;
  status: "running" | "cancelled";
  created_by: string;
  created_at: string;
  cancelled_by?: string;
  cancelled_at?: string;
  progress: RunProgress;
};

// progressPercent is how far a run got, 0-100.
export function progressPercent(p: RunProgress): number {
  const total = p.pending + p.running + p.done + p.failed + p.cancelled;
  if (!total) return 100;
  return Math.round(((p.done + p.failed + p.cancelled) * 100) / total);
}

// progressText says a run's progress in a sentence.
export function progressText(run: OnDemandRun): string {
  const p = run.progress;
  const parts = [`${p.done + p.failed} of ${run.queued} judged`];
  if (p.running) parts.push(`${p.running} running`);
  if (p.pending) parts.push(`${p.pending} waiting`);
  if (p.cancelled) parts.push(`${p.cancelled} cancelled`);
  if (p.failed) parts.push(`${p.failed} failed`);
  return parts.join(" · ");
}

// outcomeRows lists a run's outcomes, ok first.
export function outcomeRows(p: RunProgress): [string, number][] {
  return Object.entries(p.outcomes ?? {}).sort((a, b) =>
    a[0] === "ok" ? -1 : b[0] === "ok" ? 1 : b[1] - a[1],
  );
}

export const runSourceLabels: Record<string, string> = {
  selection: "Selection",
  query: "Query",
  trace: "One trace",
};

// RunTarget is one chosen target of a run.
export type RunTarget = {
  trace_id?: string;
  span_id?: string;
  session_id?: string;
};

// runTargetsOf turns chosen traces or spans into a run's targets, one per
// trace (with its span when one was chosen), at most limit.
export function runTargetsOf(
  rows: { trace_id: string; span_id?: string }[],
  limit = 1000,
): RunTarget[] {
  const seen = new Set<string>();
  const out: RunTarget[] = [];
  for (const r of rows) {
    if (!/^[0-9a-f]{32}$/.test(r.trace_id)) continue;
    const key = r.trace_id + "/" + (r.span_id ?? "");
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(
      r.span_id
        ? { trace_id: r.trace_id, span_id: r.span_id }
        : { trace_id: r.trace_id },
    );
    if (out.length >= limit) break;
  }
  return out;
}

// runnable are the evaluators a person may run on demand on a team's
// traffic: published, active or paused, of that team (any team for "").
export function runnable(
  list: EvaluatorRecord[],
  team: string,
): EvaluatorRecord[] {
  return list.filter(
    (ev) =>
      ev.published_version !== undefined &&
      (ev.status === "active" || ev.status === "paused") &&
      (!team || ev.team_id === team),
  );
}

// queryRunBody is the request of a run over a query of the Traces screen.
export function queryRunBody(
  scope: "traces" | "spans",
  q: string,
  hours: number,
  limit: number,
  dryRun: boolean,
  now: number = Date.now(),
) {
  return {
    query: {
      scope,
      q: q.trim(),
      from: new Date(now - hours * 3_600_000).toISOString(),
      to: new Date(now).toISOString(),
      limit: Math.max(1, Math.min(1000, Math.round(limit) || 100)),
    },
    dry_run: dryRun,
  };
}

// One evaluator declared in evaluation.evaluators.
export type DeclaredEvaluator = {
  id: string;
  team_id: string;
  name: string;
  judge_model?: string;
  code?: string;
  scope?: string;
  filter?: string;
  sample_rate?: number;
  runs_on?: string;
  status?: string;
};

// declaredEvaluatorLine is one declared evaluator in words: its kind, scope,
// where it runs, its sampling and its status.
export function declaredEvaluatorLine(d: DeclaredEvaluator): string {
  const kind = d.code ? "code" : `judge ${d.judge_model ?? ""}`.trim();
  const parts = [kind, d.scope ?? "span", `runs on ${d.runs_on ?? "live"}`];
  if (d.sample_rate !== undefined && d.sample_rate !== 1)
    parts.push(`${Math.round(d.sample_rate * 1000) / 10}% sampled`);
  if (d.filter) parts.push(`filter ${d.filter}`);
  parts.push(d.status ?? "active");
  return parts.join(" · ");
}
