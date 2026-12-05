// Request origin sub-kinds and links. A helper call is the
// gateway's own feature call, with a closed sub-kind; the origin filter
// offers each sub-kind as "helper:<kind>", sent as origin=helper and
// helper_kind=<kind>.

export const helperKinds = [
  "guardrail",
  "classifier",
  "summary",
  "ask_ai",
  "cache_embedding",
  "tool_search",
  "vector_store",
  "model_test",
] as const;

// ask_ai keeps its machine identifier; the product calls it m7 ai.
const helperKindLabels: Record<string, string> = {
  guardrail: "guardrail",
  classifier: "classifier",
  summary: "summary",
  ask_ai: "m7 ai",
  cache_embedding: "cache embedding",
  tool_search: "tool search",
  vector_store: "vector store",
  model_test: "model test",
  unspecified: "unspecified",
};

export function helperKindLabel(kind: string): string {
  return helperKindLabels[kind] ?? kind;
}

// originLabel names a row's origin, with the helper sub-kind when it has one.
export function originLabel(origin: string, helperKind?: string): string {
  return origin === "helper" && helperKind
    ? `helper · ${helperKindLabel(helperKind)}`
    : origin;
}

// originOptions are the filter's choices: every origin, each helper
// sub-kind right after helper.
export function originOptions(
  origins: readonly string[],
): { value: string; label: string }[] {
  const out: { value: string; label: string }[] = [];
  for (const origin of origins) {
    out.push({ value: origin, label: origin });
    if (origin === "helper")
      for (const kind of helperKinds)
        out.push({
          value: `helper:${kind}`,
          label: `helper · ${helperKindLabel(kind)}`,
        });
  }
  return out;
}

// setOriginQuery writes the filter's choice as origin and helper_kind, or
// throws for a value the filter does not offer.
export function setOriginQuery(
  q: URLSearchParams,
  value: string,
  origins: readonly string[],
) {
  const [origin, kind] = value.split(":", 2);
  if (
    !origins.includes(origin) ||
    (kind !== undefined &&
      (origin !== "helper" ||
        !(helperKinds as readonly string[]).includes(kind)))
  )
    throw new Error("Choose a valid origin");
  q.set("origin", origin);
  if (kind) q.set("helper_kind", kind);
}

// withHelperKinds lists each origin group with the helper sub-kinds right
// after helper, marked sub, for the Usage and Cost "by origin" panels.
export function withHelperKinds<T extends { name: string }>(
  byOrigin: T[] | undefined,
  byHelperKind: T[] | undefined,
): (T & { key: string; label: string; sub: boolean })[] {
  const out: (T & { key: string; label: string; sub: boolean })[] = [];
  for (const item of byOrigin ?? []) {
    out.push({ ...item, key: item.name, label: item.name, sub: false });
    if (item.name === "helper")
      for (const kind of byHelperKind ?? [])
        out.push({
          ...kind,
          key: `helper:${kind.name}`,
          label: helperKindLabel(kind.name),
          sub: true,
        });
  }
  return out;
}

// originRows are the Usage panel's rows: calls and their share of every
// call in the filter (a sub-kind's share is of the same total).
export function originRows(report: {
  by_origin?: { name: string; requests: number }[];
  by_helper_kind?: { name: string; requests: number }[];
}) {
  const total = (report.by_origin ?? []).reduce((n, i) => n + i.requests, 0);
  return withHelperKinds(report.by_origin, report.by_helper_kind).map(
    (item) => ({
      ...item,
      calls: item.requests,
      share: total ? (item.requests / total) * 100 : 0,
    }),
  );
}

// spendRows are the Cost panel's rows, helper sub-kinds after helper.
export function spendRows<T extends { name: string }>(data: {
  by_origin?: T[];
  by_helper_kind?: T[];
}) {
  return withHelperKinds(data.by_origin, data.by_helper_kind);
}
