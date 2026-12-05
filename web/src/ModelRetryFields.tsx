import { managedPolicy, managedPreset, managedRange } from "./managedPolicy.ts";
import type { Model } from "./api";

const retryCapabilities = [
  "chat",
  "messages",
  "responses",
  "embeddings",
  "moderations",
  "rerank",
];

export function ModelRetryFields({
  model,
  enabled,
  geminiRetries = false,
  onChange,
}: {
  model: Model;
  enabled: boolean;
  // gemini_retries: native generateContent is repeated too.
  geminiRetries?: boolean;
  onChange: (model: Model) => void;
}) {
  // Mirrors config.RetryCapability: an alias without capabilities
  // serves chat. Each target gets its own attempts, so any number of targets
  // is accepted.
  const capabilities = model.capabilities?.length
    ? model.capabilities
    : ["chat"];
  const eligible =
    model.targets.length > 0 &&
    capabilities.some(
      (c) =>
        retryCapabilities.includes(c) ||
        (geminiRetries && c === "generate_content"),
    );
  if (!eligible && !model.retry) return null;
  return (
    <fieldset className="target-routing" aria-label="Inference retry policy">
      <legend>Bounded inference retries</legend>
      <p>
        Chat, Messages, Responses, embeddings, moderations and rerank
        {geminiRetries ? ", and native Gemini generateContent" : ""}. Each
        target gets these attempts before the next target is tried. A repeat
        happens only before the first byte reaches the client, never after a
        stream starts, and never for stateful Responses or hosted tools.
        Repeated requests can be charged again.
      </p>
      <small>
        {enabled
          ? "Global inference retries enabled"
          : "Global inference retries disabled; stored policy is inactive"}
      </small>
      <label>
        <input
          type="checkbox"
          checked={Boolean(model.retry)}
          disabled={!eligible && !model.retry}
          onChange={(e) =>
            onChange({
              ...model,
              retry: e.target.checked
                ? {
                    max_attempts: Number(
                      managedPreset("models[].retry.max_attempts"),
                    ),
                    initial_backoff: managedPreset(
                      "models[].retry.initial_backoff",
                    ),
                    max_backoff: managedPreset("models[].retry.max_backoff"),
                  }
                : undefined,
            })
          }
        />
        Configure inference retry policy
      </label>
      {!eligible && (
        <p role="alert">
          Add a target and an eligible capability, or remove this policy before
          saving.
        </p>
      )}
      {model.retry && (
        <>
          <label>
            Total attempts
            <input
              type="number"
              min={Number(managedPolicy("models[].retry.max_attempts").minimum)}
              max={Number(managedPolicy("models[].retry.max_attempts").maximum)}
              required
              value={model.retry.max_attempts}
              onChange={(e) =>
                onChange({
                  ...model,
                  retry: {
                    ...model.retry!,
                    max_attempts: Number(e.target.value),
                  },
                })
              }
            />
          </label>
          <label>
            Initial retry backoff
            <input
              required
              value={model.retry.initial_backoff}
              onChange={(e) =>
                onChange({
                  ...model,
                  retry: { ...model.retry!, initial_backoff: e.target.value },
                })
              }
            />
          </label>
          <label>
            Maximum retry backoff
            <input
              required
              value={model.retry.max_backoff}
              onChange={(e) =>
                onChange({
                  ...model,
                  retry: { ...model.retry!, max_backoff: e.target.value },
                })
              }
            />
          </label>
          <small>
            {managedRange("models[].retry.max_attempts")} total attempts.
            Initial backoff {managedRange("models[].retry.initial_backoff")};
            maximum {managedRange("models[].retry.max_backoff")}. Retry-After
            outside the maximum preserves the provider response.
          </small>
        </>
      )}
    </fieldset>
  );
}
