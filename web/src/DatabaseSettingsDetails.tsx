import { StartupSettingsDialog } from "./StartupSettingsDialog";
import {
  databaseBootSettings,
  databaseSessionDefaults,
  readDatabaseBootSettings,
} from "./databaseSettings";

export function DatabaseSettingsDetails({
  settings,
  catalog,
}: {
  settings: unknown;
  catalog?: unknown;
}) {
  const rows = readDatabaseBootSettings(settings, catalog);
  return (
    <StartupSettingsDialog
      classPrefix="database-settings"
      triggerLabel="Inspect database startup settings"
      title="Database startup settings"
      rowsLabel="Database settings rows"
      help="Captured boot policy and selected client startup parameters. Changes require a rollout."
      footer={
        <p className="database-settings-scope">
          Connection settings can override the typed session fallbacks. Selected
          startup parameters are not current session values. TLS mode is policy,
          not negotiated TLS; this is not a health result. With migrations at
          startup off, this process only verified the schema.
        </p>
      }
    >
      <section aria-label="Configured database policy">
        <h3>Configured startup policy</h3>
        <table className="boot-settings-table">
          <caption className="boot-settings-caption">
            Configured database policy
          </caption>
          <thead>
            <tr>
              <th scope="col">Parameter</th>
              <th scope="col">Policy value</th>
              <th scope="col">Default</th>
              <th scope="col">Source</th>
            </tr>
          </thead>
          <tbody>
            {databaseBootSettings.map((spec, index) => {
              const row = rows?.configured[index];
              return (
                <tr key={spec.key}>
                  <th scope="row">
                    {spec.label}
                    <code>{spec.key}</code>
                  </th>
                  <td>
                    <span className="boot-settings-mobile-label">
                      Policy value
                    </span>
                    {row?.value ?? "Unavailable"}
                  </td>
                  <td>
                    <span className="boot-settings-mobile-label">Default</span>
                    {spec.default}
                  </td>
                  <td>
                    <span className="boot-settings-mobile-label">Source</span>
                    {row?.source === "yaml"
                      ? "YAML"
                      : row?.source === "default"
                        ? "Default"
                        : row?.source === "environment"
                          ? "Environment"
                          : "Unavailable"}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </section>
      <section aria-label="Selected client startup parameters">
        <h3>Selected client startup parameters</h3>
        <table className="boot-settings-table">
          <caption className="boot-settings-caption">
            Selected client startup parameters
          </caption>
          <thead>
            <tr>
              <th scope="col">Parameter</th>
              <th scope="col">Selected value</th>
              <th scope="col">Source</th>
            </tr>
          </thead>
          <tbody>
            {databaseSessionDefaults.map((spec) => {
              const row = rows?.session_defaults[spec.key];
              return (
                <tr key={spec.key}>
                  <th scope="row">
                    {spec.label}
                    <code>{spec.key}</code>
                  </th>
                  <td>
                    <span className="boot-settings-mobile-label">
                      Selected value
                    </span>
                    {row?.value ?? "Unavailable"}
                  </td>
                  <td>
                    <span className="boot-settings-mobile-label">Source</span>
                    {row?.source === "policy"
                      ? "Typed policy"
                      : row?.source === "connection"
                        ? "Connection setting"
                        : "Unavailable"}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </section>
    </StartupSettingsDialog>
  );
}
