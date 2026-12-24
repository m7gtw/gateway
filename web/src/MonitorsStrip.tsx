import { useEffect, useState } from "react";
import { api } from "./api";
import { monitorCounts, type MonitorList } from "./monitors.ts";
import "./monitors.css";

// MonitorsStrip says how many monitors the reader's teams have in each
// state and opens Evals > Monitors on the ones in alert. It
// shows nothing while there is no monitor.
export function MonitorsStrip({ version }: { version?: string | number }) {
  const [list, setList] = useState<MonitorList | null>(null);
  useEffect(() => {
    let current = true;
    api<MonitorList>("/monitors")
      .then((r) => current && setList(r))
      .catch(() => current && setList(null));
    return () => {
      current = false;
    };
  }, [version]);
  if (!list || list.monitors.length === 0) return null;
  const c = monitorCounts(list.monitors);
  const parts = [
    c.alert ? `${c.alert} in alert` : "",
    c.warn ? `${c.warn} in warning` : "",
    `${c.ok} OK`,
    c.paused ? `${c.paused} paused` : "",
  ].filter(Boolean);
  const worst = c.alert ? "alert" : c.warn ? "warn" : "";
  return (
    <details className="feature-group">
      <summary>Evaluation monitors</summary>
      <p className="monitors-strip" data-testid="monitors-strip" role="status">
        <strong>Monitors</strong>
        <span>{parts.join(" · ")}</span>
        <a href={`#/evals?tab=monitors${worst ? `&state=${worst}` : ""}`}>
          {worst ? "Open the ones that need attention" : "Open monitors"}
        </a>
      </p>
    </details>
  );
}
