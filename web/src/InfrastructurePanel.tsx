import { Help } from "./Help";
import { readAdmissionSettings } from "./admissionSettings";
import type { InfrastructureSnapshot } from "./api";
import { otlpStatus } from "./otlpStatus";
import { readLoggingBootSetting } from "./loggingSettings";
import { readPoolBootSettings, poolBootDefinitions } from "./poolSettings";
import { NetworkSettingsDetails } from "./NetworkSettingsDetails";
import { InferenceHttpSettings } from "./InferenceHttpSettings";
import { SourceIPStartupPanel } from "./SourceIPStartupPanel";
import { KeyRotationStatus } from "./KeyRotationStatus";
import { DatabaseSettingsDetails } from "./DatabaseSettingsDetails";
import { ControlSyncStatus } from "./ControlSyncStatus";
import { startupSource } from "./startupSource";

function limitSource(source: unknown): string {
  switch (source) {
    case "default":
      return "Default";
    case "derived":
      return "Derived";
    case "yaml":
      return "YAML";
    case "console":
      return "Console";
    default:
      return "Unavailable";
  }
}

const consoleLoginLabels: Record<string, string> = {
  token: "shared token",
  personal_token: "personal tokens",
  oidc: "OIDC",
  saml: "SAML",
};

// Known method IDs only; an unknown or malformed entry is not echoed.
function consoleLoginMethods(methods: unknown): string {
  if (!Array.isArray(methods)) return "";
  return methods
    .filter(
      (m): m is string =>
        typeof m === "string" &&
        Object.prototype.hasOwnProperty.call(consoleLoginLabels, m),
    )
    .map((m) => consoleLoginLabels[m])
    .join(", ");
}

function limitValue(value: unknown, unit = "", allowZero = false): string {
  if (
    typeof value !== "number" ||
    !Number.isSafeInteger(value) ||
    value < (allowZero ? 0 : 1)
  )
    return "Unavailable";
  return `${value}${unit === "%" ? "%" : unit ? ` ${unit}` : ""}`;
}

export function InfrastructurePanel({
  snapshot,
  showPoolSettings = false,
  showNetworkSettings = false,
  showDatabaseSettings = false,
  showLoggingSettings = false,
}: {
  snapshot?: InfrastructureSnapshot;
  showPoolSettings?: boolean;
  showNetworkSettings?: boolean;
  showDatabaseSettings?: boolean;
  showLoggingSettings?: boolean;
}) {
  if (!snapshot) return null;
  const { network, database, cache, logging, telemetry } = snapshot;
  const pools = showPoolSettings
    ? readPoolBootSettings(snapshot.pool_settings, snapshot.parameter_catalog)
    : null;
  const poolValue = (index: number) => pools?.[index].value ?? "Unavailable";
  const poolSource = (index: number) => limitSource(pools?.[index].source);
  const logLevel = showLoggingSettings
    ? readLoggingBootSetting(
        snapshot.logging_settings,
        snapshot.parameter_catalog,
      )
    : null;
  const relayEnabled = network.stream_admission_enabled;
  const admission = readAdmissionSettings(network, snapshot.parameter_catalog);
  const sources = admission.sources;
  const memory =
    network.memory_limit_mib === 0
      ? "No cgroup limit detected"
      : typeof network.memory_limit_mib === "number" &&
          Number.isSafeInteger(network.memory_limit_mib) &&
          network.memory_limit_mib > 0
        ? `Memory limit ${network.memory_limit_mib} MiB`
        : "Memory limit unavailable";
  return (
    <>
      <section
        className="panel settings-panel infrastructure-panel"
        aria-label="Infrastructure configuration"
      >
        <div className="panel-head">
          <h3 aria-label="Infrastructure">
            Infrastructure
            <Help>
              Infrastructure settings require a rollout; enabled stream timeout
              management applies to new streams at runtime. Local and hosted
              services use the same contracts. Endpoints, credentials and
              mounted secret paths are private.
            </Help>
          </h3>
          <span className="badge">Effective settings</span>
        </div>

        <div className="settings-list">
          <div className="setting-row">
            <div>
              <div className="database-settings-heading">
                <strong>
                  Database ·{" "}
                  <span aria-label="Database engine">
                    {database?.engine ?? "Unavailable"}
                  </span>{" "}
                  ·{" "}
                  {database
                    ? database.configured
                      ? "Configured"
                      : "Disabled"
                    : "Unavailable"}
                </strong>
                {showDatabaseSettings && (
                  <DatabaseSettingsDetails
                    settings={snapshot.database_settings}
                    catalog={snapshot.parameter_catalog}
                  />
                )}
              </div>
              <small>
                {/* The engine's source (value and source) sits on this
                line, not in the heading, where it wrapped the title beside
                the inspect button at 390 px. At that width it can still wrap
                this line once more when every pool value is Unavailable. */}
                {database?.engine_source && (
                  <>
                    Engine{" "}
                    <span aria-label="Database engine source">
                      {database.engine_source}
                    </span>{" "}
                    ·{" "}
                  </>
                )}
                {showPoolSettings ? (
                  <>
                    Pool limits {poolValue(2)}–{poolValue(1)} ·{" "}
                    <span aria-label="Database minimum source">
                      {poolSource(2)}
                    </span>
                    /
                    <span aria-label="Database maximum source">
                      {poolSource(1)}
                    </span>{" "}
                    · defaults {poolBootDefinitions[2].default}–
                    {poolBootDefinitions[1].default}
                  </>
                ) : database ? (
                  <>
                    Pool {database.min_connections}–{database.max_connections}
                  </>
                ) : (
                  <>Pool unavailable</>
                )}
                {database ? (
                  <>
                    {" "}
                    · TLS {database.tls_mode} · connect{" "}
                    {database.connect_timeout} · acquire{" "}
                    {database.acquire_timeout}
                    {database.admission_timeout
                      ? ` · admission ${database.admission_timeout}`
                      : null}
                    {database.admin_timeout
                      ? ` · console steps ${database.admin_timeout} · background steps ${database.background_timeout} · lock wait ${database.lock_timeout}`
                      : null}
                    {database.admission_reserved_connections !== undefined
                      ? ` · ${database.admission_reserved_connections} reserved for admission, at most ${database.admin_max_connections} console and ${database.background_max_connections} background`
                      : null}
                  </>
                ) : (
                  // A replica older than answers without this object:
                  // the row says so instead of failing the whole page.
                  <> · settings unavailable from this replica</>
                )}
              </small>
              {database?.failover_warning ? (
                // A failover URL whose connect_timeout does not fit
                // the request bound; only counts and durations are shown.
                <p className="mfa-warning" role="note">
                  Failover risk: the database URL lists{" "}
                  {database.failover_warning.hosts} hosts and connect{" "}
                  {database.failover_warning.connect_timeout} is not below the
                  request bound {database.failover_warning.request_bound}{" "}
                  (acquire {database.failover_warning.acquire_timeout},
                  admission {database.failover_warning.admission_timeout}).
                  After a failover, requests that need a new connection fail
                  until the pool refills. Set storage.database.connect_timeout
                  below the bound, for example 1s.
                </p>
              ) : null}
            </div>
          </div>
          <ControlSyncStatus value={snapshot.control_sync} />
          <div className="setting-row">
            <div>
              <strong>
                Response cache · {cache.backend}
                {cache.source === "console" ? " (console)" : ""} ·{" "}
                {cache.enabled ? "Enabled" : "Disabled"}
              </strong>
              <small>
                {cache.shared ? "Shared backend" : "Per-process memory"}.
                Response caching does not store the authorization ledger.
                {cache.semantic_shared
                  ? " The chat answer cache is kept on this backend."
                  : ""}
              </small>
            </div>
          </div>
          <div className="setting-row">
            <div>
              <div className="network-settings-heading">
                <strong>Upstream network</strong>
                {showNetworkSettings && (
                  <NetworkSettingsDetails
                    settings={snapshot.network_settings}
                    catalog={snapshot.parameter_catalog}
                  />
                )}
              </div>
              {showPoolSettings && (
                <small aria-label="HTTP connection ceiling">
                  HTTP connections/host:{" "}
                  {pools?.[0].value === "0"
                    ? "No extra connection ceiling"
                    : poolValue(0)}{" "}
                  ·{" "}
                  <span aria-label="HTTP ceiling source">{poolSource(0)}</span>{" "}
                  · default {poolBootDefinitions[0].default} (no extra ceiling)
                </small>
              )}
              <small>
                Operation {network.request_timeout} · headers{" "}
                {network.response_header_timeout} · connect{" "}
                {network.connect_timeout}
              </small>
              <small>
                Proxy {network.proxy_configured ? "Configured" : "Disabled"} ·
                custom CA{" "}
                {network.custom_ca_configured ? "Configured" : "Disabled"} ·
                mTLS{" "}
                {network.client_certificate_configured
                  ? "Configured"
                  : "Disabled"}{" "}
                · IPv4 only {network.force_ipv4 ? "Enabled" : "Disabled"}
              </small>
              {typeof network.max_request_body_mib === "number" && (
                <small aria-label="Configured inference limits">
                  network.max_request_body_mib{" "}
                  {network.max_request_body_mib
                    ? `${network.max_request_body_mib} MiB`
                    : "unset (route defaults)"}{" "}
                  · network.client_keepalive_interval{" "}
                  {network.client_keepalive_interval &&
                  network.client_keepalive_interval !== "0s"
                    ? network.client_keepalive_interval
                    : "unset (no keepalive)"}
                  . Restart required to change; the applied values are in
                  Inference HTTP below.
                </small>
              )}
              <small>
                Admission {limitValue(admission.max_inflight_requests)}{" "}
                concurrent ·{" "}
                {limitValue(admission.max_buffered_request_mib, "MiB")} buffered
                · wait {network.inflight_wait || "Unavailable"}
              </small>
              <small>
                Request buffer source:{" "}
                {limitSource(sources?.max_buffered_request_mib)}
                {" · "}
                {memory}
              </small>
              <small>
                Detached relay admission ·{" "}
                {relayEnabled === true
                  ? "Enabled"
                  : relayEnabled === false
                    ? "Disabled"
                    : "Unavailable"}
              </small>
              {relayEnabled === true && (
                <>
                  <small>
                    Relay room{" "}
                    {limitValue(admission.max_relay_streams, "", true)} ·{" "}
                    {limitSource(sources?.max_relay_streams)} · buffer{" "}
                    {limitValue(admission.max_relay_buffer_mib, "MiB")} ·{" "}
                    {limitSource(sources?.max_relay_buffer_mib)}
                  </small>
                  <small>
                    Memory share{" "}
                    {limitValue(admission.admission_memory_percent, "%")} ·{" "}
                    {limitSource(sources?.admission_memory_percent)} ·
                    reservation{" "}
                    {limitValue(admission.stream_reservation_kib, "KiB/relay")}{" "}
                    · {limitSource(sources?.stream_reservation_kib)}
                  </small>
                  {admission.max_relay_streams === 0 && (
                    <small>
                      No detached relay capacity; streams retain generation
                      slots.
                    </small>
                  )}
                  {network.over_memory_share === true && (
                    <small role="status">
                      <b>Warning:</b> admission budgets exceed the memory share.
                    </small>
                  )}
                  {typeof network.over_memory_share !== "boolean" && (
                    <small>Memory-share check unavailable.</small>
                  )}
                </>
              )}
              <small>Admission settings require a restart to change.</small>
              <small>
                Independent stream clocks ·{" "}
                {network.stream_timeouts_enabled === true
                  ? "Enabled"
                  : network.stream_timeouts_enabled === false
                    ? "Disabled; streams use the request deadline"
                    : "Unavailable"}
              </small>
              {network.stream_timeouts_enabled === true && (
                <small>
                  First byte{" "}
                  {network.stream_first_byte_timeout || "Unavailable"} (
                  {limitSource(
                    network.stream_timeout_sources?.stream_first_byte_timeout,
                  )}
                  ) · idle {network.stream_idle_timeout || "Unavailable"} (
                  {limitSource(
                    network.stream_timeout_sources?.stream_idle_timeout,
                  )}
                  ) · maximum {network.stream_max_duration || "Unavailable"} (
                  {limitSource(
                    network.stream_timeout_sources?.stream_max_duration,
                  )}
                  ) · client stall{" "}
                  {network.client_write_stall_timeout || "Unavailable"} (
                  {limitSource(
                    network.stream_timeout_sources?.client_write_stall_timeout,
                  )}
                  )
                </small>
              )}
            </div>
          </div>
          <div className="setting-row">
            <div>
              <strong>
                Structured logs · {logging.format}
                {showLoggingSettings && (
                  <>
                    {" "}
                    ·{" "}
                    {logLevel?.value ? (
                      <>
                        <span aria-label="Applied logging level">
                          {logLevel.value}
                        </span>{" "}
                        (
                        <span aria-label="Logging level source">
                          {limitSource(logLevel.source)}
                        </span>
                        )
                      </>
                    ) : (
                      <span aria-label="Logging level and source">
                        Unavailable
                      </span>
                    )}
                  </>
                )}
              </strong>
              <small>
                {showLoggingSettings ? (
                  <>
                    <span aria-label="Logging level default">Default info</span>{" "}
                    · restart required; no payloads or credentials.
                  </>
                ) : (
                  <>
                    Level {logging.level} · request payloads and credentials are
                    excluded.
                  </>
                )}
              </small>
              <small>
                OTLP logs · {otlpStatus(telemetry?.logs)}; traces ·{" "}
                {otlpStatus(telemetry?.traces)}
                {telemetry?.metrics && (
                  <>; metrics · {otlpStatus(telemetry.metrics)}</>
                )}
                . Restart required; not a health check.
              </small>
              {telemetry?.otlp && (
                <small data-testid="otlp-resource">
                  Resource: service.name {telemetry.otlp.service_name}
                  {telemetry.otlp.service_instance_id
                    ? ` · service.instance.id ${telemetry.otlp.service_instance_id} (${telemetry.otlp.service_instance_id_source}, this replica)`
                    : ""}
                  {telemetry.otlp.service_version
                    ? ` · service.version ${telemetry.otlp.service_version} (${telemetry.otlp.service_version_source})`
                    : ""}
                  {telemetry.otlp.deployment_environment
                    ? ` · deployment.environment.name ${telemetry.otlp.deployment_environment} (${telemetry.otlp.deployment_environment_source})`
                    : " · no deployment.environment (telemetry.otlp.deployment_environment)"}
                  {telemetry.otlp.console_url
                    ? ` · spans link to ${telemetry.otlp.console_url} (gateway.console.url)`
                    : " · no console link on spans (telemetry.otlp.console_url)"}
                </small>
              )}
            </div>
          </div>
          {snapshot.inference_http && (
            <InferenceHttpSettings settings={snapshot.inference_http} />
          )}
          {logging.request_events && (
            <div className="setting-row">
              <div>
                <strong>
                  Request audit events ·{" "}
                  <span aria-label="Request events destination">
                    {logging.request_events.destination === "stdout"
                      ? "stdout"
                      : logging.request_events.destination === "off"
                        ? "Off"
                        : "Unavailable"}
                  </span>{" "}
                  (
                  <span aria-label="Request events source">
                    {limitSource(logging.request_events.source)}
                  </span>
                  )
                </strong>
                <small aria-label="Request events writer">
                  {logging.request_events.active === true
                    ? "Writer active in this process"
                    : "No writer in this process"}
                  {Number.isSafeInteger(logging.request_events.schema_version)
                    ? ` · gateway.request schema v${logging.request_events.schema_version}`
                    : ""}
                </small>
                <small>
                  logging.request_events · default off · restart required. One
                  JSON line per finished inference request, metadata only; not
                  proof that a pipeline receives it.
                </small>
              </div>
            </div>
          )}
          {logging.write_mode && (
            <div className="setting-row">
              <div>
                <strong>
                  Log writes ·{" "}
                  <span aria-label="Log write mode">
                    {logging.write_mode.mode === "async"
                      ? "Asynchronous"
                      : logging.write_mode.mode === "sync"
                        ? "Synchronous"
                        : "Unavailable"}
                  </span>{" "}
                  (
                  <span aria-label="Log write mode source">
                    {limitSource(logging.write_mode.source)}
                  </span>
                  )
                </strong>
                <small aria-label="Log write queue">
                  {logging.write_mode.active === true
                    ? Number.isSafeInteger(logging.write_mode.queue_capacity)
                      ? `Queue active in this process · ${logging.write_mode.queue_capacity} records`
                      : "Queue active in this process"
                    : "Written on the logging goroutine in this process"}
                </small>
                <small>
                  logging.write_mode · default async · restart required. Async
                  keeps the order, makes a caller wait when the queue is full
                  and flushes it at shutdown; sync writes each line before the
                  caller goes on.
                </small>
              </div>
            </div>
          )}
          {snapshot.listen && (
            <div className="setting-row">
              <div>
                <strong>
                  Listen address{" "}
                  <span aria-label="Listen address">
                    {snapshot.listen.address ?? "Unavailable"}
                  </span>{" "}
                  (
                  <span aria-label="Listen address source">
                    {startupSource(snapshot.listen.source)}
                  </span>
                  )
                </strong>
                <small>
                  listen (default {snapshot.listen.default}); the PORT
                  environment variable replaces its port · restart required.
                </small>
              </div>
            </div>
          )}
          {snapshot.admin && (
            <div className="setting-row">
              <div>
                <strong>
                  Console sign-in · shared token{" "}
                  <span aria-label="Shared token login">
                    {snapshot.admin.token_login === true
                      ? "Enabled"
                      : snapshot.admin.token_login === false
                        ? "Disabled"
                        : "Unavailable"}
                  </span>{" "}
                  (
                  <span aria-label="Shared token login source">
                    {limitSource(snapshot.admin.source)}
                  </span>
                  )
                </strong>
                <small aria-label="Console sign-in methods">
                  Methods:{" "}
                  {consoleLoginMethods(snapshot.admin.methods) || "Unavailable"}
                </small>
                <small aria-label="Shared token Bearer API">
                  Admin API Bearer with the shared token:{" "}
                  {snapshot.admin.token_bearer === true
                    ? "Enabled"
                    : snapshot.admin.token_bearer === false
                      ? "Disabled"
                      : "Unavailable"}{" "}
                  ({limitSource(snapshot.admin.token_bearer_source)})
                </small>
                {snapshot.admin.login_lockout && (
                  <small aria-label="Console sign-in lockout">
                    Lockout after failed token sign-ins:{" "}
                    {snapshot.admin.login_lockout.enabled
                      ? `${snapshot.admin.login_lockout.max_failures} failures in ${snapshot.admin.login_lockout.window} lock the address for ${snapshot.admin.login_lockout.lockout}`
                      : "Disabled"}{" "}
                    ({limitSource(snapshot.admin.login_lockout.source)})
                  </small>
                )}
                {typeof snapshot.admin.allow_insecure_http === "boolean" && (
                  <small aria-label="Console cookies over plain HTTP">
                    Console cookies:{" "}
                    {snapshot.admin.allow_insecure_http
                      ? "Secure only for requests that arrived over HTTPS (plain HTTP allowed)"
                      : "Always Secure (HTTPS required)"}{" "}
                    ({startupSource(snapshot.admin.allow_insecure_http_source)})
                  </small>
                )}
                <small>
                  admin.allow_insecure_http (GATEWAY_ADMIN_ALLOW_INSECURE_HTTP
                  overrides), admin.token_login (default enabled),
                  admin.token_bearer (default disabled) and admin.login_lockout
                  (default 10 failures in 10m, 15m lockout) · restart required.
                </small>
              </div>
            </div>
          )}
        </div>
        <p className="feature-help">
          {snapshot.source}. Alias request deadlines can be edited in Model
          catalog.
        </p>
      </section>
      {/* The source IP and key rotation startup policies are
        their own sections after the infrastructure summary, which stays a
        compact list of rows. */}
      <SourceIPStartupPanel value={snapshot.source_ip} />
      <KeyRotationStatus value={snapshot.key_rotation} />
    </>
  );
}
