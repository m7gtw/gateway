import { useState } from "react";
import type { Model, RequestParameterValue, Target } from "./api";
import { Help } from "./Help";

// Closed allowlist of request_defaults/request_overrides, by value
// kind; the gateway validates the same list and ranges on save.
const parameterKinds: Record<string, "bool" | "number" | "word" | "effort"> = {
  reasoning_effort: "effort",
  // auto, concise or detailed: asks for a summary of the reasoning.
  reasoning_summary: "word",
  service_tier: "word",
  temperature: "number",
  top_p: "number",
  max_tokens: "number",
  max_completion_tokens: "number",
  verbosity: "word",
  parallel_tool_calls: "bool",
  seed: "number",
  presence_penalty: "number",
  frequency_penalty: "number",
  store: "bool",
};
const parameterNames = Object.keys(parameterKinds).sort();

function initialValue(name: string): RequestParameterValue {
  switch (parameterKinds[name]) {
    case "bool":
      return false;
    case "number":
      return name.startsWith("max_") ? 1024 : 0;
    case "effort":
      return "low";
    default:
      return name === "verbosity" ? "low" : "auto";
  }
}

// One block of parameter rows: name, then a value input for its kind.
function ParameterRows({
  label,
  help,
  values,
  onChange,
}: {
  label: string;
  help: string;
  values?: Record<string, RequestParameterValue>;
  onChange: (values?: Record<string, RequestParameterValue>) => void;
}) {
  const entries = Object.entries(values || {});
  const update = (next: [string, RequestParameterValue][]) =>
    onChange(next.length ? Object.fromEntries(next) : undefined);
  const unused = parameterNames.filter((name) => !(values && name in values));
  return (
    <div className="request-parameter-rows" role="group" aria-label={label}>
      <div className="editor-label">
        {label}
        <Help>{help}</Help>
      </div>
      {entries.map(([name, value], index) => {
        const kind = parameterKinds[name] || "word";
        const set = (v: RequestParameterValue) =>
          update(entries.map((e, n) => (n === index ? [name, v] : e)));
        const effort =
          typeof value === "object" && value !== null
            ? (value as { effort?: string; summary?: string })
            : { effort: String(value) };
        return (
          <div key={name} className="request-parameter-row">
            <label>
              Parameter
              <select
                value={name}
                onChange={(e) =>
                  update(
                    entries.map((entry, n) =>
                      n === index
                        ? [e.target.value, initialValue(e.target.value)]
                        : entry,
                    ),
                  )
                }
              >
                {[name, ...unused].map((id) => (
                  <option key={id}>{id}</option>
                ))}
              </select>
            </label>
            {kind === "bool" && (
              <label>
                {name} value
                <select
                  value={String(value)}
                  onChange={(e) => set(e.target.value === "true")}
                >
                  <option value="true">true</option>
                  <option value="false">false</option>
                </select>
              </label>
            )}
            {kind === "number" && (
              <label>
                {name} value
                <input
                  type="number"
                  step="any"
                  required
                  value={String(value)}
                  onChange={(e) => set(Number(e.target.value))}
                />
              </label>
            )}
            {kind === "word" && (
              <label>
                {name} value
                <input
                  required
                  value={String(value)}
                  onChange={(e) => set(e.target.value.trim())}
                />
              </label>
            )}
            {kind === "effort" && (
              <>
                <label>
                  Effort
                  <input
                    value={effort.effort || ""}
                    placeholder="minimal, low, medium, high"
                    onChange={(e) =>
                      set(
                        effort.summary
                          ? {
                              ...(e.target.value
                                ? { effort: e.target.value.trim() }
                                : {}),
                              summary: effort.summary,
                            }
                          : e.target.value.trim(),
                      )
                    }
                  />
                </label>
                <label>
                  Reasoning summary <small>(Responses API only)</small>
                  <select
                    value={effort.summary || ""}
                    onChange={(e) =>
                      set(
                        e.target.value
                          ? {
                              ...(effort.effort
                                ? { effort: effort.effort }
                                : {}),
                              summary: e.target.value,
                            }
                          : effort.effort || "low",
                      )
                    }
                  >
                    <option value="">None (string form)</option>
                    <option value="auto">auto</option>
                    <option value="concise">concise</option>
                    <option value="detailed">detailed</option>
                  </select>
                </label>
              </>
            )}
            <button
              type="button"
              className="secondary"
              onClick={() => update(entries.filter((_, n) => n !== index))}
            >
              Remove {name}
            </button>
          </div>
        );
      })}
      {unused.length > 0 && (
        <button
          type="button"
          className="secondary"
          onClick={() =>
            update([...entries, [unused[0], initialValue(unused[0])]])
          }
        >
          + Add {label.toLowerCase().replace(/s$/, "")}
        </button>
      )}
    </div>
  );
}

// Per-target request parameter policy (request_parameter_policy flag).
export function TargetRequestPolicyFields({
  target,
  enabled,
  onChange,
}: {
  target: Target;
  enabled: boolean;
  onChange: (target: Target) => void;
}) {
  // The typed text is kept only while it still describes this target's
  // list: target editors are keyed by position, so removing an earlier
  // target hands this component another target, whose list wins.
  const external = (target.drop_parameters || []).join(", ");
  const [typed, setTyped] = useState({ text: external, basis: external });
  const dropText = typed.basis === external ? typed.text : external;
  const configured = Boolean(
    target.request_defaults ||
    target.request_overrides ||
    target.max_output_tokens ||
    target.drop_parameters?.length ||
    target.drop_presets?.length,
  );
  if (!enabled && !configured) return null;
  return (
    <fieldset
      className="target-routing"
      aria-label="Target request parameter policy"
    >
      <legend>
        Request parameters
        <Help>
          Applied to every attempt on this target, before translation; each
          fallback target keeps its own. Logs name the parameters, never their
          values.
        </Help>
      </legend>
      {!enabled && (
        <small>
          Request parameter policy disabled; the stored policy is inactive
        </small>
      )}
      <ParameterRows
        label="Defaults"
        help="Set only when the client did not send the parameter."
        values={target.request_defaults}
        onChange={(request_defaults) => {
          const next = { ...target, request_defaults };
          if (!request_defaults) delete next.request_defaults;
          onChange(next);
        }}
      />
      <ParameterRows
        label="Overrides"
        help="Always set, replacing the client's value (for example store false)."
        values={target.request_overrides}
        onChange={(request_overrides) => {
          const next = { ...target, request_overrides };
          if (!request_overrides) delete next.request_overrides;
          onChange(next);
        }}
      />
      <label>
        Maximum output tokens
        <input
          type="number"
          min={1}
          max={10000000}
          step={1}
          placeholder="Unset: no ceiling"
          value={target.max_output_tokens ?? ""}
          onChange={(e) => {
            const next = { ...target };
            if (e.target.value === "") delete next.max_output_tokens;
            else next.max_output_tokens = Number(e.target.value);
            onChange(next);
          }}
        />
      </label>
      <Help>
        Lowers a larger max_tokens, max_completion_tokens or max_output_tokens;
        a request without a limit gets this one.
      </Help>
      <label>
        Drop parameters <small>(comma separated)</small>
        <input
          value={dropText}
          placeholder="logit_bias, user, tools[*].input_examples"
          onChange={(e) => {
            const names = e.target.value
              .split(",")
              .map((x) => x.trim())
              .filter(Boolean);
            setTyped({ text: e.target.value, basis: names.join(", ") });
            const next = { ...target };
            if (names.length) next.drop_parameters = names;
            else delete next.drop_parameters;
            onChange(next);
          }}
        />
      </label>
      <label className="check-row">
        <input
          type="checkbox"
          checked={Boolean(target.drop_presets?.includes("sampling"))}
          onChange={(e) => {
            const next = { ...target };
            if (e.target.checked) next.drop_presets = ["sampling"];
            else delete next.drop_presets;
            onChange(next);
          }}
        />
        Drop sampling parameters (temperature, top_p, top_k)
      </label>
      <Help>
        For the Claude models that refuse them. Removed like the names above and
        reported the same way.
      </Help>
      <Help>
        A name is a top-level field. A path removes a member below one: a dot
        enters an object and [*] every element of a list, as in
        tools[*].input_examples or metadata.user_id.
      </Help>
    </fieldset>
  );
}

// How a Chat Completions reasoning_effort reaches a Claude target.
// Not part of the request parameter policy: it is a fact about the model.
export function TargetThinkingModeField({
  target,
  onChange,
}: {
  target: Target;
  onChange: (target: Target) => void;
}) {
  return (
    <label>
      Claude thinking mode
      <select
        value={target.thinking_mode || "budget"}
        onChange={(e) => {
          const next = { ...target };
          if (e.target.value === "adaptive") next.thinking_mode = "adaptive";
          else delete next.thinking_mode;
          onChange(next);
        }}
      >
        <option value="budget">Token budget (default)</option>
        <option value="adaptive">Adaptive, with an effort</option>
      </select>
      <Help>
        Anthropic and Bedrock Claude targets only. Choose adaptive for the
        Claude models that refuse a thinking token budget (Opus 4.7 and later,
        Sonnet 5 and later, Haiku 5.5): reasoning_effort then becomes adaptive
        thinking with that effort.
      </Help>
    </label>
  );
}

// Names this target may answer with besides its model, such as the
// dated snapshot a provider names for an alias. They let a tpm or tpd
// limit without a budget settle at the measured tokens.
export function TargetResponseModelsField({
  target,
  declared,
  onChange,
}: {
  target: Target;
  declared?: string[];
  onChange: (target: Target) => void;
}) {
  const [text, setText] = useState((declared || []).join(", "));
  return (
    <label>
      Response models
      <input
        name="response_models"
        value={text}
        placeholder="gpt-4o-mini-2024-07-18"
        onChange={(e) => {
          setText(e.target.value);
          const response_models = e.target.value
            .split(/[\s,]+/)
            .filter(Boolean);
          const next = { ...target };
          if (response_models.length) next.response_models = response_models;
          else delete next.response_models;
          onChange(next);
        }}
      />
      <Help>
        Up to eight exact model IDs this target may answer with besides its
        model, such as a dated snapshot. Token limits (tpm, tpd) without a
        budget settle only on a declared name; a budget uses its approved rate's
        list.
      </Help>
    </label>
  );
}

// Alias-level choice for fields a translated target cannot honor.
export function ModelUnsupportedParametersField({
  model,
  enabled,
  onChange,
}: {
  model: Model;
  enabled: boolean;
  onChange: (model: Model) => void;
}) {
  if (!enabled && !model.unsupported_parameters) return null;
  return (
    <fieldset
      className="target-routing"
      aria-label="Unsupported request parameters"
    >
      <legend>
        Unsupported request parameters
        <Help>
          When a translated target (Anthropic, Gemini, Bedrock, Cohere, OCI or
          the Responses API) does not support a request field. Dropped fields
          are named in the X-Gateway-Dropped-Parameters header and the request
          log.
        </Help>
      </legend>
      {!enabled && (
        <small>
          Request parameter policy disabled; the stored choice is inactive
        </small>
      )}
      <label>
        Unsupported parameters
        <select
          value={model.unsupported_parameters || "refuse"}
          onChange={(e) => {
            const next = { ...model };
            if (e.target.value === "drop") next.unsupported_parameters = "drop";
            else delete next.unsupported_parameters;
            onChange(next);
          }}
        >
          <option value="refuse">Refuse the request (422)</option>
          <option value="drop">Drop the field and report it</option>
        </select>
      </label>
    </fieldset>
  );
}
