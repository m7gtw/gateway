// Helpers of the shared list view (ListView.tsx): the per-viewer
// preferences kept in the browser, CSV export and the page range. Kept
// apart from the component so node tests can run them.

export const pageSizes = [25, 50, 100] as const;

export type SavedView = {
  name: string;
  hidden: string[];
  filters: Record<string, string>;
  pageSize: number;
};

export type ListPrefs = {
  hidden?: string[];
  pageSize?: number;
  views?: SavedView[];
};

const maxViews = 20;
const maxName = 40;

// The key names the viewer and the list, so two people sharing a browser
// profile, or two lists, never read each other's preferences.
export function prefsKey(viewer: string, list: string): string {
  return `m7gtw.list.v1.${viewer || "anonymous"}.${list}`;
}

const strings = (v: unknown, max = 64) =>
  Array.isArray(v)
    ? v.filter((x): x is string => typeof x === "string").slice(0, max)
    : [];

function filtersOf(v: unknown): Record<string, string> {
  if (!v || typeof v !== "object" || Array.isArray(v)) return {};
  const out: Record<string, string> = {};
  for (const [k, x] of Object.entries(v).slice(0, 16))
    if (typeof x === "string" && x.length <= 200) out[k] = x;
  return out;
}

const sizeOf = (v: unknown) =>
  pageSizes.includes(v as (typeof pageSizes)[number])
    ? (v as number)
    : undefined;

// parsePrefs accepts only the shape this file writes: anything else (an
// older version, a hand edit) reads as no preference.
export function parsePrefs(raw: string | null): ListPrefs {
  if (!raw) return {};
  let v: unknown;
  try {
    v = JSON.parse(raw);
  } catch {
    return {};
  }
  if (!v || typeof v !== "object" || Array.isArray(v)) return {};
  const o = v as Record<string, unknown>;
  const views = Array.isArray(o.views)
    ? o.views
        .filter(
          (x): x is Record<string, unknown> =>
            !!x &&
            typeof x === "object" &&
            typeof (x as { name?: unknown }).name === "string",
        )
        .slice(0, maxViews)
        .map((x) => ({
          name: String(x.name).slice(0, maxName),
          hidden: strings(x.hidden),
          filters: filtersOf(x.filters),
          pageSize: sizeOf(x.pageSize) ?? pageSizes[0],
        }))
    : [];
  // No saved column choice keeps each list's default columns.
  return {
    ...(Array.isArray(o.hidden) ? { hidden: strings(o.hidden) } : {}),
    pageSize: sizeOf(o.pageSize),
    views,
  };
}

// Browser storage can be missing or refuse (private window, blocked site
// data): the list then works without remembering.
export function readPrefs(key: string): ListPrefs {
  try {
    return parsePrefs(window.localStorage.getItem(key));
  } catch {
    return {};
  }
}

export function writePrefs(key: string, prefs: ListPrefs): void {
  try {
    window.localStorage.setItem(key, JSON.stringify(prefs));
  } catch {
    // Not remembered; nothing else depends on it.
  }
}

// saveView adds or replaces a named view; names are trimmed and compared
// without case.
export function saveView(views: SavedView[], view: SavedView): SavedView[] {
  const name = view.name.trim().slice(0, maxName);
  if (!name) return views;
  const rest = views.filter((v) => v.name.toLowerCase() !== name.toLowerCase());
  return [...rest, { ...view, name }].slice(-maxViews);
}

// csvField quotes a value for RFC 4180. A text that a spreadsheet would run
// as a formula (= + - @, tab, carriage return) gets a leading apostrophe;
// a number keeps its exact digits, a negative one included.
export function csvField(value: unknown): string {
  if (value === null || value === undefined) return "";
  let text = String(value);
  const numeric = /^-?\d+(\.\d+)?(e[+-]?\d+)?$/i.test(text);
  if (!numeric && /^[=+\-@\t\r]/.test(text)) text = "'" + text;
  return /[",\r\n]/.test(text) || text !== text.trim()
    ? `"${text.replaceAll('"', '""')}"`
    : text;
}

export function toCSV(
  header: string[],
  rows: (string | number | null | undefined)[][],
): string {
  return [header, ...rows].map((r) => r.map(csvField).join(",")).join("\r\n");
}

// pageLabel is "a–b of n" for the rows shown.
export function pageLabel(offset: number, shown: number, total: number) {
  if (!total || !shown) return `0 of ${total}`;
  return `${offset + 1}–${offset + shown} of ${total}`;
}
