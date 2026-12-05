import type { Model } from "./api";

// models[].file_defaults: the console side of the alias's default
// file slice and media resolution on Gemini targets. The bounds mirror the
// server's validation, so a save is refused here before it is sent.
export type ModelFileDefaults = NonNullable<Model["file_defaults"]>;

export const fileResolutions = ["low", "medium", "high"] as const;
export const documentLayers = ["page_image", "page_text"] as const;
export const spreadsheetLayers = ["data", "formulas", "visual"] as const;
export const filePageBounds = { min: 1, max: 2000 };
export const fileSheetBounds = { min: 1, max: 10000 };
// An A1-style cell or range, such as B2 or A1:F200.
export const visibleCellsPattern =
  /^[A-Za-z]{1,3}[1-9][0-9]{0,6}(:[A-Za-z]{1,3}[1-9][0-9]{0,6})?$/;

const set = (n: number | undefined): n is number =>
  n !== undefined && !Number.isNaN(n);

// withFileDefaults stores the settings, or removes the block when nothing in
// it is set, so an untouched alias saves exactly as before (the server
// refuses an empty file_defaults object).
export function withFileDefaults(
  model: Model,
  defaults: ModelFileDefaults,
): Model {
  const next = { ...model };
  const kept: ModelFileDefaults = {};
  if (defaults.resolution) kept.resolution = defaults.resolution;
  if (set(defaults.start_page)) kept.start_page = defaults.start_page;
  if (set(defaults.end_page)) kept.end_page = defaults.end_page;
  if (defaults.document_layers?.length)
    kept.document_layers = defaults.document_layers;
  if (set(defaults.sheet_index)) kept.sheet_index = defaults.sheet_index;
  const cells = defaults.visible_cells?.trim();
  if (cells) kept.visible_cells = cells;
  if (defaults.spreadsheet_layers?.length)
    kept.spreadsheet_layers = defaults.spreadsheet_layers;
  if (Object.keys(kept).length) next.file_defaults = kept;
  else delete next.file_defaults;
  return next;
}

// toggledLayer adds or removes one layer and keeps the documented order, so
// the same choice always saves the same list.
export function toggledLayer<T extends string>(
  order: readonly T[],
  current: readonly T[] | undefined,
  layer: T,
  on: boolean,
): T[] {
  return order.filter((l) =>
    l === layer ? on : Boolean(current?.includes(l)),
  );
}

// A number field's text as the stored value: empty means not set.
export function numberFromText(text: string): number | undefined {
  return text.trim() === "" ? undefined : Number(text);
}

function within(n: number, bounds: { min: number; max: number }): boolean {
  return Number.isInteger(n) && n >= bounds.min && n <= bounds.max;
}

function layersProblem(
  label: string,
  order: readonly string[],
  layers: readonly string[] | undefined,
): string {
  if (!layers) return "";
  for (const [i, layer] of layers.entries()) {
    if (!order.includes(layer)) return `${label} must be ${order.join(" or ")}`;
    if (layers.indexOf(layer) !== i) return `${label} name each layer once`;
  }
  return "";
}

// fileDefaultsProblem is what the server would refuse, said before the save.
export function fileDefaultsProblem(model: Model): string {
  const d = model.file_defaults;
  if (!d) return "";
  if (model.auto_route || model.alias_of)
    return "File defaults are not allowed on an auto route or an alias of another model";
  if (
    d.resolution !== undefined &&
    !(fileResolutions as readonly string[]).includes(d.resolution)
  )
    return "File resolution must be low, medium or high";
  const pages = `${filePageBounds.min}-${filePageBounds.max}`;
  if (d.start_page !== undefined && !within(d.start_page, filePageBounds))
    return `First page must be a whole number from ${pages}`;
  if (d.end_page !== undefined && !within(d.end_page, filePageBounds))
    return `Last page must be a whole number from ${pages}`;
  if (
    d.start_page !== undefined &&
    d.end_page !== undefined &&
    d.end_page < d.start_page
  )
    return "Last page cannot be before the first page";
  const docs = layersProblem(
    "Document layers",
    documentLayers,
    d.document_layers,
  );
  if (docs) return docs;
  if (d.sheet_index !== undefined && !within(d.sheet_index, fileSheetBounds))
    return `Sheet must be a whole number from ${fileSheetBounds.min}-${fileSheetBounds.max}`;
  if (
    d.visible_cells !== undefined &&
    !visibleCellsPattern.test(d.visible_cells)
  )
    return "Visible cells must be a cell or a range such as A1:F200";
  const sheets = layersProblem(
    "Spreadsheet layers",
    spreadsheetLayers,
    d.spreadsheet_layers,
  );
  if (sheets) return sheets;
  if (
    d.resolution === undefined &&
    d.start_page === undefined &&
    d.end_page === undefined &&
    !d.document_layers?.length &&
    d.sheet_index === undefined &&
    d.visible_cells === undefined &&
    !d.spreadsheet_layers?.length
  )
    return "File defaults need at least one setting";
  return "";
}

// A stored default in one line, for the read-only file inputs view.
export function fileDefaultsSummary(d: ModelFileDefaults): string {
  const parts: string[] = [];
  if (d.resolution) parts.push(`${d.resolution} resolution`);
  if (d.start_page !== undefined || d.end_page !== undefined)
    parts.push(
      d.start_page !== undefined && d.end_page !== undefined
        ? `pages ${d.start_page}-${d.end_page}`
        : d.start_page !== undefined
          ? `from page ${d.start_page}`
          : `up to page ${d.end_page}`,
    );
  if (d.document_layers?.length)
    parts.push(`document layers ${d.document_layers.join(", ")}`);
  if (d.sheet_index !== undefined) parts.push(`sheet ${d.sheet_index}`);
  if (d.visible_cells) parts.push(`cells ${d.visible_cells}`);
  if (d.spreadsheet_layers?.length)
    parts.push(`spreadsheet layers ${d.spreadsheet_layers.join(", ")}`);
  return parts.join(" · ");
}
