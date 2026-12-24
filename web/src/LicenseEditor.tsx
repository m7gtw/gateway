import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import {
  readLicenseSnapshot,
  type LicenseSnapshot,
  type LicenseView,
} from "./license";

function LicensePeriod({ view }: { view: LicenseView }) {
  return (
    <>
      {view.kind === "trial" && <p>Trial (14 days)</p>}
      {view.activated_at !== undefined && (
        <p>Activated: {new Date(view.activated_at * 1000).toISOString()}</p>
      )}
      {view.expires_at !== null && (
        <p>Expires: {new Date(view.expires_at * 1000).toISOString()}</p>
      )}
      {view.configuration_read_only && (
        <p role="status">
          Enterprise configuration is read only. Existing authorized traffic
          continues. Activate a new license to restore editing.
        </p>
      )}
      {view.status === "activation_required" && (
        <p>The 14-day trial starts after its first durable activation.</p>
      )}
      {view.status === "clock_rollback" && (
        <p>
          A clock rollback was detected. This trial cannot be reactivated by
          changing the clock or restarting the gateway.
        </p>
      )}
    </>
  );
}
export function LicenseEditor({
  config,
  csrf,
}: {
  config: Config | null;
  csrf: string;
}) {
  const [snapshot, setSnapshot] = useState<LicenseSnapshot | null>(null),
    [key, setKey] = useState(""),
    [message, setMessage] = useState(""),
    [busy, setBusy] = useState(false),
    [denied, setDenied] = useState(false);
  const generation = useRef(0);
  const enabled =
    config?.features.enterprise_license === true &&
    config.features.license_management === true &&
    config.admin_role === "admin" &&
    can(config, "entitlements:manage");
  useEffect(() => {
    const n = ++generation.current;
    setKey("");
    setSnapshot(null);
    setDenied(false);
    setBusy(false);
    setMessage("");
    if (enabled) {
      api<unknown>("/license")
        .then((raw) => {
          if (n === generation.current) setSnapshot(readLicenseSnapshot(raw));
        })
        .catch((e) => {
          if (n === generation.current) {
            if ([401, 403, 404].includes(e.status)) setDenied(true);
            setMessage("License metadata unavailable");
          }
        });
    }
    return () => {
      generation.current++;
    };
  }, [enabled, config?.version]);
  async function save(revert = false) {
    if (!snapshot || busy) return;
    const n = generation.current;
    setBusy(true);
    setMessage("");
    try {
      const raw = await api<unknown>(
        "/license",
        {
          method: revert ? "DELETE" : "PUT",
          body: JSON.stringify(
            revert
              ? { version: snapshot.version }
              : { version: snapshot.version, key },
          ),
        },
        csrf,
      );
      if (n !== generation.current) return;
      let next: LicenseSnapshot;
      try {
        next = readLicenseSnapshot(raw);
      } catch {
        generation.current++;
        setSnapshot(null);
        setKey("");
        setBusy(false);
        setMessage("License metadata unavailable; reload configuration");
        return;
      }
      setSnapshot(next);
      setKey("");
      setMessage(revert ? "YAML license restored" : "License activation saved");
    } catch (e) {
      if (n !== generation.current) return;
      const error = e as { status?: number };
      if ([401, 403, 404].includes(error.status ?? 0)) {
        generation.current++;
        setDenied(true);
        setSnapshot(null);
        setKey("");
        setMessage("");
      } else
        setMessage(
          error.status === 409
            ? "Configuration changed; reload before saving"
            : error.status === 422
              ? "License signature or activation period is invalid"
              : "License activation unavailable",
        );
    } finally {
      if (n === generation.current) setBusy(false);
    }
  }
  if (!enabled) {
    const readable =
      config?.features.enterprise_license === true &&
      ["admin", "viewer"].includes(config.admin_role) &&
      can(config, "config:read");
    if (!readable) return null;
    let view: LicenseSnapshot["license"] | null = null;
    try {
      view = readLicenseSnapshot({
        version: config.version,
        license: config.license,
      }).license;
    } catch {
      /* Safe unavailable; no private endpoint for readers. */
    }
    return (
      <section className="panel settings-panel" aria-label="Enterprise license">
        <div className="panel-head">
          <h3>Enterprise license</h3>
        </div>
        <div className="settings-list inset">
          <p>
            {view
              ? `Status: ${view.status} · Source: ${view.source ?? "Unavailable"}`
              : "License metadata unavailable"}
          </p>
          {view && (
            <p>
              Enterprise availability:{" "}
              {view.enterprise_available ? "Available" : "Unavailable"}
            </p>
          )}
          {view && <LicensePeriod view={view} />}
          <small className="muted">
            Read only. Activation requires global administrator permission and
            license management. Operational flags, identity and plan permissions
            remain separate.
          </small>
        </div>
      </section>
    );
  }
  if (denied) return null;
  return (
    <section className="panel settings-panel" aria-label="Enterprise license">
      <div className="panel-head">
        <h3 aria-label="Enterprise license">
          Enterprise license
          <Help>
            Offline signature verification. Activation never enables operational
            flags or grants identity or plan permissions. Expiry does not stop
            existing authorized traffic.
          </Help>
        </h3>
      </div>
      <div className="settings-list inset">
        <p>
          {snapshot
            ? `Status: ${snapshot.license.status} · Source: ${snapshot.license.source ?? "Unavailable"}`
            : "License metadata unavailable"}
        </p>

        {snapshot && (
          <>
            <p>
              Enterprise availability:{" "}
              {snapshot.license.enterprise_available
                ? "Available"
                : "Unavailable"}
            </p>
            <LicensePeriod view={snapshot.license} />
            <div className="identity-grid">
              <label className="identity-wide">
                Enterprise license key
                <input
                  type="password"
                  autoComplete="off"
                  value={key}
                  onChange={(e) => setKey(e.target.value)}
                  maxLength={8192}
                />
              </label>
            </div>
            <div className="identity-form-foot">
              <button
                type="button"
                className="identity-button primary"
                disabled={busy || !key}
                onClick={() => save()}
              >
                Activate license
              </button>
              <button
                type="button"
                className="identity-button"
                disabled={busy || snapshot.license.source !== "console"}
                onClick={() => save(true)}
              >
                Restore YAML license
              </button>
            </div>
          </>
        )}
        {message && <p role="status">{message}</p>}
      </div>
    </section>
  );
}
