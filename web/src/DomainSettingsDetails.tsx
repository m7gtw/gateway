import type { InfrastructureSnapshot, DomainBootSetting } from "./api";
import {
  domainSpecs,
  readDomainPolicy,
  readIntegrationPolicy,
  type DomainGroup,
} from "./domainSettings";

function PolicyRows({
  group,
  settings,
}: {
  group: DomainGroup;
  settings?: DomainBootSetting[];
}) {
  return (
    <div>
      {domainSpecs[group].map(([, label, fallback], i) => (
        <div className="setting-row" key={label}>
          <div>
            <strong>{label}</strong>
            <small>
              Default {fallback} ·{" "}
              {settings?.[i].source === "yaml"
                ? "YAML"
                : settings?.[i].source === "default"
                  ? "Default"
                  : "Source unavailable"}{" "}
              · Rollout required
            </small>
          </div>
          <span>{settings?.[i].value ?? "Unavailable"}</span>
        </div>
      ))}
    </div>
  );
}

// Only safe typed metadata is rendered. Invalid/extra response data is never
// echoed; denied global snapshots are cleared by the enclosing settings page.
export function DomainSettingsDetails({
  snapshot,
}: {
  snapshot?: InfrastructureSnapshot;
}) {
  const realtime = readDomainPolicy(
    "realtime",
    snapshot?.realtime_settings,
    snapshot?.parameter_catalog,
  );
  const vector = readDomainPolicy(
    "vector_stores",
    snapshot?.vector_settings,
    snapshot?.parameter_catalog,
  );
  const integrations = readIntegrationPolicy(
    snapshot?.integration_settings,
    snapshot?.parameter_catalog,
  );
  return (
    <details
      className="panel settings-panel"
      aria-label="Session, vector and integration policies"
    >
      <summary className="panel-head">
        <strong>Inspect session, vector and integration policies</strong>
      </summary>
      <p className="feature-help">
        Decoded boot policy, not live sessions, stored content or integration
        health. Existing operational flags control use. Changes require a
        rollout; connected Realtime sessions retain their snapshot. No keys,
        targets or secret references are shown.
      </p>
      <div className="settings-list">
        <section aria-label="Realtime startup policy">
          <h3>
            Realtime ·{" "}
            {realtime
              ? realtime.enabled
                ? "Enabled"
                : "Disabled"
              : "Unavailable"}
          </h3>
          <PolicyRows group="realtime" settings={realtime?.settings} />
        </section>
        <section aria-label="Vector startup policy">
          <h3>
            Vector stores ·{" "}
            {vector ? (vector.enabled ? "Enabled" : "Disabled") : "Unavailable"}
          </h3>
          <PolicyRows group="vector_stores" settings={vector?.settings} />
        </section>
        <section aria-label="External integration startup policy">
          <h3>External integrations</h3>
          <p className="feature-help">
            Secret manager ·{" "}
            {integrations
              ? integrations.secret_manager.enabled
                ? "Enabled"
                : "Disabled"
              : "Unavailable"}{" "}
            ·{" "}
            {integrations?.secret_manager.configured === true
              ? "Declared"
              : integrations?.secret_manager.configured === false
                ? "Not declared"
                : "Declaration unavailable"}
            {integrations?.secret_manager.kind
              ? ` · ${integrations.secret_manager.kind}`
              : ""}
          </p>
          <PolicyRows
            group="secret_manager"
            settings={integrations?.secret_manager.settings}
          />
          <p className="feature-help">
            Log destinations ·{" "}
            {integrations
              ? integrations.log_destinations.enabled
                ? "Enabled"
                : "Disabled"
              : "Unavailable"}{" "}
            · {integrations?.log_destinations.configured_count ?? "Unavailable"}{" "}
            declared
          </p>
          {integrations?.log_destinations.entries.map((entry, i) => (
            <section aria-label={`Log destination policy ${i + 1}`} key={i}>
              <h4>
                Destination {i + 1} · {entry.type ?? "Type unavailable"}
              </h4>
              <PolicyRows group="log_destinations" settings={entry.settings} />
            </section>
          ))}
          {!integrations && (
            <p className="feature-help">
              Log destination policies unavailable.
            </p>
          )}
        </section>
      </div>
    </details>
  );
}
