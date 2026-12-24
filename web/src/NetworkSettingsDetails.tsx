import { StartupSettingsDialog } from "./StartupSettingsDialog";
import {
  networkBootSettings,
  readNetworkBootSettings,
} from "./networkSettings";

export function NetworkSettingsDetails({
  settings,
  catalog,
}: {
  settings: unknown;
  catalog?: unknown;
}) {
  const rows = readNetworkBootSettings(settings, catalog);
  return (
    <StartupSettingsDialog
      classPrefix="network-settings"
      title="Network startup settings"
      rowsLabel="Network settings rows"
      help="Startup snapshot. Model deadlines and stream clocks can differ. Changes require a rollout."
      additionalHelp="IPv4 controls the gateway TCP first hop, including a proxy; it does not describe the proxy’s downstream connection. These are not health or live-socket observations."
    >
      {[true, false].map((policy) => (
        <section
          key={String(policy)}
          aria-label={
            policy ? "Global network policy" : "Transport startup options"
          }
        >
          <h3>
            {policy ? "Global network policy" : "Transport startup options"}
          </h3>
          <table className="boot-settings-table">
            <caption className="boot-settings-caption">
              {policy ? "Global network policy" : "Transport startup options"}
            </caption>
            <thead>
              <tr>
                <th scope="col">Parameter</th>
                <th scope="col">Startup value</th>
                <th scope="col">Default</th>
                <th scope="col">Source</th>
              </tr>
            </thead>
            <tbody>
              {networkBootSettings.map((spec, index) => {
                if (spec.policy !== policy) return null;
                const row = rows?.[index];
                return (
                  <tr key={spec.key}>
                    <th scope="row">
                      {spec.label}
                      <code>{spec.key}</code>
                      <small className="muted">
                        {spec.kind === "boolean"
                          ? "Boolean: false or true"
                          : `Applied range: ${spec.minimum}–${spec.maximum}`}
                        {spec.kind === "integer"
                          ? " · YAML 0 uses the default"
                          : ""}
                      </small>
                    </th>
                    <td>
                      <span className="boot-settings-mobile-label">
                        Startup value
                      </span>
                      {row?.value ?? "Unavailable"}
                    </td>
                    <td>
                      <span className="boot-settings-mobile-label">
                        Default
                      </span>
                      {String(spec.default)}
                    </td>
                    <td>
                      <span className="boot-settings-mobile-label">Source</span>
                      {row?.source === "yaml"
                        ? "YAML"
                        : row?.source === "default"
                          ? "Default"
                          : "Unavailable"}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </section>
      ))}
    </StartupSettingsDialog>
  );
}
