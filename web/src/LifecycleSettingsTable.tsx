import {
  lifecycleBootSettings,
  readLifecycleBootSettings,
} from "./lifecycleSettings";
import "./BootSettingsTable.css";

const sourceLabels = {
  default: "Default",
  yaml: "YAML",
  environment: "Environment",
};

export function LifecycleSettingsTable({
  settings,
  catalog,
}: {
  settings: unknown;
  catalog?: unknown;
}) {
  const rows = readLifecycleBootSettings(settings, catalog);
  return (
    <section
      className="panel boot-settings-panel"
      aria-label="Lifecycle settings"
    >
      <div className="panel-head">
        <h3>Lifecycle settings</h3>
        <span className="badge">Graceful shutdown</span>
      </div>
      <p className="feature-help boot-settings-help">
        Applied to this replica at startup. Changes require a rollout.
      </p>
      <table className="boot-settings-table">
        <caption className="boot-settings-caption">
          Applied lifecycle durations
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
          {lifecycleBootSettings.map((spec, index) => {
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
                  {row?.default ?? spec.default}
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
    </section>
  );
}
