import { useEffect, useState } from "react";
import { api, number, type Config } from "./api";

type Day = {
  day: string;
  requests: number;
  errors: number;
  input_tokens: number;
  output_tokens: number;
};
type Report = { days: Day[]; missing_days: string[]; built_at?: string };

// DailyRollups shows the last 30 UTC days from prebuilt rollups. Days not
// built yet are named as missing, never drawn as zero.
export function DailyRollups({
  config,
  team,
  organization = "",
}: {
  config: Config;
  team: string;
  // An organization administrator's own organization, read whole when no
  // team is chosen.
  organization?: string;
}) {
  const [report, setReport] = useState<Report | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    let live = true;
    // A new selection starts clean: a refusal of the previous one (the
    // whole organization under feature plans) must not outlive it.
    setError("");
    setReport(null);
    const to = new Date();
    const from = new Date(to.getTime() - 29 * 86400000);
    const q = new URLSearchParams({
      from: from.toISOString().slice(0, 10),
      to: to.toISOString().slice(0, 10),
    });
    if (team) q.set("team", team);
    else if (organization) q.set("organization", organization);
    api<Report>(`/analytics/rollups?${q}`)
      .then((r) => live && setReport(r))
      .catch((e) => live && setError((e as Error).message));
    return () => {
      live = false;
    };
  }, [team, organization, config.version]);
  if (error)
    return (
      <div className="identity-message" role="alert">
        {error}
      </div>
    );
  if (!report) return null;
  return (
    <section className="panel daily-rollups" aria-label="Daily rollups">
      <div className="panel-head">
        <h3>Daily rollups · last 30 days</h3>
        <small>
          {report.built_at
            ? `Built ${new Date(report.built_at).toLocaleString()}`
            : "Not built yet"}
          {report.missing_days.length
            ? ` · ${report.missing_days.length} day(s) not built`
            : ""}
        </small>
      </div>
      <div className="daily-rollups-table">
        <table>
          <thead>
            <tr>
              <th>Day (UTC)</th>
              <th>Requests</th>
              <th>Errors</th>
              <th>Input tokens</th>
              <th>Output tokens</th>
            </tr>
          </thead>
          <tbody>
            {report.days.map((d) => (
              <tr key={d.day}>
                <td>{d.day}</td>
                <td>{number(d.requests)}</td>
                <td>{number(d.errors)}</td>
                <td>{number(d.input_tokens)}</td>
                <td>{number(d.output_tokens)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  );
}
