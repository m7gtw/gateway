import { useState } from "react";
import type { Config, Model } from "./api";
import { Help } from "./Help";
import { createModelRetryPolicy, modelRetryEligible } from "./ModelRetryFields";

const presets = {
  single: "Single target",
  fallback: "Fallback",
  balanced: "Load balance",
  retries: "Fallback + retries",
};
type Preset = keyof typeof presets;

export function ModelRoutingPresets({
  draft,
  providers,
  features,
  disabled,
  onApply,
}: {
  draft: Model;
  providers: Config["providers"];
  features: Record<string, boolean>;
  disabled: boolean;
  onApply: (model: Model) => void;
}) {
  const [choice, setChoice] = useState<Preset | "">("");
  const single = choice === "single";
  const weighted = choice === "balanced";
  const retry = choice === "retries" ? createModelRetryPolicy() : undefined;
  const requestTimeout = single ? undefined : "120s";
  const attemptTimeout = single ? undefined : "20s";
  const targets = single ? draft.targets.slice(0, 1) : [...draft.targets];
  const required = single ? 1 : 2;
  const missing = Math.max(0, required - targets.length);
  const provider =
    providers.find((p) => p.id === draft.targets[0]?.provider) ?? providers[0];
  let blocking = "";
  if (
    draft.latency_routing ||
    draft.adaptive_routing ||
    draft.affinity ||
    draft.canary
  ) {
    blocking =
      "Turn off latency, adaptive, affinity or canary routing before applying a preset.";
  } else if (
    single &&
    draft.context_overflow &&
    !draft.targets[0]?.max_input_tokens
  ) {
    blocking =
      "Set the first target's maximum input tokens to keep context overflow enabled.";
  } else if (!single && draft.cache) {
    blocking =
      "Exact caching requires a single target. Remove its policy to add targets.";
  } else if (!single && draft.batch === "provider") {
    blocking =
      "Provider batching requires a single target. Switch to gateway batching to add targets.";
  } else if (
    !single &&
    (provider?.protocol === "runway" ||
      provider?.auth_type === "client_subscription" ||
      provider?.auth?.type === "client_subscription")
  ) {
    blocking = "This provider connection requires a single target.";
  } else if (weighted && !features.weighted_routing) {
    blocking = "Load balance requires weighted routing.";
  } else if (
    retry &&
    (!features.inference_retries ||
      !modelRetryEligible(draft, !!features.gemini_retries))
  ) {
    blocking =
      "Fallback + retries requires inference retries and an eligible capability.";
  }
  function apply() {
    for (let i = 0; i < missing; i++) {
      targets.push({ provider: provider?.id || "", model: "" });
    }
    onApply({
      ...draft,
      routing_strategy: undefined,
      targets: targets.map((target) => ({
        ...target,
        weight: weighted ? 1 : undefined,
      })),
      retry,
      request_timeout: requestTimeout,
      attempt_timeout: attemptTimeout,
      context_window_fallback: single
        ? undefined
        : draft.context_window_fallback,
      content_policy_fallback: single
        ? undefined
        : draft.content_policy_fallback,
    });
  }
  return (
    <div className="model-routing-presets">
      <div className="model-label-text">
        <label htmlFor="model-routing-preset">Routing</label>
        <Help>
          Presets fill the target order, weights, retry policy and timeouts.
          Review the changes before applying. You can edit the settings
          afterward.
        </Help>
      </div>
      <select
        id="model-routing-preset"
        className="editor-input"
        value={choice}
        disabled={disabled}
        onChange={(e) => setChoice(e.target.value as Preset | "")}
      >
        <option value="">Choose a preset</option>
        {Object.entries(presets).map(([id, label]) => (
          <option key={id} value={id}>
            {label}
          </option>
        ))}
      </select>
      {choice && (
        <div className="model-routing-preset-preview">
          <ul aria-label="Preset settings">
            <li>
              {single
                ? "Keep the first target and clear weights and fallbacks."
                : weighted
                  ? "Weight 1 per target. After the first choice, fallback follows declared order."
                  : "Declared order. Clear weights and try the next target on a retryable failure."}
            </li>
            {missing > 0 && (
              <li>
                {missing === 1
                  ? "Fill in one new target."
                  : "Fill in two new targets."}
              </li>
            )}
            <li>
              {retry
                ? `Up to ${retry.max_attempts} attempts per target on retryable failures. Backoff ${retry.initial_backoff} to ${retry.max_backoff}.`
                : "One attempt per target. Clear the retry policy."}
            </li>
            <li>
              {requestTimeout
                ? `Request timeout ${requestTimeout}. Attempt timeout ${attemptTimeout}${features.attempt_timeouts ? "" : " (inactive while attempt timeouts are off)"}.`
                : "Inherit the request timeout and clear the attempt timeout."}
            </li>
          </ul>
          {blocking && <small role="status">{blocking}</small>}
          <button
            type="button"
            className="secondary"
            disabled={disabled || !!blocking}
            onClick={apply}
          >
            Apply preset
          </button>
        </div>
      )}
    </div>
  );
}
