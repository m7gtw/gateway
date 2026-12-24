import type { PassthroughPolicy } from "./api";
import type { PassthroughDefinition } from "./parameterCatalog";
import {
  newPassthroughPolicy,
  passthroughPolicyError,
} from "./modelPassthrough";
import "./modelPassthrough.css";
import { Help } from "./Help";
export function ModelPassthroughFields({
  value,
  definition,
  write,
  usageWrite,
  busy,
  enabled,
  usageEnabled,
  protocol,
  onChange,
}: {
  value: PassthroughPolicy | undefined;
  definition: PassthroughDefinition | null;
  write: boolean;
  usageWrite: boolean;
  busy: boolean;
  enabled: boolean;
  usageEnabled: boolean;
  protocol?: string;
  onChange: (p: PassthroughPolicy | undefined) => void;
}) {
  const issue = passthroughPolicyError(value, definition, protocol);
  return (
    <fieldset
      className="model-passthrough-fields"
      aria-label="Native provider passthrough"
    >
      <legend>
        Native provider passthrough
        <Help>
          The alias grants the complete configured endpoint and opaque request
          body action. Model or resource names inside the body are not
          authorized separately and are never rewritten. There is no cache,
          retry, fallback or translation.
        </Help>
      </legend>
      <label className="checkbox-label">
        <input
          type="checkbox"
          checked={!!value}
          disabled={busy || !write || !definition}
          onChange={(e) =>
            onChange(
              e.target.checked && definition
                ? newPassthroughPolicy(definition)
                : undefined,
            )
          }
        />
        Use a native endpoint alias with the exclusive passthrough capability
      </label>
      {!write && value && (
        <p role="status">This passthrough policy is read only.</p>
      )}
      {value && definition && (
        <>
          <div className="model-passthrough-grid">
            <label>
              HTTP method
              <select
                value={value.method}
                disabled={busy || !write}
                onChange={(e) => onChange({ ...value, method: e.target.value })}
              >
                {definition.method.values.map((v) => (
                  <option key={v}>{v}</option>
                ))}
              </select>
            </label>
            <label>
              Upstream path
              <input
                value={value.upstream_path}
                required
                maxLength={definition.upstream_path.maximum_bytes}
                disabled={busy || !write}
                placeholder="/native/endpoint"
                onChange={(e) =>
                  onChange({ ...value, upstream_path: e.target.value })
                }
              />
            </label>
          </div>
          <label className="checkbox-label">
            <input
              type="checkbox"
              checked={
                value.include_subpath ?? definition.include_subpath.default
              }
              disabled={busy || !write}
              onChange={(e) =>
                onChange({ ...value, include_subpath: e.target.checked })
              }
            />
            Allow a bounded client path suffix below this endpoint
          </label>
          <label className="checkbox-label">
            <input
              type="checkbox"
              checked={value.client_keepalive ?? false}
              disabled={busy || !write}
              onChange={(e) =>
                onChange({ ...value, client_keepalive: e.target.checked })
              }
            />
            Send SSE keepalive comments to the client while the provider is
            silent (needs network.client_keepalive_interval)
          </label>
          <label>
            <span className="model-label-text">
              Usage decoder
              <Help>
                Usage reporting uses an explicit native decoder. Missing or
                unsupported usage remains unknown; reporting does not qualify
                financial admission. SSE measurement additionally requires
                stream_usage.
              </Help>
            </span>
            <select
              aria-label="Usage decoder"
              value={value.usage_profile ?? definition.usage_profile.default}
              disabled={busy || !write || !usageWrite}
              onChange={(e) =>
                onChange({ ...value, usage_profile: e.target.value })
              }
            >
              {definition.usage_profile.values.map((v) => (
                <option key={v}>{v}</option>
              ))}
            </select>
          </label>
          <label>
            <span className="model-label-text">
              Allowed query parameter names
              <Help>
                One exact name per line. Unlisted, duplicate, credential and
                identity-control query parameters are refused.
              </Help>
            </span>
            <textarea
              rows={3}
              value={value.allowed_query_params?.join("\n") ?? ""}
              disabled={busy || !write}
              onChange={(e) =>
                onChange({
                  ...value,
                  allowed_query_params:
                    e.target.value === ""
                      ? [...definition.allowed_query_params.default]
                      : e.target.value.split("\n"),
                })
              }
            />
          </label>
          {!enabled && (
            <p role="status">
              Passthrough is disabled; this saved action cannot run.
            </p>
          )}
          {!usageEnabled &&
            (value.usage_profile ?? definition.usage_profile.default) !==
              "none" && (
              <p role="status">
                The usage flag is disabled; this decoder profile will refuse
                calls before sending.
              </p>
            )}
          {issue && <p role="alert">{issue}</p>}
        </>
      )}
    </fieldset>
  );
}
