// Categories of a categorical score config, typed as "kind, rude" or, with a
// number per label, "kind=1, curt=0.5, rude=0". Either
// every label has a number or none does.
export function parseCategories(text: string): {
  categories: string[];
  category_values?: number[];
} {
  const parts = text
    .split(",")
    .map((p) => p.trim())
    .filter(Boolean);
  const numbered = parts.filter((p) => p.includes("="));
  if (!numbered.length) return { categories: parts };
  if (numbered.length !== parts.length)
    throw new Error("Give every category a number, or none: kind=1, rude=0");
  const categories: string[] = [];
  const category_values: number[] = [];
  for (const p of parts) {
    const at = p.lastIndexOf("=");
    const label = p.slice(0, at).trim();
    const raw = p.slice(at + 1).trim();
    const value = Number(raw);
    if (!label || raw === "" || !Number.isFinite(value))
      throw new Error(`"${p}" is not label=number`);
    categories.push(label);
    category_values.push(value);
  }
  return { categories, category_values };
}

// The categories of a config as they were typed.
export function formatCategories(
  categories: string[] = [],
  values?: number[] | null,
) {
  return categories
    .map((c, i) =>
      values && values.length === categories.length ? `${c}=${values[i]}` : c,
    )
    .join(", ");
}
