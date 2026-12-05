// The query language in the console: the pure model of the
// query bar. The server parses and validates; this file only cuts a query
// into the parts a reader edits (chips), completes what is being typed
// from the field catalogue, and writes the request log's form filters as
// terms. Nothing here decides what a query matches.

export type QueryField = {
  name: string;
  type: string;
  values?: string[];
  scopes: string[];
  needs?: string;
  pattern?: string;
  help: string;
};

export type QueryCatalogue = {
  scope?: string;
  language?: "full" | "basic";
  fields: QueryField[];
  span_fields?: QueryField[];
  evaluation_fields: { name: string; help: string }[];
  syntax: string[];
  examples: string[];
  text_search?: {
    available: boolean;
    max_records: number;
    max_record_bytes: number;
  };
  limits?: Record<string, number>;
};

// catalogueOf fills the lists a response left out, so that a partial
// answer (an older server, a field list alone) draws a bar without them.
export function catalogueOf(raw: Partial<QueryCatalogue>): QueryCatalogue {
  return {
    ...raw,
    fields: raw.fields ?? [],
    span_fields: raw.span_fields ?? [],
    evaluation_fields: raw.evaluation_fields ?? [],
    syntax: raw.syntax ?? [],
    examples: raw.examples ?? [],
  };
}

const isSpace = (c: string) => /\s/.test(c);

// topParts cuts a query into the parts joined by AND at its top level: a
// term, a negated term or a parenthesized group. Quotes, (lists) and
// [ranges] are kept whole. A query with OR at the top level is one part,
// in parentheses, so that adding a term narrows all of it.
export function topParts(query: string): string[] {
  const words: string[] = [];
  let cur = "";
  let quoted = false;
  let depth = 0;
  for (const c of query) {
    if (c === '"') quoted = !quoted;
    else if (!quoted && (c === "(" || c === "[")) depth++;
    else if (!quoted && (c === ")" || c === "]"))
      depth = Math.max(0, depth - 1);
    if (!quoted && depth === 0 && isSpace(c)) {
      if (cur) words.push(cur);
      cur = "";
    } else cur += c;
  }
  if (cur) words.push(cur);
  if (words.some((w) => w.toUpperCase() === "OR")) {
    const whole = query.trim();
    return whole ? [`(${whole})`] : [];
  }
  const out: string[] = [];
  let not = false;
  for (const w of words) {
    const upper = w.toUpperCase();
    if (upper === "AND") continue;
    if (upper === "NOT") {
      not = !not;
      continue;
    }
    out.push(not ? `NOT ${w}` : w);
    not = false;
  }
  return out;
}

// partKind says how a chip shows a part.
export function partKind(part: string): "group" | "negated" | "text" | "term" {
  if (part.startsWith("(")) return "group";
  if (part.startsWith("-") || part.toUpperCase().startsWith("NOT "))
    return "negated";
  return /^[A-Za-z0-9_.-]+(:|>=|<=|>|<)/.test(part) ? "term" : "text";
}

// partPieces cuts a term into field, operator and value for a chip.
export function partPieces(part: string): {
  negated: boolean;
  field: string;
  op: string;
  value: string;
} {
  let rest = part;
  let negated = false;
  if (rest.startsWith("-")) {
    negated = true;
    rest = rest.slice(1);
  } else if (rest.toUpperCase().startsWith("NOT ")) {
    negated = true;
    rest = rest.slice(4).trim();
  }
  const m = /^([A-Za-z0-9_.-]+)(:|>=|<=|>|<)(.*)$/s.exec(rest);
  if (!m) return { negated, field: "", op: "", value: rest };
  return { negated, field: m[1], op: m[2], value: m[3] };
}

export type Completion = { label: string; insert: string; help: string };

// completions proposes what the word at the caret may become: field names
// (with child. and parent. where the scope reads them), the values of an
// enum or boolean field after its colon, and the joining words.
export function completions(
  draft: string,
  caret: number,
  cat: QueryCatalogue | null,
  scope: string,
): { from: number; to: number; options: Completion[] } {
  let from = caret;
  while (from > 0 && !isSpace(draft[from - 1]) && draft[from - 1] !== "(")
    from--;
  let to = caret;
  while (to < draft.length && !isSpace(draft[to]) && draft[to] !== ")") to++;
  const none = { from, to, options: [] as Completion[] };
  if (!cat) return none;
  let word = draft.slice(from, caret);
  let lead = "";
  if (word.startsWith("-")) {
    lead = "-";
    word = word.slice(1);
  }
  const full = cat.language !== "basic";
  const direct = cat.fields.filter((f) => f.scopes.includes(scope));
  const through = full ? (cat.span_fields ?? []) : [];
  const spans = cat.fields.filter((f) => f.scopes.includes("spans"));
  const colon = word.indexOf(":");
  if (colon >= 0) {
    // A value: the field's own values.
    let name = word.slice(0, colon).toLowerCase();
    const typed = word.slice(colon + 1).toLowerCase();
    let prefix = "";
    for (const rel of ["child.", "parent."])
      if (name.startsWith(rel)) {
        prefix = rel;
        name = name.slice(rel.length);
      }
    const field = [...direct, ...through, ...spans].find(
      (f) => f.name === name,
    );
    if (!field) return none;
    const values =
      field.type === "bool" ? ["true", "false"] : (field.values ?? []);
    return {
      from,
      to,
      options: values
        .filter((v) => v.startsWith(typed) && v !== typed)
        .slice(0, 12)
        .map((v) => ({
          label: `${prefix}${field.name}:${v}`,
          insert: `${lead}${prefix}${field.name}:${v} `,
          help: field.help,
        })),
    };
  }
  const typed = word.toLowerCase();
  const options: Completion[] = [];
  const seen = new Set<string>();
  const add = (label: string, insert: string, help: string) => {
    if (seen.has(label) || options.length >= 12) return;
    seen.add(label);
    options.push({ label, insert: lead + insert, help });
  };
  const offer = (list: QueryField[], prefix: string) => {
    for (const f of list) {
      const shown = prefix + (f.pattern ?? f.name);
      if (!shown.startsWith(typed) || !typed) continue;
      // A keyed field stops where its key is to be typed.
      const insert = f.pattern ? prefix + f.pattern.split("<")[0] : shown + ":";
      add(shown, insert, f.help);
    }
  };
  const keywords = () => {
    if (full && typed && from > 0)
      for (const kw of ["OR", "NOT", "AND"])
        if (kw.toLowerCase().startsWith(typed) && kw.toLowerCase() !== typed)
          add(kw, kw + " ", "Joins terms");
  };
  // Capitals ask for a joining word before a field of the same letters.
  if (/^[A-Z]+$/.test(word)) keywords();
  offer(direct, "");
  offer(through, "");
  if (full && (scope === "traces" || scope === "spans")) {
    if (typed.startsWith("child.")) offer(spans, "child.");
    if (scope === "spans" && typed.startsWith("parent."))
      offer(spans, "parent.");
    if (typed && "child.".startsWith(typed))
      add("child.", "child.", "A span of the trace, or a direct child span");
    if (scope === "spans" && typed && "parent.".startsWith(typed))
      add("parent.", "parent.", "The parent span");
  }
  for (const f of cat.evaluation_fields)
    if (typed && f.name.startsWith(typed))
      add(f.name, f.name.split("<")[0], f.help);
  keywords();
  return { from, to, options };
}

// applyCompletion replaces the word at the caret.
export function applyCompletion(
  draft: string,
  from: number,
  to: number,
  insert: string,
): { text: string; caret: number } {
  // A finished term brings its own space; a field waits for its value.
  const rest = insert.endsWith(" ")
    ? draft.slice(to).replace(/^\s+/, "")
    : draft.slice(to);
  const text = draft.slice(0, from) + insert + rest;
  return { text, caret: from + insert.length };
}

function quote(value: string): string {
  return /[\s"*()[\]]/.test(value) ||
    value === "" ||
    /^(or|and|to|not)$/i.test(value)
    ? `"${value.replace(/"/g, "")}"`
    : value;
}

// The request log's form filters and the term each one is. Both select
// the same rows: the server keeps reading the older parameters.
const logFilterFields: [string, string][] = [
  ["request_id", "request_id"],
  ["trace_id", "trace_id"],
  ["principal", "principal"],
  ["team", "team"],
  ["key_id", "key"],
  ["model", "model"],
  ["provider", "provider"],
  ["operation", "operation"],
  ["end_user", "end_user"],
  ["session_id", "session"],
  ["owner", "owner"],
];

// logFilterTerms lists the form filters that are set, each with the term
// it equals.
export function logFilterTerms(
  filters: Record<string, string | undefined>,
): { key: string; term: string }[] {
  const out: { key: string; term: string }[] = [];
  if (filters.status === "error" || filters.status === "success")
    out.push({
      key: "status",
      term: `status:${filters.status === "error" ? "error" : "ok"}`,
    });
  const code = (filters.status_code ?? "").trim();
  if (/^\d{3}$/.test(code))
    out.push({ key: "status_code", term: `http_status:${code}` });
  for (const [key, field] of logFilterFields) {
    const value = (filters[key] ?? "").trim();
    // An organization filter and a helper sub-kind have no single term.
    if (value && !(key === "team" && value.startsWith("org:")))
      out.push({ key, term: `${field}:${quote(value)}` });
  }
  const origin = (filters.origin ?? "").trim();
  if (origin && !origin.includes(":"))
    out.push({ key: "origin", term: `origin:${origin}` });
  return out;
}

// joinQuery adds terms to a query with AND.
export function joinQuery(query: string, terms: string[]): string {
  const parts = topParts(query);
  for (const t of terms) if (!parts.includes(t)) parts.push(t);
  return parts.join(" ");
}

// A saved view's definition (the server validates it).
export type ViewDefinition = {
  schema: 1;
  scope: "traces" | "spans" | "logs";
  query: string;
  range: string;
  from?: string;
  to?: string;
  lens?: string;
  columns?: string[];
  sort?: { field: string; order: "asc" | "desc" };
  facets?: string[];
  filters?: Record<string, string>;
  chart?: { metric: string; by: string; form?: string };
  // The trace explorer lists the gateway's own calls too.
  internal?: boolean;
};

export type SavedView = {
  id: string;
  surface: "traces" | "logs";
  name: string;
  description: string;
  owner: string;
  own: boolean;
  visibility: "private" | "team" | "organization";
  team?: string;
  organization?: string;
  definition: ViewDefinition;
  version: number;
  updated_at: string;
  default: boolean;
  // The default of the view's team or organization.
  shared_default?: boolean;
  can_edit: boolean;
  can_delete: boolean;
};

// defaultView picks the view a screen opens with: the reader's own
// default, else the default of one of their teams, else of their
// organization.
export function defaultView(views: SavedView[]): SavedView | undefined {
  return (
    views.find((v) => v.default) ??
    views.find((v) => v.shared_default && v.visibility === "team") ??
    views.find((v) => v.shared_default)
  );
}

// viewIDFromHash reads view=<id> from the page address: a link to a view.
export function viewIDFromHash(hash: string): string {
  const m = /[?&]view=(sv_[0-9a-f]{24})(?:&|$)/.exec(hash);
  return m ? m[1] : "";
}

// A preset is a ready-made question a screen offers beside saved views.
export type ViewPreset = { name: string; query: string; hint: string };

// viewGroups orders views for the menu: the reader's own, then each
// team's, then the organization's; a search keeps the names that hold it.
export function viewGroups(
  views: SavedView[],
  search: string,
): { title: string; views: SavedView[] }[] {
  const needle = search.trim().toLowerCase();
  const kept = views.filter(
    (v) =>
      !needle ||
      v.name.toLowerCase().includes(needle) ||
      v.definition.query.toLowerCase().includes(needle),
  );
  const groups: { title: string; views: SavedView[] }[] = [
    { title: "Mine", views: kept.filter((v) => v.visibility === "private") },
    { title: "Team", views: kept.filter((v) => v.visibility === "team") },
    {
      title: "Organization",
      views: kept.filter((v) => v.visibility === "organization"),
    },
  ];
  return groups.filter((g) => g.views.length > 0);
}
