import { Help } from "./Help";
import { readKeyRotationStatus } from "./keyRotationState";
import "./KeyRotationStatus.css";

export function KeyRotationStatus({ value }: { value: unknown }) {
  const policy = readKeyRotationStatus(value);
  return (
    <section
      className="key-rotation-status"
      aria-label="Encryption and session key rotation"
    >
      <h3>Encryption and session key rotation</h3>
      {!policy ? (
        <p role="status">Startup key rotation policy unavailable.</p>
      ) : (
        <>
          <p className="feature-help">
            Read-only startup policy. Set secret references and the session
            retirement deadline in deployment YAML, then roll out all replicas.
            Configured does not certify secret-store health. Key material and
            references are private.
          </p>
          <dl>
            <div>
              <dt>Provider rotation</dt>
              <dd>
                {policy.provider.enabled ? "Enabled" : "Disabled"} ·{" "}
                {policy.provider.source}
              </dd>
            </div>
            <div>
              <dt>
                Provider current / previous
                <Help>
                  New output always uses the current key. Previous session
                  verification ends at the absolute deadline and never renews an
                  expired or revoked session. Retiring it also invalidates older
                  signed Responses and Conversations IDs, which have no embedded
                  expiry. The PostgreSQL semantic answer cache starts cold;
                  distributed cache and captured-content keys are separate.
                </Help>
              </dt>
              <dd>
                {policy.provider.current_configured
                  ? "Configured"
                  : "Not configured"}{" "}
                /{" "}
                {policy.provider.previous_configured
                  ? "Configured"
                  : "Not configured"}
              </dd>
            </div>
            <div>
              <dt>Previous provider decryption</dt>
              <dd>
                {policy.provider.previous_read_enabled ? "Enabled" : "Inactive"}
              </dd>
            </div>
            <div>
              <dt>Session rotation</dt>
              <dd>
                {policy.session.enabled ? "Enabled" : "Disabled"} ·{" "}
                {policy.session.source}
              </dd>
            </div>
            <div>
              <dt>Session current / previous</dt>
              <dd>
                {policy.session.current_configured
                  ? "Configured"
                  : "Not configured"}{" "}
                /{" "}
                {policy.session.previous_configured
                  ? "Configured"
                  : "Not configured"}
              </dd>
            </div>
            <div>
              <dt>Previous session verification</dt>
              <dd>
                {policy.session.previous_verification_active
                  ? "Active at observation"
                  : "Inactive"}
              </dd>
            </div>
            <div>
              <dt>Previous session retirement</dt>
              <dd>{policy.session.previous_valid_until ?? "Not configured"}</dd>
            </div>
            <div>
              <dt>Applying key policy</dt>
              <dd>Restart required</dd>
            </div>
            <div>
              <dt>Offline re-encryption page / timeout</dt>
              <dd>
                {policy.reencrypt.page_size} / {policy.reencrypt.timeout} ·{" "}
                {policy.reencrypt.source}
              </dd>
            </div>
            <div>
              <dt>
                Offline ciphertext limit
                <Help>
                  Re-encryption requires a backup and an offline operation, with
                  all gateway replicas, workers and other writers stopped. The
                  command policy needs no gateway restart; this panel neither
                  runs the command nor changes host secrets.
                </Help>
              </dt>
              <dd>{policy.reencrypt.max_ciphertext_mib} MiB per ciphertext</dd>
            </div>
          </dl>
        </>
      )}
    </section>
  );
}
