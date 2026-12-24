import type { Model } from "./api";
import { Help } from "./Help";

// Bounds of models[].max_request_body_mib, as the server validates.
export const minRequestBodyMiB = 1;
export const maxRequestBodyMiB = 64;

export function validRequestBodyMiB(value: number | undefined): boolean {
  return (
    value === undefined ||
    (Number.isInteger(value) &&
      value >= minRequestBodyMiB &&
      value <= maxRequestBodyMiB)
  );
}

// Alias-level request body limit. Empty inherits the deployment
// limit (network.max_request_body_mib, or 1 MiB for chat and 8 MiB for the
// other inference routes).
export function ModelRequestBodyField({
  model,
  onChange,
}: {
  model: Model;
  onChange: (model: Model) => void;
}) {
  return (
    <div>
      <label className="editor-label" htmlFor="model-max-request-body">
        <span className="model-label-text">
          Request body limit (MiB)
          <Help>
            {minRequestBodyMiB}–{maxRequestBodyMiB} MiB on every inference route
            of this alias, for example a vision alias that receives base64
            images. A larger body is refused with 413 before any provider call.
            Empty inherits network.max_request_body_mib, or 1 MiB for chat and 8
            MiB for the other routes when that is not set.
          </Help>
        </span>
      </label>
      <input
        id="model-max-request-body"
        className="editor-input"
        type="number"
        inputMode="numeric"
        min={minRequestBodyMiB}
        max={maxRequestBodyMiB}
        step={1}
        placeholder="Inherits network.max_request_body_mib"
        value={model.max_request_body_mib ?? ""}
        onChange={(e) => {
          const next = { ...model };
          if (e.target.value === "") delete next.max_request_body_mib;
          else next.max_request_body_mib = Number(e.target.value);
          onChange(next);
        }}
      />
    </div>
  );
}
