import { httpBootSettings, readHTTPBootSettings } from "./bootSettings";
import { healthcheckTargetStatus } from "./healthcheckTarget";
import "./BootSettingsTable.css";

const sources = {
  default: "Default",
  yaml: "YAML",
  environment: "Environment",
};

export function BootSettingsTable({
  settings,
  healthcheckTarget,
  catalog,
}: {
  settings: unknown;
  healthcheckTarget: unknown;
  catalog?: unknown;
}) {
  const rows = readHTTPBootSettings(settings, catalog);
  return (
    <section className="panel boot-settings-panel" aria-label="Boot settings">
      <div className="panel-head">
        <h3>Boot settings</h3>
        <span className="badge">HTTP server</span>
      </div>
      <p className="feature-help boot-settings-help">
        Applied to this replica at startup. Changes require a rollout. Request
        reading and idle connections have separate budgets from response
        generation. The listen backlog takes effect on Windows only; Linux and
        macOS keep their kernel limit (somaxconn).
      </p>
      <table className="boot-settings-table">
        <caption className="boot-settings-caption">
          Applied HTTP server settings
        </caption>
        <thead>
          <tr>
            <th scope="col">Parameter</th>
            <th scope="col">Applied value</th>
            <th scope="col">Default</th>
            <th scope="col">Source</th>
          </tr>
        </thead>
        <tbody>
          {httpBootSettings.map((spec, index) => {
            const row = rows?.[index];
            return (
              <tr key={spec.key}>
                <th scope="row">
                  {spec.label}
                  <code>{spec.key}</code>
                  <small className="muted">
                    Allowed: {spec.minimum}–{spec.maximum}
                  </small>
                </th>
                <td>
                  <span className="boot-settings-mobile-label">
                    Applied value
                  </span>
                  {row?.value ?? "Unavailable"}
                </td>
                <td>
                  <span className="boot-settings-mobile-label">Default</span>
                  {spec.default}
                </td>
                <td>
                  <span className="boot-settings-mobile-label">Source</span>
                  {row?.source ? sources[row.source] : "Unavailable"}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
      <section
        className="boot-settings-healthcheck"
        aria-labelledby="startup-healthcheck-heading"
      >
        <h4 id="startup-healthcheck-heading">Startup healthcheck selection</h4>
        <p className="boot-settings-healthcheck-status">
          {healthcheckTargetStatus(healthcheckTarget)}
        </p>
        <p className="feature-help">
          Destination private; not a health result. Roll out changes to update
          this startup summary. The healthcheck command resolves its own
          environment and configuration file when invoked.
        </p>
      </section>
    </section>
  );
}
