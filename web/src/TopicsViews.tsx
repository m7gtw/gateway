import { useMemo, useState } from "react";
import { ArrowDown, ArrowUp, Pin } from "lucide-react";
import {
  count,
  duration,
  errorRate,
  money,
  percent,
  scatterDots,
  sortTopics,
  topicCells,
  topicColors,
  topicColumnLabels,
  topicColumns,
  topicNeutral,
  topicPaletteSize,
  totalTokens,
  treemap,
  treemapItems,
  unassignedShare,
  divideDecimal,
  type SortDir,
  type TopicColumn,
  type TopicList,
  type TopicPoints,
  type TopicRow,
} from "./topicsModel.ts";
import { formatTokens } from "./format";
import { tabKeys } from "./tabKeys";

// The three views of a facet's topics: a sortable table, a
// treemap sized by units or by spend, and the scatter of the last fit. A
// color means the same topic in the treemap, the scatter and the legend:
// the five largest topics take the validated palette in order, the rest
// and the units outside a topic are neutral.

type OpenTopic = (id: string) => void;
type TopicHref = (id: string) => string;

export function TopicsTable({
  list,
  showUnassigned,
  href,
}: {
  list: TopicList;
  showUnassigned: boolean;
  href: TopicHref;
}) {
  const [sort, setSort] = useState<{ column: TopicColumn; dir: SortDir }>({
    column: "units",
    dir: "desc",
  });
  const columns = topicColumns(list.cost_shown);
  const rows = useMemo(
    () => sortTopics(list.topics, sort.column, sort.dir),
    [list.topics, sort],
  );
  const outside = list.unassigned;
  return (
    <div className="topics-table-wrap">
      <div
        className="topics-table"
        role="table"
        aria-label={`Topics of ${list.facet}`}
      >
        <div className="topics-tr topics-th is-sortable" role="row">
          {columns.map((c) => {
            const active = sort.column === c;
            return (
              <span
                key={c}
                role="columnheader"
                className={c === "name" ? "topics-td-name" : "topics-td-num"}
                aria-sort={
                  active
                    ? sort.dir === "asc"
                      ? "ascending"
                      : "descending"
                    : "none"
                }
              >
                <button
                  type="button"
                  className="topics-sort"
                  onClick={() =>
                    setSort((s) =>
                      s.column === c
                        ? { column: c, dir: s.dir === "asc" ? "desc" : "asc" }
                        : { column: c, dir: c === "name" ? "asc" : "desc" },
                    )
                  }
                >
                  {topicColumnLabels[c]}
                  {active &&
                    (sort.dir === "asc" ? (
                      <ArrowUp size={11} aria-hidden="true" />
                    ) : (
                      <ArrowDown size={11} aria-hidden="true" />
                    ))}
                </button>
              </span>
            );
          })}
        </div>
        {rows.map(({ row, depth }) => {
          const cells = topicCells(row);
          return (
            <div
              key={row.id}
              className={`topics-tr topics-row${depth ? " is-child" : ""}`}
              role="row"
              data-depth={depth}
            >
              {columns.map((c) =>
                c === "name" ? (
                  <span key={c} role="cell" className="topics-td-name">
                    <a
                      className={`topics-open topics-depth-${Math.min(depth, 2)}`}
                      href={href(row.id)}
                    >
                      {row.name}
                    </a>
                    <span className="topics-badges">
                      {row.new && (
                        <span className="trace-chip topics-chip-new">NEW</span>
                      )}
                      {row.name_pinned && (
                        <span
                          className="trace-chip"
                          title="The name is pinned: a refit keeps it"
                        >
                          <Pin size={10} aria-hidden="true" /> pinned
                        </span>
                      )}
                      {row.kind === "group" && (
                        <span className="trace-chip">group</span>
                      )}
                      {row.findings_muted && (
                        <span className="trace-chip">findings muted</span>
                      )}
                    </span>
                  </span>
                ) : (
                  <span
                    key={c}
                    role="cell"
                    className={`topics-td-num topics-td-${c}`}
                    data-label={topicColumnLabels[c]}
                  >
                    {cells[c]}
                  </span>
                ),
              )}
            </div>
          );
        })}
        {showUnassigned && (
          <div className="topics-tr topics-row is-unassigned" role="row">
            {columns.map((c) => {
              const value =
                c === "name"
                  ? "Outside every topic"
                  : !outside
                    ? "—"
                    : c === "units"
                      ? count(outside.units)
                      : c === "share"
                        ? percent(unassignedShare(list))
                        : c === "spend"
                          ? money(outside.cost_usd)
                          : c === "avg_cost"
                            ? outside.cost_usd === undefined
                              ? "Unknown"
                              : money(
                                  divideDecimal(
                                    outside.cost_usd,
                                    outside.units,
                                  ),
                                )
                            : c === "p50"
                              ? duration(outside.duration_p50_us)
                              : c === "p95"
                                ? duration(outside.duration_p95_us)
                                : c === "error_rate"
                                  ? percent(errorRate(outside))
                                  : c === "tokens"
                                    ? formatTokens(totalTokens(outside))
                                    : "—";
              return c === "name" ? (
                <span key={c} role="cell" className="topics-td-name">
                  <span className="topics-unassigned-name">{value}</span>
                  <span className="topics-unassigned-note">
                    {list.counts
                      ? `${count(list.counts.outliers)} outliers of ${count(list.counts.assigned + list.counts.outliers)} units read since the map began`
                      : "Units no topic was close enough to"}
                  </span>
                </span>
              ) : (
                <span
                  key={c}
                  role="cell"
                  className="topics-td-num"
                  data-label={topicColumnLabels[c]}
                >
                  {value}
                </span>
              );
            })}
          </div>
        )}
      </div>
      {rows.length === 0 && !showUnassigned && (
        <div className="empty small topics-empty">
          <strong>No topic in this facet yet</strong>
          <p>
            Topics appear after the facet's first fit. Until then the map
            summarises its units and waits for enough of them; a topic holds at
            least {count(list.min_topic_members)} units.
          </p>
        </div>
      )}
    </div>
  );
}

function Legend({
  rows,
  colors,
  href,
  outliers,
}: {
  rows: TopicRow[];
  colors: Map<string, number>;
  href: TopicHref;
  outliers?: number;
}) {
  const named = rows
    .filter((r) => (colors.get(r.id) ?? topicNeutral) < topicPaletteSize)
    .sort((a, b) => (colors.get(a.id) ?? 0) - (colors.get(b.id) ?? 0));
  const others = rows.filter(
    (r) => r.kind !== "group" && colors.get(r.id) === topicNeutral,
  ).length;
  return (
    <ul className="topics-legend" aria-label="Legend">
      {named.map((r) => (
        <li key={r.id}>
          <i
            className={`topics-swatch topics-series-${colors.get(r.id)}`}
            aria-hidden="true"
          />
          <a href={href(r.id)}>{r.name}</a>
        </li>
      ))}
      {others > 0 && (
        <li>
          <i
            className={`topics-swatch topics-series-${topicNeutral}`}
            aria-hidden="true"
          />
          {count(others)} other {others === 1 ? "topic" : "topics"}
        </li>
      )}
      {outliers !== undefined && (
        <li>
          <i
            className="topics-swatch topics-swatch-outlier"
            aria-hidden="true"
          />
          Outside every topic ({count(outliers)})
        </li>
      )}
    </ul>
  );
}

// The treemap is laid out in a fixed virtual box and placed in percent, so
// it follows the width of its container without measuring it.
const BOX_W = 1000;
const BOX_H = 560;

export function TopicsTreemap({
  list,
  href,
  onOpen,
}: {
  list: TopicList;
  href: TopicHref;
  onOpen: OpenTopic;
}) {
  const [by, setBy] = useState<"units" | "spend">("units");
  const size = list.cost_shown ? by : "units";
  const colors = useMemo(() => topicColors(list.topics), [list.topics]);
  const rects = useMemo(
    () => treemap(treemapItems(list.topics, size), BOX_W, BOX_H),
    [list.topics, size],
  );
  const byID = new Map(list.topics.map((t) => [t.id, t]));
  return (
    <div className="topics-treemap-view">
      {list.cost_shown && (
        <div
          className="span-toggle topics-size-toggle"
          role="tablist"
          aria-label="Treemap sized by"
          onKeyDown={tabKeys}
        >
          {(["units", "spend"] as const).map((b) => (
            <button
              key={b}
              type="button"
              role="tab"
              aria-selected={size === b}
              onClick={() => setBy(b)}
            >
              By {b}
            </button>
          ))}
        </div>
      )}
      {rects.length === 0 ? (
        <div className="empty small topics-empty">
          <strong>Nothing to draw</strong>
          <p>
            {size === "spend"
              ? "No topic of this facet has a known spend in this window."
              : "No topic of this facet has units in this window."}
          </p>
        </div>
      ) : (
        <div
          className="topics-treemap"
          role="list"
          aria-label={`Topics by ${size}`}
        >
          {rects.map((r) => {
            const t = byID.get(r.id);
            if (!t) return null;
            const w = (r.w / BOX_W) * 100;
            const h = (r.h / BOX_H) * 100;
            const value =
              size === "units"
                ? `${count(t.metrics?.units ?? 0)} units`
                : money(t.metrics?.cost_usd);
            return (
              <div
                key={r.id}
                role="listitem"
                className="topics-tile-slot"
                style={{
                  left: `${(r.x / BOX_W) * 100}%`,
                  top: `${(r.y / BOX_H) * 100}%`,
                  width: `${w}%`,
                  height: `${h}%`,
                }}
              >
                <button
                  type="button"
                  className={`topics-tile${w < 9 || h < 13 ? " is-small" : ""}`}
                  title={`${t.name}: ${value}, ${percent(t.share)} of the facet`}
                  aria-label={`${t.name}: ${value}`}
                  onClick={() => onOpen(t.id)}
                >
                  <i
                    className={`topics-tile-bar topics-series-${colors.get(t.id) ?? topicNeutral}`}
                    aria-hidden="true"
                  />
                  <span className="topics-tile-name">{t.name}</span>
                  <span className="topics-tile-value">{value}</span>
                </button>
              </div>
            );
          })}
        </div>
      )}
      <Legend rows={list.topics} colors={colors} href={href} />
    </div>
  );
}

const PLOT = 400;

export function TopicsScatter({
  list,
  points,
  href,
  onOpen,
}: {
  list: TopicList;
  points: TopicPoints | null;
  href: TopicHref;
  onOpen: OpenTopic;
}) {
  const colors = useMemo(() => topicColors(list.topics), [list.topics]);
  const dots = useMemo(
    () => scatterDots(points?.points ?? [], colors, PLOT),
    [points, colors],
  );
  if (!points) return <p className="drawer-intro">Loading the map…</p>;
  const outliers = dots.filter((d) => d.outlier).length;
  const names = new Map(list.topics.map((t) => [t.id, t.name]));
  return (
    <div className="topics-scatter-view">
      <p className="topics-scatter-count" aria-live="polite">
        <strong>
          {count(dots.length)} mapped {dots.length === 1 ? "unit" : "units"}
        </strong>
        {points.truncated ? " (the newest; the fit placed more)" : ""}. Each dot
        is a unit the last fit placed; units assigned live since that fit have
        no point until the next one.
      </p>
      {dots.length === 0 ? (
        <div className="empty small topics-empty">
          <strong>No mapped unit yet</strong>
          <p>The scatter is drawn after the facet's first fit.</p>
        </div>
      ) : (
        <svg
          className="topics-scatter"
          viewBox={`0 0 ${PLOT} ${PLOT}`}
          role="img"
          aria-label={`Scatter of ${count(dots.length)} mapped units, colored by topic`}
          onClick={(e) => {
            const id = (e.target as SVGElement).getAttribute?.("data-topic");
            if (id) onOpen(id);
          }}
        >
          <rect
            className="topics-scatter-frame"
            x="0.5"
            y="0.5"
            width={PLOT - 1}
            height={PLOT - 1}
            rx="6"
          />
          {dots.map((d) => (
            <circle
              key={d.key}
              className={
                d.outlier
                  ? "topics-dot is-outlier"
                  : `topics-dot topics-fill-${d.color}`
              }
              cx={d.cx.toFixed(1)}
              cy={d.cy.toFixed(1)}
              r={d.outlier ? 2.2 : 2.8}
              data-topic={d.topic || undefined}
            >
              <title>
                {d.outlier
                  ? "Outside every topic"
                  : (names.get(d.topic) ?? "Topic")}
              </title>
            </circle>
          ))}
        </svg>
      )}
      <Legend
        rows={list.topics}
        colors={colors}
        href={href}
        outliers={outliers}
      />
    </div>
  );
}
