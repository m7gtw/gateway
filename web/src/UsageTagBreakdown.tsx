import { Help } from "./Help";
import { number, type Report } from "./api";
export function UsageTagBreakdown({ report }: { report: Report }) {
  if (!report.tag_dimension) return null;
  return (
    <section className="panel usage-tag-breakdown" aria-label="Usage by tag">
      <div className="heading-with-help">
        <h2>Usage by tag · {report.tag_dimension}</h2>
        <Help>
          Client-declared metadata within the authorized interval. Empty labels
          mean untagged events. Top {report.dimension_limit || 20}; this is not
          a billing dimension or proof of origin.
        </Help>
      </div>

      {report.truncated_dimensions?.includes("by_tag") && (
        <p>Additional values are omitted from this ranking.</p>
      )}
      <div
        className="usage-tag-table"
        role="region"
        aria-label="Tag usage table"
        tabIndex={0}
      >
        <table>
          <thead>
            <tr>
              <th>Value</th>
              <th>Requests</th>
              <th>Errors</th>
              <th>Reported tokens</th>
              <th>P95 latency</th>
            </tr>
          </thead>
          <tbody>
            {(report.by_tag || []).map((row) => (
              <tr key={row.name}>
                <td>{row.name || "Untagged"}</td>
                <td>{number(row.requests)}</td>
                <td>{number(row.errors)}</td>
                <td>
                  {row.token_reports
                    ? `${number(row.input_tokens + row.output_tokens)} · ${number(row.token_reports)} reports`
                    : "Not reported"}
                </td>
                <td>
                  {row.requests &&
                  row.p95_latency_ms !== undefined &&
                  Number.isFinite(row.p95_latency_ms)
                    ? `${number(row.p95_latency_ms)} ms`
                    : "Unavailable"}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  );
}
