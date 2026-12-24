import { Help } from "./Help";
import { ArrowRight } from "lucide-react";
import { compact, number, type Config, type Report } from "./api";
import { ratio } from "./analyticsQuery";
import { formerTeamLabel } from "./formerTeams";
import { ScrollTable } from "./ScrollTable";

// OrganizationTeams is the all-teams view of an organization administrator:
// the organization's total of the selection, then each team's part
// of it. The rows are the report's own by-team ranking, read by the server
// through the organization on each row, so a team that left is listed with
// what it recorded there and nothing of another organization can appear.
export function OrganizationTeams({
  config,
  report,
  onTeam,
  onLogs,
}: {
  config: Pick<Config, "former_teams">;
  report: Report;
  // Narrows the screen to one team.
  onTeam: (team: string) => void;
  // Opens one team's requests in the request log; absent without it.
  onLogs?: (team: string) => void;
}) {
  const total = report.summary;
  const former = new Map((config.former_teams || []).map((t) => [t.id, t]));
  const rows = [...report.by_team].sort(
    (a, b) => b.requests - a.requests || a.name.localeCompare(b.name),
  );
  return (
    <section
      className="panel analysis-breakdown"
      aria-label="Organization usage by team"
    >
      <div className="analysis-section-head">
        <div>
          <div className="eyebrow">YOUR ORGANIZATION</div>
          <div className="heading-with-help">
            <h2>All teams: {number(total.requests)} requests</h2>
            <Help>
              The figures above are your organization's total for this
              selection. Each row is one team's part of it.{" "}
              {report.truncated_dimensions?.includes("by_team")
                ? "Only the 20 teams with the most requests are listed; the total counts every team. "
                : ""}
              Choose a team to see its models, keys and requests.
            </Help>
          </div>
        </div>
        <span className="muted">
          {total.token_reports
            ? compact(total.input_tokens + total.output_tokens) +
              " reported tokens"
            : "No token counters reported"}{" "}
          · {number(total.errors)} errors
        </span>
      </div>

      <ScrollTable label="Teams" sticky stack="sm">
        <table className="data-table analysis-table">
          <thead>
            <tr>
              <th>Team</th>
              <th>Requests / share</th>
              <th>Reported tokens</th>
              <th>Error rate</th>
              <th>Open</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((item) => {
              const error = ratio(item.errors, item.requests);
              const left = former.get(item.name);
              return (
                <tr key={item.name}>
                  <td data-label="Team">
                    <strong>
                      {left
                        ? formerTeamLabel(left)
                        : item.name || "Unattributed"}
                    </strong>
                    {left && <small>{item.name}</small>}
                  </td>
                  <td data-label="Requests / share">
                    <strong>{number(item.requests)}</strong>
                    <small>
                      {(ratio(item.requests, total.requests) ?? 0).toFixed(1)}%
                      of the organization
                    </small>
                  </td>
                  <td data-label="Reported tokens">
                    {!item.token_reports
                      ? "Not reported"
                      : compact(item.input_tokens + item.output_tokens)}
                    <small>
                      {item.token_reports
                        ? compact(item.input_tokens) +
                          " in · " +
                          compact(item.output_tokens) +
                          " out"
                        : "Input/output counters unavailable"}
                    </small>
                  </td>
                  <td data-label="Error rate">
                    <span
                      className={
                        item.errors ? "analysis-error" : "analysis-success"
                      }
                    >
                      {error === null ? "—" : error.toFixed(1) + "%"}
                    </span>
                    <small>{number(item.errors)} errors</small>
                  </td>
                  <td data-label="Open">
                    {item.name && (
                      <button
                        className="identity-button"
                        onClick={() => onTeam(item.name)}
                        aria-label={"Show only team " + item.name}
                      >
                        Show this team <ArrowRight size={13} />
                      </button>
                    )}
                    {onLogs && item.name && (
                      <button
                        className="identity-button"
                        onClick={() => onLogs(item.name)}
                        aria-label={"Inspect requests of team " + item.name}
                      >
                        Inspect requests <ArrowRight size={13} />
                      </button>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </ScrollTable>
      {!rows.length && (
        <p className="analysis-no-results" role="status">
          No team of your organization recorded a request in this selection.
        </p>
      )}
    </section>
  );
}
