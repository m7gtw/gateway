// Human review v2: the review model, without a browser.

export type ScoreField = {
  id?: string;
  team_id?: string;
  name: string;
  data_type: string;
  min?: number;
  max?: number;
  categories?: string[];
  description?: string;
};

export type ReviewAnswer = {
  name: string;
  data_type?: string;
  value?: number;
  string_value?: string;
  comment?: string;
  score_id?: string;
};

export type ReviewFinal = {
  state: "agreed" | "majority" | "mean" | "tie" | "resolved" | "listed";
  value?: number;
  string_value?: string;
  disagreement: boolean;
  annotators: number;
  decided_by?: string;
  decided_at?: string;
};

export type ReviewItem = {
  queue_id?: string;
  target_type: string;
  target_id: string;
  status: "pending" | "completed";
  locked_by?: string;
  completed_by?: string;
  completed_at?: string;
  created_at?: string;
  annotators_required: number;
  source: "manual" | "automation";
  automation_id?: string;
  assignees: string[];
  reviews: {
    reviewer: string;
    status: "in_progress" | "completed" | "skipped";
    locked_until?: string;
    completed_at?: string;
    answers?: ReviewAnswer[];
  }[];
  finals?: Record<string, ReviewFinal>;
  disagreement: boolean;
  unresolved: boolean;
  former_organization?: boolean;
};

export type ReviewQueue = {
  id: string;
  team_id: string;
  name: string;
  description: string;
  score_names: string[];
  assignees: string[];
  pending: number;
  completed: number;
  can_annotate: boolean;
  scope: "any" | "trace" | "span" | "session";
  instructions: string;
  annotators_per_item: number;
  lock_timeout_seconds: number;
  comments_enabled: boolean;
  required_names: string[];
  disagreements: number;
  unresolved: number;
  automations: number;
};

// optionsOf lists the choices of a field a reviewer picks with a button
// or a digit: Yes and No, or the categories. A number and text have none.
export function optionsOf(f: ScoreField): { value: string; label: string }[] {
  if (f.data_type === "boolean")
    return [
      { value: "1", label: "Yes" },
      { value: "0", label: "No" },
    ];
  if (f.data_type === "categorical")
    return (f.categories || []).map((c) => ({ value: c, label: c }));
  return [];
}

// answersOf turns the form into what the API takes: a number for numeric
// and boolean fields, text otherwise; empty fields are left out.
export function answersOf(
  fields: ScoreField[],
  values: Record<string, string>,
  notes: Record<string, string> = {},
): ReviewAnswer[] {
  const out: ReviewAnswer[] = [];
  for (const f of fields) {
    const raw = values[f.name];
    if (raw === undefined || raw === "") continue;
    const comment = notes[f.name]?.trim();
    if (f.data_type === "numeric" || f.data_type === "boolean") {
      const n = Number(raw);
      if (Number.isNaN(n)) continue;
      out.push({ name: f.name, value: n, ...(comment ? { comment } : {}) });
    } else
      out.push({
        name: f.name,
        string_value: raw,
        ...(comment ? { comment } : {}),
      });
  }
  return out;
}

// missingRequired names the required fields the form leaves empty.
export function missingRequired(
  required: string[],
  values: Record<string, string>,
): string[] {
  return required.filter((name) => !values[name]);
}

// finalText shows a value of a field: Yes/No for a boolean, the label or
// the number otherwise.
export function finalText(
  v: { value?: number; string_value?: string },
  field?: ScoreField,
): string {
  if (v.string_value) return v.string_value;
  if (v.value === undefined || v.value === null) return "—";
  if (field?.data_type === "boolean") return v.value === 1 ? "Yes" : "No";
  return String(Math.round(v.value * 1000) / 1000);
}

const states: Record<string, string> = {
  agreed: "unanimous",
  majority: "majority",
  mean: "mean",
  tie: "tie, not settled",
  resolved: "settled by a person",
  listed: "listed",
};
export const stateLabel = (state: string) => states[state] || state;

// itemProgress is "1 of 2 reviews".
export function itemProgress(it: ReviewItem): string {
  const done = (it.reviews || []).filter(
    (r) => r.status === "completed",
  ).length;
  const of = Math.max(it.annotators_required || 1, done);
  return `${done} of ${of} review${of === 1 ? "" : "s"}`;
}

// percent formats a share: percent(1, 4) is "25%".
export function percent(part: number, whole: number): string {
  if (!whole) return "0%";
  const p = (part / whole) * 100;
  return `${p >= 10 || Number.isInteger(p) ? Math.round(p) : p.toFixed(1)}%`;
}

// kappaBand names Cohen's kappa by the usual scale (Landis and Koch).
export function kappaBand(k: number | null): string {
  if (k === null || k === undefined || Number.isNaN(k)) return "";
  if (k < 0) return "worse than chance";
  if (k <= 0.2) return "slight";
  if (k <= 0.4) return "fair";
  if (k <= 0.6) return "moderate";
  if (k <= 0.8) return "substantial";
  return "almost perfect";
}

// The address of a queue's review (#/evals/review?queue=<id>): it opens
// the runner for people who may review the queue; the server checks.
const prefix = "#/evals/review";
export const reviewLink = (queue: string) =>
  `${prefix}?queue=${encodeURIComponent(queue)}`;

export type ReviewHash = {
  queue?: string;
  section?: "queues" | "mine" | "automations" | "calibration";
  // "Automate this query", from the trace explorer.
  automate?: { q: string; scope: string };
};

export function parseReviewHash(hash: string): ReviewHash | null {
  if (hash !== prefix && !hash.startsWith(prefix + "?")) return null;
  const q = new URLSearchParams(hash.slice(prefix.length + 1));
  const out: ReviewHash = {};
  const queue = q.get("queue");
  if (queue && /^[A-Za-z0-9_.:-]{1,200}$/.test(queue)) out.queue = queue;
  const section = q.get("section");
  if (
    section === "queues" ||
    section === "mine" ||
    section === "automations" ||
    section === "calibration"
  )
    out.section = section;
  const automate = q.get("automate");
  if (automate !== null && automate.length <= 2000) {
    out.automate = {
      q: automate,
      scope: q.get("scope") === "spans" ? "spans" : "traces",
    };
    out.section = "automations";
  }
  return out;
}

export const automateLink = (query: string, scope: string) =>
  `${prefix}?${new URLSearchParams({ automate: query, scope })}`;

// What the dialog needs of a row: its team and its request.
export type BulkRow = {
  team_id: string;
  root_request_id?: string;
  request_id?: string;
  // What a review queue may hold beside the request (review v2).
  trace_id?: string;
  span_id?: string;
  session_id?: string;
};

export type QueueKind = "request" | "trace" | "span" | "session";

// targetsOf lists what the rows become in a queue as the chosen kind.
export function targetsOf(rows: BulkRow[], as: QueueKind): string[] {
  return [
    ...new Set(
      rows
        .map((r) =>
          as === "trace"
            ? r.trace_id
            : as === "span"
              ? r.trace_id && r.span_id
                ? `${r.trace_id}/${r.span_id}`
                : undefined
              : as === "session"
                ? r.session_id
                : (r.root_request_id ?? r.request_id),
        )
        .filter((id): id is string => !!id),
    ),
  ];
}
