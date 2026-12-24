import { Help } from "./Help";
import { readSourceIPStartup } from "./sourceIPStartup";
import "./SourceIPStartupPanel.css";
export function SourceIPStartupPanel({ value }: { value: unknown }) {
  const p = readSourceIPStartup(value);
  return (
    <section
      className="source-ip-startup"
      aria-label="Source IP startup policy"
    >
      <h3>Source IP startup policy</h3>
      {!p ? (
        <p role="status">Source IP startup policy unavailable.</p>
      ) : (
        <>
          <dl>
            <div>
              <dt>Source IP controls</dt>
              <dd>{`${p.enabled ? "Enabled" : "Disabled"} · ${p.source}`}</dd>
            </div>
            <div>
              <dt>Trusted proxy CIDRs</dt>
              <dd>
                {p.trusted_proxies.length
                  ? p.trusted_proxies.join(", ")
                  : "No trusted proxies"}
              </dd>
            </div>
            <div>
              <dt>Administrative source CIDRs</dt>
              <dd>
                {p.admin.allowed_source_cidrs.length
                  ? p.admin.allowed_source_cidrs.join(", ")
                  : "No administrative source restriction"}
              </dd>
            </div>
            <div>
              <dt>Forwarding bounds</dt>
              <dd>
                {`${p.forwarded_for_max_hops} hops / ${p.forwarded_for_max_bytes} bytes`}
              </dd>
            </div>
            <div>
              <dt>Documented default bounds</dt>
              <dd>32 hops / 4096 bytes</dd>
            </div>
            <div>
              <dt>
                Applying trust and restrictions
                <Help>
                  Privileged startup configuration, not a network health check.
                  Edit deployment YAML and roll out every replica to change
                  trust or restrictions. Forwarding headers from untrusted peers
                  do not establish client identity.
                </Help>
              </dt>
              <dd>Restart required</dd>
            </div>
            <div>
              <dt>
                Client IP recording
                <Help>
                  Client IP recording is separate from enforcement and is off by
                  default. This profile does not persist client IPs in SQL
                  request logs, the explorer or the financial ledger. Recording
                  follows the existing telemetry privacy and retention policy.
                </Help>
              </dt>
              <dd>
                {`${p.client_ip_logging_enabled ? "Enabled" : "Disabled"} · runtime toggle`}
              </dd>
            </div>
            <div>
              <dt>Recording destinations</dt>
              <dd>Structured stdout and OTLP only</dd>
            </div>
          </dl>
        </>
      )}
    </section>
  );
}
