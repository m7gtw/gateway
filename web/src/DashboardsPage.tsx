import { Modal } from "./Modal";
import { RowMenu } from "./RowMenu";
import { useTeamNames } from "./teamNames";
import { PageTitle } from "./PageTitle";
import { Help, More } from "./Help";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  History,
  Link2,
  OctagonAlert,
  Pencil,
  Plus,
  RefreshCw,
  Trash2,
  Unlink,
  Copy,
  Library as LibraryIcon,
  X,
} from "lucide-react";
import { api, type Config } from "./api";
import { localTime } from "./format";
import { parseComment } from "./commentMarkdown";
import { MentionText } from "./mentions";
import { DashboardChart } from "./DashboardChart";
import { DashboardTable } from "./DashboardTable";
import { DashboardLibrary } from "./DashboardLibrary";
import { mayLeave, setUnsavedGuard } from "./unsavedGuard";
import {
  clean,
  emptyDefinition,
  failureText,
  figure,
  groupsNote,
  label,
  move,
  newWidget,
  newWidgetID,
  parseRoute,
  problems,
  ranges,
  resized,
  sizeForWidth,
  content,
  moveTo,
  resource,
  retype,
  routeHash,
  sameDefinition,
  scopeNote,
  sharedWith,
  sizes,
  widgetTypes,
  type Dashboard,
  type DashboardAccess,
  type DashboardPage,
  type DashboardSettings,
  type DashboardVersion,
  type Definition,
  type Route,
  type Visibility,
  type Library,
  type LibraryWidget,
  type WidgetSize,
  type Widget,
  type WidgetData,
} from "./dashboards.ts";
import "./dashboards.css";

type Failure = { status: number; code: string; message: string };

function failureOf(e: unknown): Failure {
  const err = e as Error & {
    status?: number;
    body?: { error?: { code?: string } };
  };
  return {
    status: err.status ?? 0,
    code: err.body?.error?.code ?? "",
    message: err.message,
  };
}

type Placement = { visibility: Visibility; team: string; organization: string };

function placementBody(p: Placement) {
  return {
    visibility: p.visibility,
    ...(p.visibility === "team" ? { team: p.team } : {}),
    ...(p.visibility === "organization"
      ? { organization: p.organization }
      : {}),
  };
}

// A Markdown note: headings on their own lines, and everything else as the
// comment renderer reads it (lists, code, bold, italic, http links). It
// renders React elements, never HTML, so a note cannot inject markup.
function Note({ text }: { text: string }) {
  const parts: { heading: number; text: string }[] = [];
  let fenced = false;
  for (const line of text.split("\n")) {
    if (/^\s*```/.test(line)) fenced = !fenced;
    const m = fenced ? null : /^(#{1,3})\s+(.+)$/.exec(line);
    const last = parts[parts.length - 1];
    if (m) parts.push({ heading: m[1].length, text: m[2] });
    else if (last && !last.heading) last.text += "\n" + line;
    else parts.push({ heading: 0, text: line });
  }
  return (
    <div className="dash-note">
      {parts.map((p, i) =>
        p.heading === 1 ? (
          <h3 key={i}>{p.text}</h3>
        ) : p.heading === 2 ? (
          <h4 key={i}>{p.text}</h4>
        ) : p.heading === 3 ? (
          <h5 key={i}>{p.text}</h5>
        ) : parseComment(p.text).length ? (
          <MentionText key={i} content={p.text} />
        ) : null,
      )}
    </div>
  );
}

// WidgetBody draws a widget's answer, its refusal or its wait. Each widget
// loads by itself: a slow or refused one never holds the others back.
function WidgetBody({
  widget,
  loadKey,
  load,
}: {
  widget: Widget;
  // Changes when the answer must be read again.
  loadKey: string;
  load: (() => Promise<WidgetData>) | null;
}) {
  const [data, setData] = useState<WidgetData | null>(null);
  const [failure, setFailure] = useState<Failure | null>(null);
  const [loading, setLoading] = useState(false);
  const request = useRef(0);
  const loader = useRef(load);
  loader.current = load;
  useEffect(() => {
    if (widget.type === "markdown" || !loader.current) return;
    const id = ++request.current;
    setLoading(true);
    loader
      .current()
      .then((d) => {
        if (id !== request.current) return;
        setData(d);
        setFailure(null);
      })
      .catch((e) => {
        if (id !== request.current) return;
        setFailure(failureOf(e));
      })
      .finally(() => {
        if (id === request.current) setLoading(false);
      });
  }, [loadKey, widget.type]);
  if (widget.type === "markdown")
    return widget.text?.trim() ? (
      <Note text={widget.text} />
    ) : (
      <p className="dash-chart-empty">Write the note to see it here.</p>
    );
  if (!load)
    return (
      <p className="dash-chart-empty">
        Complete the widget to see its preview.
      </p>
    );
  if (failure) {
    const f = failureText(failure.status, failure.code, failure.message);
    return (
      <div className={`dash-problem ${f.tone}`} role="status">
        {f.tone === "error" ? (
          <OctagonAlert size={18} aria-hidden="true" />
        ) : (
          <AlertTriangle size={18} aria-hidden="true" />
        )}
        <div>
          <strong>{f.title}</strong>
          <p>{f.text}</p>
        </div>
      </div>
    );
  }
  if (!data)
    return (
      <p className="dash-chart-empty" aria-live="polite">
        {loading ? "Loading…" : ""}
      </p>
    );
  const note = groupsNote(data);
  return (
    <div className={loading ? "dash-body refreshing" : "dash-body"}>
      {data.type === "table" ? (
        <DashboardTable data={data} title={widget.title} />
      ) : data.type === "single_metric" ? (
        <div className="dash-figure">
          <strong>{figure(data.value, data.unit, true)}</strong>
          <span>{label(data.metric)}</span>
        </div>
      ) : (
        <DashboardChart
          data={data}
          form={widget.chart === "bar" ? "bar" : "line"}
          label={widget.title}
        />
      )}
      {note && <p className="dash-widget-note">{note}</p>}
    </div>
  );
}

// What the builder lets a widget's frame do: be dragged to another place
// and be resized by its right edge. The arrows and the size in the widget
// form do the same from a keyboard or a touch screen.
type FrameEdit = {
  dragging: string;
  onDragStart: (id: string) => void;
  onDrop: (target: string) => void;
  onDragEnd: () => void;
  onResize: (size: WidgetSize) => void;
};

function WidgetFrame({
  widget,
  children,
  tools,
  badge,
  edit,
}: {
  widget: Widget;
  children: React.ReactNode;
  tools?: React.ReactNode;
  badge?: string;
  edit?: FrameEdit;
}) {
  const frame = useRef<HTMLElement>(null);
  const [over, setOver] = useState(false);
  const size = widget.size ?? "medium";
  return (
    <section
      ref={frame}
      className={`panel dash-widget dash-size-${size}${over ? " dash-drop" : ""}${edit?.dragging === widget.id ? " dash-dragging" : ""}`}
      aria-label={widget.title}
      data-widget={widget.id}
      onDragOver={
        edit && edit.dragging && edit.dragging !== widget.id
          ? (e) => {
              e.preventDefault();
              setOver(true);
            }
          : undefined
      }
      onDragLeave={edit ? () => setOver(false) : undefined}
      onDrop={
        edit
          ? (e) => {
              e.preventDefault();
              setOver(false);
              edit.onDrop(widget.id);
            }
          : undefined
      }
    >
      <header
        className={edit ? "dash-widget-head dash-grab" : "dash-widget-head"}
        draggable={!!edit}
        onDragStart={
          edit
            ? (e) => {
                e.dataTransfer.effectAllowed = "move";
                e.dataTransfer.setData("text/plain", widget.id);
                edit.onDragStart(widget.id);
              }
            : undefined
        }
        onDragEnd={edit?.onDragEnd}
      >
        <div>
          <h3>{widget.title}</h3>
          {badge && <span className="dash-badge">{badge}</span>}
          {widget.description && <p>{widget.description}</p>}
        </div>
        {tools && <div className="dash-widget-tools">{tools}</div>}
      </header>
      {children}
      {edit && (
        <button
          type="button"
          className="dash-resize"
          aria-label={`Resize ${widget.title}: ${size}. Drag, or use the left and right arrow keys`}
          title="Drag to resize"
          onKeyDown={(e) => {
            if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
            e.preventDefault();
            edit.onResize(resized(size, e.key === "ArrowRight" ? 1 : -1));
          }}
          onPointerDown={(e) => {
            const el = frame.current;
            const grid = el?.parentElement;
            if (!el || !grid) return;
            e.preventDefault();
            const handle = e.currentTarget;
            handle.setPointerCapture(e.pointerId);
            const left = el.getBoundingClientRect().left;
            const width = grid.getBoundingClientRect().width;
            const move = (m: PointerEvent) =>
              edit.onResize(sizeForWidth((m.clientX - left) / width));
            const up = () => {
              handle.removeEventListener("pointermove", move);
              handle.removeEventListener("pointerup", up);
              handle.removeEventListener("pointercancel", up);
            };
            handle.addEventListener("pointermove", move);
            handle.addEventListener("pointerup", up);
            handle.addEventListener("pointercancel", up);
          }}
        />
      )}
    </section>
  );
}

// The dimension picker: the gateway's dimensions and, with usage tags on,
// a tag by its name. sep is ":" for a breakdown and "." for a filter.
function DimensionField({
  value,
  onChange,
  options,
  tags,
  sep,
  name,
  none,
}: {
  value: string;
  onChange: (v: string) => void;
  options: string[];
  tags: boolean;
  sep: ":" | ".";
  name: string;
  none?: string;
}) {
  const prefix = `tag${sep}`;
  const isTag = value.startsWith(prefix);
  // A value this gateway no longer offers stays selectable, so opening a
  // widget never silently changes it.
  const all =
    value && !isTag && !options.includes(value) ? [...options, value] : options;
  return (
    <>
      <select
        aria-label={name}
        value={isTag ? prefix : value}
        onChange={(e) => onChange(e.target.value)}
      >
        {none !== undefined && <option value="">{none}</option>}
        {none === undefined && !value && <option value="">Choose…</option>}
        {all.map((d) => (
          <option key={d} value={d}>
            {label(d)}
          </option>
        ))}
        {tags && <option value={prefix}>Usage tag…</option>}
      </select>
      {isTag && (
        <input
          type="text"
          aria-label={`${name}: tag name`}
          placeholder="Tag name"
          maxLength={64}
          value={value.slice(prefix.length)}
          onChange={(e) => onChange(prefix + e.target.value.trim())}
        />
      )}
    </>
  );
}

type FilterRow = { name: string; values: string };

function WidgetEditor({
  initial,
  isNew,
  settings,
  placement,
  range,
  timezone,
  csrf,
  onSave,
  onSaveToLibrary,
  libraryEntry,
  onClose,
}: {
  initial: Widget;
  isNew: boolean;
  settings: DashboardSettings | null;
  placement: Placement;
  range: string;
  timezone: string;
  csrf: string;
  // Resolves to a message when the widget could not be kept.
  onSave: (w: Widget) => void | Promise<string | void>;
  // Keeps the widget in the library and links it; absent where the
  // session may not, or the widget is already the library's.
  onSaveToLibrary?: (w: Widget) => Promise<string | void>;
  // The widget being edited is the library's own.
  libraryEntry?: boolean;
  onClose: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState("");
  // A library widget is edited as what it shows: the link is the
  // dashboard's, and the caller knows it.
  const [widget, setWidget] = useState<Widget>(() => ({
    ...initial,
    library: undefined,
  }));
  const [rows, setRows] = useState<FilterRow[]>(() =>
    Object.entries(initial.filters ?? {}).map(([name, values]) => ({
      name,
      values: values.join(", "),
    })),
  );
  const [shown, setShown] = useState<Widget | null>(null);
  const [tried, setTried] = useState(false);
  const set = (patch: Partial<Widget>) =>
    setWidget((w) => ({ ...w, ...patch }));
  const usage = settings?.widget.usage;
  const traces = settings?.widget.traces;
  const evaluation =
    widget.source === "experiments" ||
    !!usage?.evaluation_metrics.includes(
      widget.metric ?? widget.metrics?.[0] ?? "",
    );
  const dimensions = useMemo(
    () => [
      // One read answers requests or results: a result has no valuation,
      // and a request none of a result's own dimensions.
      ...(usage?.dimensions ?? []).filter(
        (d) => !evaluation || d !== "pricing_status",
      ),
      ...(evaluation ? (usage?.evaluation_dimensions ?? []) : []),
    ],
    [usage, evaluation],
  );
  // The widget as it would be saved, with the filter rows as they stand.
  const draft = useMemo(() => {
    const filters: Record<string, string[]> = {};
    for (const r of rows) filters[r.name] = r.values.split(",");
    return {
      ...widget,
      filters: widget.source !== "traces" ? filters : undefined,
    };
  }, [widget, rows]);
  const issues = problems(draft);
  const sent = useMemo(() => clean(draft), [draft]);
  const key = JSON.stringify(sent);
  // The preview follows the form a moment after the last change.
  useEffect(() => {
    if (issues.length) {
      setShown(null);
      return;
    }
    const timer = window.setTimeout(() => setShown(sent), 450);
    return () => window.clearTimeout(timer);
    // key stands for sent and issues.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);
  const load = useMemo(
    () =>
      shown && shown.type !== "markdown"
        ? () =>
            api<WidgetData>(
              "/dashboards/preview",
              {
                method: "POST",
                body: JSON.stringify({
                  widget: shown,
                  ...placementBody(placement),
                  range,
                  ...(timezone ? { timezone } : {}),
                }),
              },
              csrf,
            )
        : null,
    [shown, placement, range, timezone, csrf],
  );
  // Escape closes an untouched editor. Explicit close controls can discard changes.
  const touched =
    key !== JSON.stringify(clean({ ...initial, library: undefined }));
  const data = widget.type !== "markdown";
  const metrics =
    widget.source === "traces"
      ? (traces?.metrics ?? [])
      : widget.source === "experiments"
        ? (usage?.evaluation_metrics ?? [])
        : [...(usage?.metrics ?? []), ...(usage?.evaluation_metrics ?? [])];
  const columnsOf = widget.metrics ?? [];
  const act = async (run: (w: Widget) => void | Promise<string | void>) => {
    setTried(true);
    if (issues.length) return;
    setBusy(true);
    setFailed("");
    try {
      const message = await run(sent);
      if (message) setFailed(message);
    } finally {
      setBusy(false);
    }
  };
  const metricOptions =
    widget.metric && !metrics.includes(widget.metric)
      ? [...metrics, widget.metric]
      : metrics;
  return (
    <Modal
      title={
        libraryEntry
          ? "Edit library widget"
          : isNew
            ? "Add widget"
            : "Edit widget"
      }
      onClose={onClose}
      busy={busy}
      preventEscape={touched}
      wide
    >
      <form
        className="dash-editor"
        onSubmit={(e) => {
          e.preventDefault();
          void act(onSave);
        }}
      >
        <div className="dash-editor-body">
          <div className="dash-editor-form">
            <fieldset className="dash-types">
              <legend>Widget type</legend>
              {widgetTypes.map((t) => (
                <label
                  key={t.id}
                  className={widget.type === t.id ? "selected" : ""}
                >
                  <input
                    type="radio"
                    name="widget-type"
                    value={t.id}
                    checked={widget.type === t.id}
                    onChange={() => {
                      setWidget((w) => retype(w, t.id));
                    }}
                  />
                  <strong>{t.label}</strong>
                  <small>{t.help}</small>
                </label>
              ))}
            </fieldset>
            {data ? (
              <div className="dash-form-grid">
                <label>
                  <span>Data</span>
                  <select
                    aria-label="Data"
                    value={widget.source ?? "usage"}
                    onChange={(e) => {
                      setWidget((w) =>
                        resource(
                          w,
                          e.target.value as "usage" | "traces" | "experiments",
                        ),
                      );
                      setRows([]);
                    }}
                  >
                    <option value="usage">Usage metrics</option>
                    {(settings?.widget.experiments ||
                      widget.source === "experiments") && (
                      <option value="experiments">Experiment results</option>
                    )}
                    {(traces?.available || widget.source === "traces") && (
                      <option value="traces">Traces, by a query</option>
                    )}
                  </select>
                </label>
                {widget.type === "table" && widget.source !== "traces" ? (
                  <div className="dash-form-wide dash-columns">
                    <span>Columns</span>
                    <ul aria-label="Columns">
                      {columnsOf.map((m) => (
                        <li key={m}>
                          {label(m)}
                          <button
                            type="button"
                            className="icon-button"
                            aria-label={`Remove the column ${label(m)}`}
                            title="Remove this column"
                            onClick={() =>
                              set({ metrics: columnsOf.filter((x) => x !== m) })
                            }
                          >
                            <X size={14} />
                          </button>
                        </li>
                      ))}
                    </ul>
                    {columnsOf.length < 6 && (
                      <select
                        aria-label="Add a column"
                        value=""
                        onChange={(e) =>
                          e.target.value &&
                          set({ metrics: [...columnsOf, e.target.value] })
                        }
                      >
                        <option value="">Add a column…</option>
                        {metrics
                          .filter(
                            (m) =>
                              !columnsOf.includes(m) &&
                              // One table counts requests or results.
                              (!columnsOf.length ||
                                !!usage?.evaluation_metrics.includes(m) ===
                                  !!usage?.evaluation_metrics.includes(
                                    columnsOf[0],
                                  )),
                          )
                          .map((m) => (
                            <option key={m} value={m}>
                              {label(m)}
                            </option>
                          ))}
                      </select>
                    )}
                  </div>
                ) : (
                  <label>
                    <span>Metric</span>
                    <select
                      aria-label="Metric"
                      value={widget.metric ?? ""}
                      onChange={(e) => set({ metric: e.target.value })}
                    >
                      {metricOptions.map((m) => (
                        <option key={m} value={m}>
                          {label(m)}
                        </option>
                      ))}
                    </select>
                  </label>
                )}
                {widget.source === "traces" && (
                  <>
                    <label>
                      <span>Rows</span>
                      <select
                        aria-label="Rows"
                        value={widget.scope ?? "traces"}
                        onChange={(e) =>
                          set({ scope: e.target.value as "traces" | "spans" })
                        }
                      >
                        <option value="traces">Traces</option>
                        <option value="spans">Spans</option>
                      </select>
                    </label>
                    <label className="dash-form-wide">
                      <span>Query (empty reads every row)</span>
                      <input
                        type="text"
                        aria-label="Query"
                        maxLength={4096}
                        placeholder="status:error model:chat*"
                        value={widget.query ?? ""}
                        onChange={(e) => set({ query: e.target.value })}
                      />
                      <small>
                        The query language of the Traces screen
                        {traces?.query_language
                          ? "."
                          : ": terms side by side; OR, NOT and groups need the trace_query feature."}
                      </small>
                    </label>
                  </>
                )}
                {widget.type === "table" && (
                  <>
                    <label>
                      <span>One row per</span>
                      {widget.source === "traces" ? (
                        <select
                          aria-label="One row per"
                          value={widget.group_by ?? ""}
                          onChange={(e) => set({ group_by: e.target.value })}
                        >
                          {(traces?.group_by ?? []).map((g) => (
                            <option key={g} value={g}>
                              {label(g)}
                            </option>
                          ))}
                        </select>
                      ) : (
                        <DimensionField
                          name="One row per"
                          value={widget.group_by ?? ""}
                          onChange={(v) => set({ group_by: v })}
                          options={dimensions}
                          tags={!!usage?.tags}
                          sep=":"
                        />
                      )}
                    </label>
                    <label>
                      <span>Rows at most</span>
                      <select
                        aria-label="Rows at most"
                        value={String(widget.limit ?? 10)}
                        onChange={(e) => set({ limit: Number(e.target.value) })}
                      >
                        {(widget.source === "traces"
                          ? [5, 8]
                          : [5, 10, 20, 50]
                        ).map((n) => (
                          <option key={n} value={n}>
                            {n}
                          </option>
                        ))}
                      </select>
                    </label>
                  </>
                )}
                {widget.type === "time_series" && (
                  <>
                    <label>
                      <span>Group by</span>
                      {widget.source === "traces" ? (
                        <select
                          aria-label="Group by"
                          value={widget.group_by ?? ""}
                          onChange={(e) => set({ group_by: e.target.value })}
                        >
                          <option value="">No breakdown</option>
                          {(traces?.group_by ?? []).map((g) => (
                            <option key={g} value={g}>
                              {label(g)}
                            </option>
                          ))}
                        </select>
                      ) : (
                        <DimensionField
                          name="Group by"
                          value={widget.group_by ?? ""}
                          onChange={(v) => set({ group_by: v })}
                          options={dimensions}
                          tags={!!usage?.tags}
                          sep=":"
                          none="No breakdown"
                        />
                      )}
                    </label>
                    <label>
                      <span>Chart</span>
                      <select
                        aria-label="Chart"
                        value={widget.chart ?? "line"}
                        onChange={(e) =>
                          set({ chart: e.target.value as "line" | "bar" })
                        }
                      >
                        <option value="line">Line chart</option>
                        <option value="bar">Bar chart</option>
                      </select>
                    </label>
                    {widget.source !== "traces" && (
                      <label>
                        <span>Interval</span>
                        <select
                          aria-label="Interval"
                          value={widget.bucket ?? ""}
                          onChange={(e) => set({ bucket: e.target.value })}
                        >
                          <option value="">Follows the range</option>
                          {["minute", "hour", "day", "week", "month"].map(
                            (b) => (
                              <option key={b} value={b}>
                                {label(b)}
                              </option>
                            ),
                          )}
                        </select>
                      </label>
                    )}
                  </>
                )}
                {widget.source !== "traces" && (
                  <div className="dash-form-wide dash-filters">
                    <span>Filters</span>
                    {rows.map((r, i) => (
                      <div className="dash-filter-row" key={i}>
                        <div className="dash-filter-dimension">
                          <DimensionField
                            name={`Filter ${i + 1}`}
                            value={r.name}
                            onChange={(v) =>
                              setRows((all) =>
                                all.map((x, j) =>
                                  j === i ? { ...x, name: v } : x,
                                ),
                              )
                            }
                            options={dimensions}
                            tags={!!usage?.tags}
                            sep="."
                          />
                        </div>
                        <input
                          type="text"
                          aria-label={`Filter ${i + 1}: values`}
                          placeholder="One value, or several with commas"
                          value={r.values}
                          onChange={(e) =>
                            setRows((all) =>
                              all.map((x, j) =>
                                j === i ? { ...x, values: e.target.value } : x,
                              ),
                            )
                          }
                        />
                        <button
                          type="button"
                          className="icon-button"
                          aria-label={`Remove filter ${i + 1}`}
                          title="Remove this filter"
                          onClick={() =>
                            setRows((all) => all.filter((_, j) => j !== i))
                          }
                        >
                          <X size={16} />
                        </button>
                      </div>
                    ))}
                    {rows.length < 8 && (
                      <button
                        type="button"
                        className="text-button"
                        onClick={() =>
                          setRows((all) => [...all, { name: "", values: "" }])
                        }
                      >
                        Add a filter
                      </button>
                    )}
                  </div>
                )}
              </div>
            ) : (
              <label className="dash-form-wide dash-markdown-field">
                <span>Note (Markdown)</span>
                <textarea
                  aria-label="Note"
                  rows={9}
                  maxLength={4000}
                  placeholder={
                    "# Heading\nA paragraph with **bold**, `code` and a [link](https://example.com).\n- a list item"
                  }
                  value={widget.text ?? ""}
                  onChange={(e) => set({ text: e.target.value })}
                />
                <small>
                  Headings (#, ##, ###), lists, **bold**, *italic*, `code`,
                  fenced code and http links.
                </small>
              </label>
            )}
            <label className="dash-size-field">
              <span>Size</span>
              <select
                aria-label="Size"
                value={widget.size ?? "medium"}
                onChange={(e) =>
                  set({ size: e.target.value as Widget["size"] })
                }
              >
                {sizes.map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.label}
                  </option>
                ))}
              </select>
            </label>
          </div>
          <div className="dash-preview" aria-label="Widget preview">
            <span className="dash-preview-label">Widget preview</span>
            <div className="dash-preview-card">
              <input
                type="text"
                className="dash-preview-title"
                aria-label="Widget title"
                placeholder="Widget title"
                maxLength={80}
                value={widget.title}
                onChange={(e) => set({ title: e.target.value })}
              />
              <input
                type="text"
                className="dash-preview-description"
                aria-label="Widget description"
                placeholder="Add a description"
                maxLength={300}
                value={widget.description ?? ""}
                onChange={(e) => set({ description: e.target.value })}
              />
              <WidgetBody
                widget={shown ?? draft}
                loadKey={JSON.stringify([shown, placement, range, timezone])}
                load={load}
              />
            </div>
            <p className="dash-widget-note">{scopeNote(placement)}</p>
          </div>
        </div>
        {tried && issues.length > 0 && (
          <ul className="dash-issues" role="alert">
            {issues.map((i) => (
              <li key={i}>{i}</li>
            ))}
          </ul>
        )}
        {failed && (
          <p className="dash-inline-error" role="alert">
            {failed}
          </p>
        )}
        {libraryEntry && (
          <p className="dash-widget-note">
            This widget is in the library: saving it changes every dashboard
            that links it, at once.
          </p>
        )}
        <footer className="dash-editor-foot">
          <button type="button" className="secondary" onClick={onClose}>
            Cancel
          </button>
          {onSaveToLibrary && (
            <button
              type="button"
              className="secondary"
              disabled={busy}
              title="Keep this widget in the library, so other dashboards can link it and one change reaches them all"
              onClick={() => void act(onSaveToLibrary)}
            >
              Save to library
            </button>
          )}
          <button type="submit" className="primary" disabled={busy}>
            {libraryEntry
              ? "Save library widget"
              : isNew
                ? "Add widget"
                : "Update widget"}
          </button>
        </footer>
      </form>
    </Modal>
  );
}

// Where a dashboard lives: the owner alone, a team or an organization,
// limited to what the session may share with.
function PlacementFields({
  value,
  onChange,
  access,
  own,
}: {
  value: Placement;
  onChange: (p: Placement) => void;
  access: DashboardAccess | null;
  // Only its author makes a dashboard private.
  own: boolean;
}) {
  const teams = access?.share_teams ?? [];
  const shareTeam = !!access && (access.share_all || teams.length > 0);
  const shareOrganization =
    !!access &&
    access.organizations &&
    (access.share_all || !!access.share_organization);
  return (
    <>
      <label>
        <span>Shared with</span>
        <select
          aria-label="Shared with"
          value={value.visibility}
          onChange={(e) => {
            const visibility = e.target.value as Visibility;
            onChange({
              visibility,
              team: visibility === "team" ? value.team || teams[0] || "" : "",
              organization:
                visibility === "organization"
                  ? value.organization || access?.share_organization || ""
                  : "",
            });
          }}
        >
          {(own || value.visibility === "private") && (
            <option value="private">Only me</option>
          )}
          {(shareTeam || value.visibility === "team") && (
            <option value="team">A team</option>
          )}
          {(shareOrganization || value.visibility === "organization") && (
            <option value="organization">An organization</option>
          )}
        </select>
      </label>
      {value.visibility === "team" && (
        <label>
          <span>Team</span>
          {teams.length > 0 && !access?.share_all ? (
            <select
              aria-label="Team"
              value={value.team}
              onChange={(e) => onChange({ ...value, team: e.target.value })}
            >
              {(teams.includes(value.team) || !value.team
                ? teams
                : [value.team, ...teams]
              ).map((t) => (
                <option key={t} value={t}>
                  {t}
                </option>
              ))}
            </select>
          ) : (
            <input
              type="text"
              aria-label="Team"
              placeholder="Team ID"
              maxLength={256}
              value={value.team}
              onChange={(e) =>
                onChange({ ...value, team: e.target.value.trim() })
              }
            />
          )}
        </label>
      )}
      {value.visibility === "organization" && (
        <label>
          <span>Organization</span>
          <input
            type="text"
            aria-label="Organization"
            placeholder="Organization ID"
            maxLength={256}
            readOnly={!access?.share_all}
            value={value.organization}
            onChange={(e) =>
              onChange({ ...value, organization: e.target.value.trim() })
            }
          />
        </label>
      )}
    </>
  );
}

function Versions({
  dashboard,
  viewing,
  csrf,
  onView,
  onRestored,
  onClose,
}: {
  dashboard: Dashboard;
  viewing: number;
  csrf: string;
  onView: (v: DashboardVersion | null) => void;
  onRestored: (d: Dashboard) => void;
  onClose: () => void;
}) {
  const [items, setItems] = useState<DashboardVersion[] | null>(null);
  const [kept, setKept] = useState(0);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [confirm, setConfirm] = useState(0);
  useEffect(() => {
    let live = true;
    api<{ items: DashboardVersion[]; kept: number }>(
      `/dashboards/${dashboard.id}/versions`,
    )
      .then((r) => {
        if (!live) return;
        setItems(r.items);
        setKept(r.kept);
      })
      .catch((e) => live && setError((e as Error).message));
    return () => {
      live = false;
    };
  }, [dashboard.id, dashboard.version]);
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);
  return (
    <div className="modal-backdrop" onClick={onClose}>
      <aside
        className="drawer dash-versions"
        role="dialog"
        aria-modal="true"
        aria-label="Versions"
        onClick={(e) => e.stopPropagation()}
      >
        <button
          type="button"
          className="close-button"
          aria-label="Close"
          title="Close"
          onClick={onClose}
        >
          <X size={16} />
        </button>
        <h2 aria-label="Versions">
          Versions
          <Help>
            Every save of {dashboard.name} is a version.
            {kept ? ` The newest ${kept} are kept.` : ""} Restoring one saves it
            again as the newest; where the dashboard is shared does not change.
          </Help>
        </h2>
        {error && (
          <p className="dash-inline-error" role="alert">
            {error}
          </p>
        )}
        {!items && !error && <p className="drawer-intro">Loading…</p>}
        <ol className="dash-version-list">
          {(items ?? []).map((v) => (
            <li key={v.version} className={v.current ? "current" : ""}>
              <div>
                <strong>
                  Version {v.version}
                  {v.current ? " (current)" : ""}
                </strong>
                <span>
                  {v.name} · {v.widgets}{" "}
                  {v.widgets === 1 ? "widget" : "widgets"}
                </span>
                <span>
                  {localTime(v.saved_at)} by {v.saved_by}
                  {v.restored_from
                    ? ` · restored from version ${v.restored_from}`
                    : ""}
                </span>
              </div>
              {!v.current && (
                <div className="dash-version-actions">
                  <button
                    type="button"
                    className="text-button"
                    aria-pressed={viewing === v.version}
                    disabled={busy}
                    onClick={async () => {
                      if (viewing === v.version) return onView(null);
                      setBusy(true);
                      try {
                        onView(
                          await api<DashboardVersion>(
                            `/dashboards/${dashboard.id}/versions/${v.version}`,
                          ),
                        );
                        onClose();
                      } catch (e) {
                        setError((e as Error).message);
                      } finally {
                        setBusy(false);
                      }
                    }}
                  >
                    {viewing === v.version ? "Stop viewing" : "View"}
                  </button>
                  {dashboard.can_edit &&
                    (confirm === v.version ? (
                      <>
                        <button
                          type="button"
                          className="text-button"
                          disabled={busy}
                          onClick={async () => {
                            setBusy(true);
                            try {
                              const d = await api<Dashboard>(
                                `/dashboards/${dashboard.id}/versions/${v.version}/restore`,
                                {
                                  method: "POST",
                                  body: JSON.stringify({
                                    version: dashboard.version,
                                  }),
                                },
                                csrf,
                              );
                              setConfirm(0);
                              onRestored(d);
                            } catch (e) {
                              setError((e as Error).message);
                            } finally {
                              setBusy(false);
                            }
                          }}
                        >
                          Confirm restore of version {v.version}
                        </button>
                        <button
                          type="button"
                          className="text-button"
                          onClick={() => setConfirm(0)}
                        >
                          Cancel
                        </button>
                      </>
                    ) : (
                      <button
                        type="button"
                        className="text-button"
                        disabled={busy}
                        onClick={() => setConfirm(v.version)}
                      >
                        Restore
                      </button>
                    ))}
                </div>
              )}
            </li>
          ))}
        </ol>
      </aside>
    </div>
  );
}

// CopyDashboard makes a dashboard of the reader's from one it sees, a
// built-in one included: the copy starts its own versions.
function CopyDashboard({
  source,
  access,
  csrf,
  onCopied,
  onClose,
}: {
  source: Dashboard;
  access: DashboardAccess | null;
  csrf: string;
  onCopied: (d: Dashboard) => void;
  onClose: () => void;
}) {
  const [name, setName] = useState(
    source.builtin ? source.name : `${source.name} (copy)`.slice(0, 120),
  );
  const [placement, setPlacement] = useState<Placement>({
    visibility: "private",
    team: "",
    organization: "",
  });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  return (
    <Modal title="Copy dashboard" onClose={onClose} busy={busy}>
      <form
        className="dash-editor"
        onSubmit={async (e) => {
          e.preventDefault();
          if (!name.trim()) return;
          setBusy(true);
          setError("");
          try {
            onCopied(
              await api<Dashboard>(
                `/dashboards/${source.id}/copy`,
                {
                  method: "POST",
                  body: JSON.stringify({
                    name: name.trim(),
                    ...placementBody(placement),
                  }),
                },
                csrf,
              ),
            );
          } catch (err) {
            setError((err as Error).message);
            setBusy(false);
          }
        }}
      >
        <div className="dash-form-grid">
          <label className="dash-form-wide">
            <span>Name of the copy</span>
            <input
              type="text"
              aria-label="Name of the copy"
              maxLength={120}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </label>
          <PlacementFields
            value={placement}
            onChange={setPlacement}
            access={access}
            own
          />
        </div>
        <p className="dash-widget-note">{scopeNote(placement)}</p>
        {error && (
          <p className="dash-inline-error" role="alert">
            {error}
          </p>
        )}
        <footer className="dash-editor-foot">
          <button type="button" className="secondary" onClick={onClose}>
            Cancel
          </button>
          <button
            type="submit"
            className="primary"
            disabled={busy || !name.trim()}
          >
            Copy dashboard
          </button>
        </footer>
      </form>
    </Modal>
  );
}

type Draft = {
  name: string;
  description: string;
  placement: Placement;
  definition: Definition;
};

function draftOf(d: Dashboard): Draft {
  return {
    name: d.name,
    description: d.description,
    placement: {
      visibility: d.visibility,
      team: d.team ?? "",
      organization: d.organization ?? "",
    },
    definition: d.definition ?? emptyDefinition(),
  };
}

function DashboardView({
  route,
  access,
  settings,
  csrf,
  onRoute,
  onChanged,
}: {
  route: Route;
  access: DashboardAccess | null;
  settings: DashboardSettings | null;
  csrf: string;
  onRoute: (r: Partial<Route>) => void;
  // The list is stale: a dashboard was saved, restored or removed.
  onChanged: () => void;
}) {
  const [dashboard, setDashboard] = useState<Dashboard | null>(null);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [saveError, setSaveError] = useState("");
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [editing, setEditing] = useState<{
    widget: Widget;
    isNew: boolean;
  } | null>(null);
  const [versions, setVersions] = useState(false);
  const [viewing, setViewing] = useState<DashboardVersion | null>(null);
  const [tick, setTick] = useState(0);
  const [note, setNote] = useState("");
  const [removing, setRemoving] = useState(false);
  // The library widgets the dashboard links, and those linked while
  // building it.
  const [library, setLibrary] = useState<Library>({});
  const [libraryOpen, setLibraryOpen] = useState(false);
  const [dragging, setDragging] = useState("");
  const [copying, setCopying] = useState(false);

  const load = useCallback(async () => {
    try {
      const d = await api<Dashboard>(`/dashboards/${route.id}`);
      setDashboard(d);
      setDraft(draftOf(d));
      setLibrary((known) => ({ ...known, ...(d.library ?? {}) }));
      setError(null);
    } catch (e) {
      setError(failureOf(e));
    }
  }, [route.id]);
  useEffect(() => {
    setDashboard(null);
    setDraft(null);
    setViewing(null);
    void load();
  }, [load]);

  const edit =
    route.edit && !!dashboard?.can_edit && !dashboard.builtin && !viewing;
  const stored = dashboard ? draftOf(dashboard) : null;
  const dirty =
    !!draft &&
    !!stored &&
    (draft.name !== stored.name ||
      draft.description !== stored.description ||
      JSON.stringify(draft.placement) !== JSON.stringify(stored.placement) ||
      !sameDefinition(draft.definition, stored.definition));
  // Leaving the page with unsaved changes asks first: a reload or a closed
  // tab through the browser, the rail and every other way out of the
  // screen through the shell's guard.
  useEffect(() => {
    if (!(edit && dirty)) return;
    const warn = (e: BeforeUnloadEvent) => e.preventDefault();
    window.addEventListener("beforeunload", warn);
    const clear = setUnsavedGuard(() =>
      window.confirm(
        "Leave without saving? Your changes to this dashboard will be lost.",
      ),
    );
    return () => {
      window.removeEventListener("beforeunload", warn);
      clear();
    };
  }, [edit, dirty]);

  if (error)
    return (
      <div className="panel empty">
        <strong>
          {error.status === 404
            ? "This dashboard does not exist, or is not shared with you"
            : "Could not load the dashboard"}
        </strong>
        <p>{error.status === 404 ? "" : error.message}</p>
        <button
          type="button"
          className="secondary"
          onClick={() => onRoute({ id: "" })}
        >
          All dashboards
        </button>
      </div>
    );
  if (!dashboard || !draft) return <p className="dash-chart-empty">Loading…</p>;

  const shown: Draft = viewing
    ? {
        ...draft,
        name: viewing.name,
        description: viewing.description,
        definition: viewing.definition ?? emptyDefinition(),
      }
    : edit
      ? draft
      : (stored as Draft);
  const definition = shown.definition;
  const range =
    route.range || (definition.range === "custom" ? "" : definition.range);
  const max = settings?.dashboards.widgets_per_dashboard ?? 24;
  const setDefinition = (d: Definition) =>
    setDraft({ ...draft, definition: d });

  const save = async () => {
    setBusy(true);
    setSaveError("");
    try {
      const d = await api<Dashboard>(
        `/dashboards/${dashboard.id}`,
        {
          method: "PUT",
          body: JSON.stringify({
            name: draft.name.trim(),
            description: draft.description,
            ...placementBody(draft.placement),
            definition: {
              ...draft.definition,
              widgets: draft.definition.widgets.map(clean),
            },
            version: dashboard.version,
          }),
        },
        csrf,
      );
      setDashboard(d);
      setDraft(draftOf(d));
      setSettingsOpen(false);
      setNote(`Saved as version ${d.version}.`);
      onChanged();
      onRoute({ id: d.id, range: route.range });
    } catch (e) {
      const f = failureOf(e);
      setSaveError(
        f.status === 409 && f.code === "version_conflict"
          ? "Someone else saved this dashboard while you were editing. Copy what you need, then discard your changes to load theirs."
          : f.message,
      );
    } finally {
      setBusy(false);
    }
  };

  const linked: Library = viewing?.library
    ? { ...library, ...viewing.library }
    : library;
  const loaderOf = (w: Widget) => {
    const shownWidget = content(w, linked);
    if (!shownWidget || shownWidget.type === "markdown") return null;
    if (edit) {
      // A draft is not stored: its widgets are answered by the preview,
      // a link as the library's widget it shows.
      const plain = clean({ ...shownWidget, library: undefined });
      if (problems(plain).length) return null;
      return () =>
        api<WidgetData>(
          "/dashboards/preview",
          {
            method: "POST",
            body: JSON.stringify({
              widget: plain,
              ...placementBody(draft.placement),
              ...(range
                ? { range }
                : { from: definition.from, to: definition.to }),
              ...(definition.timezone ? { timezone: definition.timezone } : {}),
            }),
          },
          csrf,
        );
    }
    const q = new URLSearchParams();
    if (route.range) q.set("range", route.range);
    if (viewing) q.set("version", String(viewing.version));
    const qs = q.toString();
    return () =>
      api<WidgetData>(
        `/dashboards/${dashboard.id}/widgets/${w.id}/data${qs ? `?${qs}` : ""}`,
      );
  };
  // The widget a library entry is saved from: what it shows, without the
  // id, the size and the link, which are the dashboard's.
  const libraryBody = (w: Widget, place: Placement) => {
    const {
      id: _id,
      size: _size,
      library: _link,
      ...shows
    } = clean({
      ...w,
      library: undefined,
    });
    return { ...placementBody(place), widget: shows };
  };

  return (
    <div className="dash-view">
      <div className="page-heading">
        <div className="dash-heading-text">
          <button
            type="button"
            className="text-button"
            onClick={() => {
              if (
                edit &&
                dirty &&
                !window.confirm(
                  "Leave without saving? Your changes to this dashboard will be lost.",
                )
              )
                return;
              onRoute({ id: "" });
            }}
          >
            All dashboards
          </button>
          <PageTitle title={shown.name}>{shown.description}</PageTitle>
          <p className="dash-meta">
            {dashboard.builtin ? (
              "Built in: it reads what you may read, and changes only with the product. Copy it to make it yours."
            ) : (
              <>
                {sharedWith(dashboard)} · version {dashboard.version} · saved{" "}
                {localTime(dashboard.updated_at)} by {dashboard.updated_by}
              </>
            )}
          </p>
        </div>
        <div className="dash-actions">
          {!edit && (
            <label className="dash-range">
              <span>Time range</span>
              <select
                aria-label="Time range"
                value={range}
                onChange={(e) =>
                  onRoute({
                    id: dashboard.id,
                    range:
                      e.target.value === definition.range ? "" : e.target.value,
                  })
                }
              >
                {definition.range === "custom" && (
                  <option value="">
                    {localTime(definition.from ?? "")} to{" "}
                    {localTime(definition.to ?? "")}
                  </option>
                )}
                {ranges.map((r) => (
                  <option key={r.id} value={r.id}>
                    {r.label}
                  </option>
                ))}
              </select>
            </label>
          )}
          {!edit && (
            <button
              type="button"
              className="secondary"
              onClick={() => setTick((t) => t + 1)}
            >
              <RefreshCw size={16} /> Refresh
            </button>
          )}
          {!dashboard.builtin && (
            <button
              type="button"
              className="secondary"
              onClick={() => setVersions(true)}
            >
              <History size={16} /> Versions
            </button>
          )}
          {!edit && !viewing && access?.save && (
            <button
              type="button"
              className={dashboard.builtin ? "primary" : "secondary"}
              onClick={() => setCopying(true)}
            >
              <Copy size={16} /> Copy
            </button>
          )}
          {!edit && (
            <button
              type="button"
              className="secondary"
              onClick={() => {
                const link = `${window.location.origin}${window.location.pathname}${routeHash({ id: dashboard.id, range: route.range })}`;
                void navigator.clipboard
                  ?.writeText(link)
                  .then(() => setNote("Link copied."))
                  .catch(() => setNote(link));
              }}
            >
              <Link2 size={16} /> Copy link
            </button>
          )}
          {!edit && dashboard.can_edit && !dashboard.builtin && !viewing && (
            <button
              type="button"
              className="primary"
              onClick={() => onRoute({ id: dashboard.id, edit: true })}
            >
              <Pencil size={16} /> Edit
            </button>
          )}
        </div>
      </div>
      {note && (
        <p className="dash-status" role="status">
          {note}
        </p>
      )}
      {viewing && (
        <div className="dash-banner" role="status">
          <span>
            You are viewing version {viewing.version}, saved{" "}
            {localTime(viewing.saved_at)} by {viewing.saved_by}. It is not the
            current one.
          </span>
          <button
            type="button"
            className="secondary"
            onClick={() => setViewing(null)}
          >
            Back to the current version
          </button>
        </div>
      )}
      {edit && settingsOpen && (
        <Modal
          title="Dashboard settings"
          onClose={() => setSettingsOpen(false)}
          busy={busy}
        >
          <div className="dash-form-grid">
            <label>
              <span>Name</span>
              <input
                type="text"
                aria-label="Dashboard name"
                maxLength={120}
                value={draft.name}
                onChange={(e) => setDraft({ ...draft, name: e.target.value })}
              />
            </label>
            <label>
              <span>Description</span>
              <input
                type="text"
                aria-label="Dashboard description"
                maxLength={500}
                placeholder="What this dashboard is for"
                value={draft.description}
                onChange={(e) =>
                  setDraft({ ...draft, description: e.target.value })
                }
              />
            </label>
            <label>
              <span>Time range it opens with</span>
              <select
                aria-label="Default time range"
                value={draft.definition.range}
                onChange={(e) =>
                  setDefinition({
                    schema: 1,
                    range: e.target.value,
                    ...(draft.definition.timezone
                      ? { timezone: draft.definition.timezone }
                      : {}),
                    widgets: draft.definition.widgets,
                  })
                }
              >
                {draft.definition.range === "custom" && (
                  <option value="custom">
                    A fixed period (set by the API)
                  </option>
                )}
                {ranges.map((r) => (
                  <option key={r.id} value={r.id}>
                    {r.label}
                  </option>
                ))}
              </select>
            </label>
            <label>
              <span>Time zone of days and hours</span>
              <input
                type="text"
                aria-label="Time zone"
                placeholder="UTC"
                maxLength={64}
                value={draft.definition.timezone ?? ""}
                onChange={(e) => {
                  const { timezone: _drop, ...rest } = draft.definition;
                  const zone = e.target.value.trim();
                  setDefinition(zone ? { ...rest, timezone: zone } : rest);
                }}
              />
              <small>
                An IANA name such as America/Sao_Paulo; empty is UTC.
              </small>
            </label>
            <PlacementFields
              value={draft.placement}
              onChange={(placement) => setDraft({ ...draft, placement })}
              access={access}
              own={dashboard.own}
            />
          </div>
          <p className="dash-widget-note">{scopeNote(draft.placement)}</p>
          {saveError && (
            <p className="dash-inline-error" role="alert">
              {saveError}
            </p>
          )}
          <div className="dash-settings-buttons">
            <button
              type="button"
              className="secondary"
              onClick={() => setSettingsOpen(false)}
            >
              Done
            </button>
            <button
              type="button"
              className="primary"
              disabled={busy || !dirty || !draft.name.trim()}
              onClick={() => void save()}
            >
              Save
            </button>
          </div>
        </Modal>
      )}
      {edit && (
        <section className="panel dash-settings" aria-label="Dashboard builder">
          {!settingsOpen && saveError && (
            <p className="dash-inline-error" role="alert">
              {saveError}
            </p>
          )}
          <div className="dash-settings-foot">
            <span className="dash-widget-note">
              {draft.definition.widgets.length} of {max} widgets
              {dirty ? " · unsaved changes" : ""}
            </span>
            <div className="dash-settings-buttons">
              <button
                type="button"
                className="secondary"
                disabled={busy}
                onClick={() => setSettingsOpen(true)}
              >
                Dashboard settings
              </button>
              {dashboard.can_delete &&
                (removing ? (
                  <>
                    <button
                      type="button"
                      className="identity-link danger"
                      disabled={busy}
                      onClick={async () => {
                        setBusy(true);
                        try {
                          await api(
                            `/dashboards/${dashboard.id}?version=${dashboard.version}`,
                            { method: "DELETE" },
                            csrf,
                          );
                          onChanged();
                          onRoute({ id: "" });
                        } catch (e) {
                          setSaveError((e as Error).message);
                          setBusy(false);
                        }
                      }}
                    >
                      Delete {dashboard.name} and its versions
                    </button>
                    <button
                      type="button"
                      className="text-button"
                      onClick={() => setRemoving(false)}
                    >
                      Keep it
                    </button>
                  </>
                ) : (
                  <button
                    type="button"
                    className="identity-link danger"
                    onClick={() => setRemoving(true)}
                  >
                    <Trash2 size={14} /> Delete dashboard
                  </button>
                ))}
              <button
                type="button"
                className="secondary"
                disabled={busy}
                onClick={() => {
                  setDraft(draftOf(dashboard));
                  setSaveError("");
                  // Read it again: someone else may have saved meanwhile,
                  // and the next save needs the version that is stored.
                  void load();
                  onRoute({ id: dashboard.id, range: route.range });
                }}
              >
                {dirty ? "Discard changes" : "Done"}
              </button>
              <button
                type="button"
                className="secondary"
                disabled={draft.definition.widgets.length >= max}
                onClick={() => setLibraryOpen(true)}
              >
                <LibraryIcon size={16} /> Add from library
              </button>
              <button
                type="button"
                className="secondary"
                disabled={draft.definition.widgets.length >= max}
                onClick={() =>
                  setEditing({ widget: newWidget("time_series"), isNew: true })
                }
              >
                <Plus size={16} /> Add widget
              </button>
              <button
                type="button"
                className="primary"
                disabled={busy || !dirty || !draft.name.trim()}
                onClick={() => void save()}
              >
                Save
              </button>
            </div>
          </div>
        </section>
      )}
      {definition.widgets.length === 0 ? (
        <div className="panel empty">
          <strong>This dashboard has no widgets yet</strong>
          <p>
            A widget is a chart of a metric over time, a single figure or a
            note.
          </p>
          {dashboard.can_edit && !viewing && (
            <button
              type="button"
              className="primary"
              onClick={() => {
                if (!edit) onRoute({ id: dashboard.id, edit: true });
                setEditing({ widget: newWidget("time_series"), isNew: true });
              }}
            >
              Add widget
            </button>
          )}
        </div>
      ) : (
        <div className="dash-grid">
          {definition.widgets.map((link, i) => {
            const shownWidget = content(link, linked);
            // A link that no longer holds keeps its place and says so.
            const w: Widget = shownWidget ?? {
              id: link.id,
              type: "markdown",
              title: "Library widget not available",
              size: link.size,
            };
            const entry = link.library ? linked[link.library] : undefined;
            const replace = (next: Widget[]) =>
              setDefinition({ ...definition, widgets: next });
            return (
              <WidgetFrame
                key={link.id}
                widget={w}
                badge={link.library ? "Library" : undefined}
                edit={
                  edit
                    ? {
                        dragging,
                        onDragStart: setDragging,
                        onDragEnd: () => setDragging(""),
                        onDrop: (target) => {
                          if (dragging)
                            replace(
                              moveTo(definition.widgets, dragging, target),
                            );
                          setDragging("");
                        },
                        // Every move of the drag sets the size: the gesture may pass
                        // through a size and come back to the one it started at.
                        onResize: (size) =>
                          replace(
                            definition.widgets.map((x) =>
                              x.id === link.id ? { ...x, size } : x,
                            ),
                          ),
                      }
                    : undefined
                }
                tools={
                  edit ? (
                    <>
                      <button
                        type="button"
                        className="icon-button"
                        aria-label={`Move ${w.title} earlier`}
                        title="Move earlier"
                        disabled={i === 0}
                        onClick={() =>
                          replace(move(definition.widgets, link.id, -1))
                        }
                      >
                        <ArrowUp size={16} />
                      </button>
                      <button
                        type="button"
                        className="icon-button"
                        aria-label={`Move ${w.title} later`}
                        title="Move later"
                        disabled={i === definition.widgets.length - 1}
                        onClick={() =>
                          replace(move(definition.widgets, link.id, 1))
                        }
                      >
                        <ArrowDown size={16} />
                      </button>
                      {shownWidget && (!link.library || entry?.can_edit) && (
                        <button
                          type="button"
                          className="icon-button"
                          aria-label={`Edit ${w.title}`}
                          title={
                            link.library
                              ? "Edit this library widget (every dashboard that links it changes)"
                              : "Edit this widget"
                          }
                          onClick={() =>
                            setEditing({ widget: shownWidget, isNew: false })
                          }
                        >
                          <Pencil size={16} />
                        </button>
                      )}
                      {shownWidget && link.library && (
                        <button
                          type="button"
                          className="icon-button"
                          aria-label={`Unlink ${w.title} from the library`}
                          title="Keep a copy in this dashboard instead of the link"
                          onClick={() =>
                            replace(
                              definition.widgets.map((x) =>
                                x.id === link.id
                                  ? { ...shownWidget, library: undefined }
                                  : x,
                              ),
                            )
                          }
                        >
                          <Unlink size={16} />
                        </button>
                      )}
                      <button
                        type="button"
                        className="icon-button"
                        aria-label={`Remove ${w.title}`}
                        title="Remove this widget (nothing is lost until you save)"
                        onClick={() =>
                          replace(
                            definition.widgets.filter((x) => x.id !== link.id),
                          )
                        }
                      >
                        <Trash2 size={16} />
                      </button>
                    </>
                  ) : undefined
                }
              >
                {shownWidget ? (
                  <WidgetBody
                    widget={w}
                    loadKey={JSON.stringify([
                      edit ? w : w.id,
                      edit ? draft.placement : dashboard.version,
                      entry?.version,
                      range,
                      definition.timezone,
                      viewing?.version,
                      tick,
                    ])}
                    load={loaderOf(link)}
                  />
                ) : (
                  <div className="dash-problem warning" role="status">
                    <AlertTriangle size={18} aria-hidden="true" />
                    <div>
                      <strong>
                        This widget's library widget is not available
                      </strong>
                      <p>
                        It was removed from the library, or is no longer shared
                        with this dashboard's whole audience.
                        {edit ? " Remove it, or add another." : ""}
                      </p>
                    </div>
                  </div>
                )}
              </WidgetFrame>
            );
          })}
        </div>
      )}
      {editing && (
        <WidgetEditor
          initial={editing.widget}
          isNew={editing.isNew}
          settings={settings}
          placement={draft.placement}
          range={range || "24h"}
          timezone={draft.definition.timezone ?? ""}
          csrf={csrf}
          onClose={() => setEditing(null)}
          libraryEntry={!!editing.widget.library}
          onSave={async (w) => {
            const linkID = editing.widget.library;
            if (linkID) {
              // The library's own widget: saved there, for every dashboard
              // that links it.
              const entry = linked[linkID];
              try {
                const saved = await api<LibraryWidget>(
                  `/dashboard-widgets/${linkID}`,
                  {
                    method: "PUT",
                    body: JSON.stringify({
                      ...libraryBody(w, {
                        visibility: entry.visibility,
                        team: entry.team ?? "",
                        organization: entry.organization ?? "",
                      }),
                      version: entry.version,
                    }),
                  },
                  csrf,
                );
                setLibrary((known) => ({ ...known, [saved.id]: saved }));
                setEditing(null);
                setNote(`Library widget ${saved.name} saved.`);
              } catch (e) {
                return (e as Error).message;
              }
              return;
            }
            setDefinition({
              ...draft.definition,
              widgets: editing.isNew
                ? [...draft.definition.widgets, w]
                : draft.definition.widgets.map((x) => (x.id === w.id ? w : x)),
            });
            setEditing(null);
          }}
          onSaveToLibrary={
            access?.save && !editing.widget.library
              ? async (w) => {
                  try {
                    const saved = await api<LibraryWidget>(
                      "/dashboard-widgets",
                      {
                        method: "POST",
                        body: JSON.stringify(libraryBody(w, draft.placement)),
                      },
                      csrf,
                    );
                    setLibrary((known) => ({ ...known, [saved.id]: saved }));
                    const link = {
                      id: w.id,
                      library: saved.id,
                      size: w.size,
                    } as Widget;
                    setDefinition({
                      ...draft.definition,
                      widgets: editing.isNew
                        ? [...draft.definition.widgets, link]
                        : draft.definition.widgets.map((x) =>
                            x.id === w.id ? link : x,
                          ),
                    });
                    setEditing(null);
                    setNote(
                      `${saved.name} is in the library now, and stays there if you discard this draft. Save the dashboard to keep the link to it.`,
                    );
                  } catch (e) {
                    return (e as Error).message;
                  }
                }
              : undefined
          }
        />
      )}
      {libraryOpen && (
        <DashboardLibrary
          place={draft.placement}
          csrf={csrf}
          onClose={() => setLibraryOpen(false)}
          onAdd={(entry) => {
            setLibrary((known) => ({ ...known, [entry.id]: entry }));
            setDefinition({
              ...draft.definition,
              widgets: [
                ...draft.definition.widgets,
                { id: newWidgetID(), library: entry.id } as Widget,
              ],
            });
            setLibraryOpen(false);
          }}
        />
      )}
      {copying && (
        <CopyDashboard
          source={dashboard}
          access={access}
          csrf={csrf}
          onClose={() => setCopying(false)}
          onCopied={(d) => {
            setCopying(false);
            onChanged();
            onRoute({ id: d.id, edit: true });
          }}
        />
      )}
      {versions && (
        <Versions
          dashboard={dashboard}
          viewing={viewing?.version ?? 0}
          csrf={csrf}
          onClose={() => setVersions(false)}
          onView={(v) => {
            setViewing(v);
            if (v) onRoute({ id: dashboard.id, range: route.range });
          }}
          onRestored={(d) => {
            setDashboard(d);
            setDraft(draftOf(d));
            setViewing(null);
            setVersions(false);
            setNote(`Restored as version ${d.version}.`);
            onChanged();
          }}
        />
      )}
    </div>
  );
}

function DashboardList({
  page,
  error,
  settings,
  csrf,
  onRoute,
  onChanged,
}: {
  page: DashboardPage | null;
  error: string;
  settings: DashboardSettings | null;
  csrf: string;
  onRoute: (r: Partial<Route>) => void;
  onChanged: () => void;
}) {
  const [creating, setCreating] = useState(false);
  const [copying, setCopying] = useState<Dashboard | null>(null);
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [placement, setPlacement] = useState<Placement>({
    visibility: "private",
    team: "",
    organization: "",
  });
  const [busy, setBusy] = useState(false);
  const [createError, setCreateError] = useState("");
  const access = page?.access ?? null;
  const teamNames = useTeamNames();
  const [rowError, setRowError] = useState<{ id: string; text: string } | null>(
    null,
  );
  async function remove(dashboard: Dashboard) {
    if (!window.confirm(`Delete "${dashboard.name}" and its versions?`)) return;
    setBusy(true);
    setRowError(null);
    try {
      await api(
        `/dashboards/${dashboard.id}?version=${dashboard.version}`,
        { method: "DELETE" },
        csrf,
      );
      onChanged();
    } catch (cause) {
      setRowError({ id: dashboard.id, text: (cause as Error).message });
    } finally {
      setBusy(false);
    }
  }
  const create = async () => {
    setBusy(true);
    setCreateError("");
    try {
      const d = await api<Dashboard>(
        "/dashboards",
        {
          method: "POST",
          body: JSON.stringify({
            name: name.trim(),
            description,
            ...placementBody(placement),
            definition: emptyDefinition(),
          }),
        },
        csrf,
      );
      onChanged();
      onRoute({ id: d.id, edit: true });
    } catch (e) {
      setCreateError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  const limits = settings?.dashboards;
  return (
    <div className="dash-list-page">
      <div className="page-heading">
        <div>
          <PageTitle title="Dashboards">
            Build your own pages of charts, figures and notes over the gateway's
            metrics and traces. A dashboard keeps no data: whoever opens it sees
            what their own permissions show.
          </PageTitle>
        </div>
        {access?.save && (
          <button
            type="button"
            className="primary"
            onClick={() => setCreating(true)}
          >
            <Plus size={16} /> New dashboard
          </button>
        )}
      </div>
      {error && (
        <div className="error-banner" role="alert">
          {error}
        </div>
      )}
      {creating && (
        <Modal
          title="New dashboard"
          onClose={() => setCreating(false)}
          busy={busy}
        >
          <form
            className="dash-settings"
            onSubmit={(e) => {
              e.preventDefault();
              if (name.trim()) void create();
            }}
          >
            <div className="dash-form-grid">
              <label>
                <span>Name</span>
                <input
                  type="text"
                  aria-label="Dashboard name"
                  maxLength={120}
                  autoFocus
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                />
              </label>
            </div>
            <More summary="Description and sharing">
              <div className="dash-form-grid">
                <label>
                  <span>Description</span>
                  <input
                    type="text"
                    aria-label="Dashboard description"
                    maxLength={500}
                    placeholder="What this dashboard is for"
                    value={description}
                    onChange={(e) => setDescription(e.target.value)}
                  />
                </label>
                <PlacementFields
                  value={placement}
                  onChange={setPlacement}
                  access={access}
                  own
                />
              </div>
              <Help>{scopeNote(placement)}</Help>
            </More>
            {createError && (
              <p className="dash-inline-error" role="alert">
                {createError}
              </p>
            )}
            <div className="dash-settings-foot">
              <span className="dash-widget-note">
                {page
                  ? `${page.own_count} of ${page.own_limit} dashboards`
                  : ""}
              </span>
              <div className="dash-settings-buttons">
                <button
                  type="button"
                  className="secondary"
                  onClick={() => setCreating(false)}
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  className="primary"
                  disabled={busy || !name.trim()}
                >
                  Create dashboard
                </button>
              </div>
            </div>
          </form>
        </Modal>
      )}
      {!page && !error ? <p className="dash-chart-empty">Loading…</p> : null}
      {page && (
        <section
          className="panel dash-list"
          aria-label="Dashboards"
          data-records
        >
          {page.items.length === 0 && <p>No saved dashboards yet.</p>}
          <ul>
            {[...page.items, ...(page.builtin ?? [])].map((d) => (
              <li key={d.id}>
                <button
                  type="button"
                  className="dash-list-open"
                  title={d.id}
                  onClick={() => onRoute({ id: d.id })}
                >
                  <strong>{d.name}</strong>
                  <span>
                    {d.description ||
                      (d.builtin ? "Built-in dashboard" : sharedWith(d))}
                  </span>
                </button>
                <dl>
                  <div>
                    <dt>Widgets</dt>
                    <dd>{d.widgets}</dd>
                  </div>
                  <div>
                    <dt>Access</dt>
                    <dd title={d.team}>
                      {d.builtin
                        ? "Built in"
                        : d.team && teamNames[d.team]
                          ? teamNames[d.team]
                          : sharedWith(d)}
                    </dd>
                  </div>
                  {!d.builtin && (
                    <div>
                      <dt>Saved</dt>
                      <dd>
                        {localTime(d.updated_at)} by {d.updated_by}
                      </dd>
                    </div>
                  )}
                </dl>
                <RowMenu label={`Manage ${d.name}`}>
                  {access?.save && (
                    <button type="button" onClick={() => setCopying(d)}>
                      Copy
                    </button>
                  )}
                  {d.can_edit && !d.builtin && (
                    <button
                      type="button"
                      onClick={() => onRoute({ id: d.id, edit: true })}
                    >
                      Edit
                    </button>
                  )}
                  {d.can_delete && !d.builtin && (
                    <button
                      type="button"
                      className="danger"
                      disabled={busy}
                      onClick={() => void remove(d)}
                    >
                      Delete
                    </button>
                  )}
                </RowMenu>
                {rowError?.id === d.id && (
                  <p className="dash-inline-error" role="alert">
                    {rowError.text}
                  </p>
                )}
              </li>
            ))}
          </ul>
          {page.truncated && (
            <p className="dash-widget-note">
              More dashboards exist than one list shows.
            </p>
          )}
        </section>
      )}
      {copying && (
        <CopyDashboard
          source={copying}
          access={access}
          csrf={csrf}
          onClose={() => setCopying(null)}
          onCopied={(d) => {
            setCopying(null);
            onChanged();
            onRoute({ id: d.id, edit: true });
          }}
        />
      )}
      {limits && (
        <details className="feature-group dash-limits">
          <summary>Limits in effect</summary>
          <dl>
            {[
              {
                key: "per_owner",
                text: "Dashboards one person keeps",
                value: limits.per_owner,
              },
              {
                key: "total",
                text: "Dashboards in all",
                value: limits.total,
              },
              {
                key: "widgets_per_dashboard",
                text: "Widgets on a dashboard",
                value: limits.widgets_per_dashboard,
              },
              {
                key: "versions_kept",
                text: "Versions kept of a dashboard",
                value: limits.versions_kept,
              },
              {
                key: "library_per_owner",
                text: "Library widgets one person keeps",
                value: limits.library_per_owner,
              },
              {
                key: "library_total",
                text: "Library widgets in all",
                value: limits.library_total,
              },
            ].map((row) => (
              <div key={row.key}>
                <dt>
                  {row.text} <code>dashboards.{row.key}</code>
                </dt>
                <dd>
                  {row.value} ({settings?.sources[row.key]})
                </dd>
              </div>
            ))}
          </dl>
          <p className="dash-widget-note">
            Set in the gateway's configuration file and read at startup.
          </p>
        </details>
      )}
    </div>
  );
}

// DashboardsPage is the Dashboards screen (custom_dashboards): the
// list, one dashboard, and its builder. The address carries the dashboard,
// the mode and a range of the reader's own, so a link reopens the same.
export function DashboardsPage({ csrf }: { config: Config; csrf: string }) {
  const [route, setRoute] = useState<Route>(() =>
    parseRoute(window.location.hash),
  );
  // The route the history handler compares with.
  const current = useRef(route);
  current.current = route;
  const [page, setPage] = useState<DashboardPage | null>(null);
  const [settings, setSettings] = useState<DashboardSettings | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    const onHash = () => {
      if (!window.location.hash.startsWith("#/dashboards")) return;
      const next = parseRoute(window.location.hash);
      // Back and forward leave the builder like any link: with unsaved
      // changes they ask first, and a refusal puts the address back.
      const at = current.current;
      if (at.edit && (next.id !== at.id || !next.edit) && !mayLeave()) {
        window.history.pushState(null, "", routeHash(at));
        return;
      }
      setRoute(next);
    };
    window.addEventListener("hashchange", onHash);
    window.addEventListener("popstate", onHash);
    return () => {
      window.removeEventListener("hashchange", onHash);
      window.removeEventListener("popstate", onHash);
    };
  }, []);
  const go = useCallback((r: Partial<Route>) => {
    const next = { id: "", edit: false, range: "", ...r };
    window.history.pushState(null, "", routeHash(next));
    setRoute(next);
  }, []);
  const load = useCallback(() => {
    api<DashboardPage>("/dashboards")
      .then((p) => {
        setPage(p);
        setError("");
      })
      .catch((e) => setError((e as Error).message));
  }, []);
  useEffect(() => {
    load();
    api<DashboardSettings>("/dashboards/settings")
      // Anything but the settings (an older gateway, a proxy's page) is
      // no settings: the builder then offers what it knows by itself.
      .then((v) => setSettings(v?.dashboards && v?.widget ? v : null))
      .catch(() => setSettings(null));
  }, [load]);
  return (
    <div className="dash-page">
      {route.id ? (
        <DashboardView
          key={route.id}
          route={route}
          access={page?.access ?? null}
          settings={settings}
          csrf={csrf}
          onRoute={go}
          onChanged={load}
        />
      ) : (
        <DashboardList
          page={page}
          error={error}
          settings={settings}
          csrf={csrf}
          onRoute={go}
          onChanged={load}
        />
      )}
    </div>
  );
}
