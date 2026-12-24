import { Help } from "./Help";
import {
  readRuntimeBootSettings,
  runtimePolicySettings,
} from "./runtimeSettings";
import "./BootSettingsTable.css";

const sourceLabels = {
  default: "Default",
  yaml: "YAML",
  environment: "Environment",
  runtime: "Runtime",
  derived: "Derived",
};

export function RuntimeSettingsTable({
  settings,
  catalog,
}: {
  settings: unknown;
  catalog?: unknown;
}) {
  const snapshot = readRuntimeBootSettings(settings, catalog);
  const applied = snapshot?.applied;
  const gc = applied?.gc_percent;
  const bytes = applied?.memory_limit_bytes;
  return (
    <section
      className="panel boot-settings-panel"
      aria-label="Go runtime settings"
    >
      <div className="panel-head">
        <h3 aria-label="Go runtime settings">
          Go runtime settings
          <Help>
            Configured policy and observed startup values are separate. Changes
            require a rollout.
          </Help>
        </h3>
        <span className="badge">Startup</span>
      </div>

      <table className="boot-settings-table">
        <caption className="boot-settings-caption">
          Configured runtime policy
        </caption>
        <thead>
          <tr>
            <th scope="col">Parameter</th>
            <th scope="col">Configured value</th>
            <th scope="col">Default</th>
            <th scope="col">Source</th>
          </tr>
        </thead>
        <tbody>
          {runtimePolicySettings.map((spec, index) => {
            const row = snapshot?.configured[index];
            return (
              <tr key={spec.key}>
                <th scope="row">
                  {spec.label}
                  <code>{spec.key}</code>
                </th>
                <td>
                  <span className="boot-settings-mobile-label">
                    Configured value
                  </span>
                  {row?.value ?? "Unavailable"}
                </td>
                <td>
                  <span className="boot-settings-mobile-label">Default</span>
                  {spec.default}
                </td>
                <td>
                  <span className="boot-settings-mobile-label">Source</span>
                  {row?.source ? sourceLabels[row.source] : "Unavailable"}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
      <section
        className="boot-settings-healthcheck"
        aria-label="Applied runtime values"
      >
        <h4>Observed at startup</h4>
        <p
          className="boot-settings-healthcheck-status"
          aria-label="Applied GC percent"
        >
          <strong>GC percent:</strong>{" "}
          {gc == null ? "Unavailable" : gc === -1 ? "-1 (off)" : String(gc)} ·{" "}
          <span>
            {applied?.gc_source
              ? sourceLabels[applied.gc_source]
              : "Unavailable"}
          </span>
        </p>
        <p
          className="boot-settings-healthcheck-status"
          aria-label="Applied memory limit"
        >
          <strong>Memory limit:</strong>{" "}
          {bytes == null
            ? "Unavailable"
            : `${bytes} bytes${bytes === "9223372036854775807" ? " (no soft cap)" : ""}`}{" "}
          ·{" "}
          <span>
            {applied?.memory_source
              ? sourceLabels[applied.memory_source]
              : "Unavailable"}
          </span>
        </p>
        <p className="feature-help">
          {!applied?.memory_source
            ? "Memory-share activity unavailable."
            : applied.memory_source === "derived"
              ? "Memory share is active for this derived startup limit."
              : "Memory share is retained and inactive for this startup limit."}{" "}
          This is a soft Go memory limit, not an RSS cap.
        </p>
      </section>
    </section>
  );
}
