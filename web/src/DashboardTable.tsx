import { figure, label, type WidgetData } from "./dashboards.ts";

// DashboardTable draws a table widget: one row per group, the group first,
// then each metric in its unit. A value there is none of reads "No data".
export function DashboardTable({
  data,
  title,
}: {
  data: WidgetData;
  title: string;
}) {
  const columns = data.columns ?? [];
  const rows = data.rows ?? [];
  if (!rows.length)
    return (
      <p className="dash-chart-empty">
        No measurements reported in this range.
      </p>
    );
  return (
    <div className="table-scroll dash-rows">
      <table aria-label={title}>
        <thead>
          <tr>
            {columns.map((c) => (
              <th key={c} className={c === columns[0] ? "" : "dash-number"}>
                {label(c)}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((row, i) => (
            <tr key={i}>
              {row.map((v, j) =>
                j === 0 ? (
                  <td key={j} className="strong-cell">
                    {v === "" || v === null ? "(none)" : String(v)}
                  </td>
                ) : (
                  <td key={j} className="dash-number">
                    {figure(v, data.units?.[columns[j]] ?? "count")}
                  </td>
                ),
              )}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
