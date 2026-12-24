import { Help } from "./Help";
import type { TargetHealthCheck } from "./api";
import type { TargetHealthDefinition } from "./parameterCatalog";
import { targetHealthError } from "./activeResilience";
import "./targetHealth.css";
export function TargetHealthFields({
  value,
  definition,
  write,
  busy,
  enabled,
  routing,
  onChange,
}: {
  value: TargetHealthCheck | undefined;
  definition: TargetHealthDefinition | null;
  write: boolean;
  busy: boolean;
  enabled: boolean;
  routing: boolean;
  onChange: (v: TargetHealthCheck | undefined) => void;
}) {
  const error = targetHealthError(value, definition);
  return (
    <fieldset className="target-health-fields">
      <legend>Active target health</legend>
      <div className="heading-with-help">
        <label className="checkbox-label">
          <input
            type="checkbox"
            checked={!!value}
            disabled={busy || !write || !definition}
            onChange={(e) =>
              onChange(
                e.target.checked && definition
                  ? {
                      method: definition.method.default,
                      path: "",
                      success_statuses: [
                        ...definition.success_statuses.default,
                      ],
                    }
                  : undefined,
              )
            }
          />
          Configure an authenticated endpoint probe for this target
        </label>
        <Help>
          A probe measures this configured endpoint and authentication response,
          not inference quality or every model capability. Targets without a
          probe retain their existing eligibility.
        </Help>
      </div>

      {value && definition && (
        <>
          <div className="target-health-grid">
            <label>
              Health method
              <select
                aria-label="Health method"
                value={value.method ?? definition.method.default}
                disabled={busy || !write}
                onChange={(e) => onChange({ ...value, method: e.target.value })}
              >
                {definition.method.values.map((v) => (
                  <option key={v}>{v}</option>
                ))}
              </select>
            </label>
            <label>
              Health path
              <input
                aria-label="Health path"
                value={value.path}
                disabled={busy || !write}
                required
                maxLength={definition.path.maximum_bytes}
                placeholder="/health"
                onChange={(e) => onChange({ ...value, path: e.target.value })}
              />
            </label>
          </div>
          <label>
            Successful HTTP statuses
            <input
              aria-label="Successful HTTP statuses"
              value={
                value.success_statuses?.join(",") ??
                definition.success_statuses.default.join(",")
              }
              disabled={busy || !write}
              onChange={(e) =>
                onChange({
                  ...value,
                  success_statuses:
                    e.target.value === ""
                      ? []
                      : e.target.value
                          .split(",")
                          .map((v) => (/^[0-9]{3}$/.test(v) ? Number(v) : NaN)),
                })
              }
            />
          </label>
          <p>
            {enabled
              ? "Active probing is enabled."
              : "Active probing is disabled; this profile is staged."}{" "}
            {routing
              ? "Health routing is enabled: unhealthy targets are excluded; unknown and stale targets follow the global policy."
              : "Health-based routing is disabled; probe observations do not change selection."}
          </p>
          {!write && (
            <p role="status">
              Health configuration is read only. Active probes and health
              routing share this profile’s write boundary.
            </p>
          )}
          {error && <p role="alert">{error}</p>}
        </>
      )}
    </fieldset>
  );
}
