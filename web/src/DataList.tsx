import type { CSSProperties, ReactNode } from "react";
import "./dataDisplay.css";

export type ListColumn = {
  label: string;
  // A grid track weight ("1.7fr") or a fixed size ("96px"). Never a
  // content-sized track: the header and each row are separate grids, so
  // only content-independent tracks line up.
  width?: string;
  // Numbers align right with tabular numerals.
  numeric?: boolean;
};

// DataList is the list of the evaluation screens. Its header and
// its rows read the same column tracks from one custom property, so a
// header can no longer drift from its data: before, the header used plain
// `fr` tracks and the rows `minmax(0, fr)` ones, and lists with fewer
// columns than the default five were laid on the default grid. The column
// of row actions has a header too ("Actions").
export function DataList({
  label,
  columns,
  children,
  className = "",
  records,
}: {
  label: string;
  columns: ListColumn[];
  children: ReactNode;
  className?: string;
  records?: boolean;
}) {
  const style = {
    "--identity-columns": columns
      .map((c) => `minmax(0, ${c.width || "1fr"})`)
      .join(" "),
  } as CSSProperties;
  return (
    <div
      className={`panel identity-list data-list ${className}`}
      aria-label={label}
      data-records={records}
      style={style}
    >
      <div className="identity-list-head">
        {columns.map((c) => (
          <span key={c.label} className={c.numeric ? "data-num" : undefined}>
            {c.label}
          </span>
        ))}
      </div>
      {children}
    </div>
  );
}
