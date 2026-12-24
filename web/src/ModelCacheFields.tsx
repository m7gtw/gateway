import { cacheDurationPolicy, cacheDurationRange } from "./cachePolicy.ts";
import type { Model } from "./api";
import { Help } from "./Help";

export function ModelCacheFields({
  model,
  enabled,
  onChange,
}: {
  model: Model;
  enabled: boolean;
  onChange: (model: Model) => void;
}) {
  const eligible =
    model.targets.length === 1 &&
    (model.capabilities?.includes("embeddings") ||
      model.capabilities?.includes("moderations"));
  if (!eligible && !model.cache) return null;
  return (
    <fieldset
      className="target-routing"
      aria-label="Exact response cache policy"
    >
      <legend>
        Exact response cache
        <Help>
          Only embeddings and moderations, with one target. Each caller must
          also send <code>X-Gateway-Cache: allow</code>. Responses use the
          selected memory or remote backend; no chat, tools or streams are
          cached by this policy.
        </Help>
      </legend>
      {!enabled && (
        <small>
          {"Global exact cache disabled; stored policy is inactive"}
        </small>
      )}
      <label>
        <input
          type="checkbox"
          checked={Boolean(model.cache)}
          disabled={!eligible && !model.cache}
          onChange={(e) =>
            onChange({
              ...model,
              cache: e.target.checked
                ? {
                    enabled: true,
                    ttl: cacheDurationPolicy("models[].cache.ttl")
                      .creation_preset!,
                  }
                : undefined,
            })
          }
        />
        Configure exact cache policy
      </label>
      {!eligible && (
        <p role="alert">
          This policy requires one target and embeddings or moderations. Remove
          the policy or restore that configuration before saving.
        </p>
      )}
      {model.cache && (
        <>
          <label>
            <input
              type="checkbox"
              checked={model.cache.enabled}
              onChange={(e) =>
                onChange({
                  ...model,
                  cache: { ...model.cache!, enabled: e.target.checked },
                })
              }
            />
            Enable cache for this alias
          </label>
          <label>
            Cache TTL
            <input
              type="text"
              required
              placeholder={
                cacheDurationPolicy("models[].cache.ttl").creation_preset!
              }
              value={model.cache.ttl}
              onChange={(e) =>
                onChange({
                  ...model,
                  cache: { ...model.cache!, ttl: e.target.value },
                })
              }
            />
          </label>
          <Help>
            Between {cacheDurationRange("models[].cache.ttl")}. Client
            no-cache/no-store or provider cache restrictions bypass storage.
            Cached usage is not new provider usage.
          </Help>
        </>
      )}
    </fieldset>
  );
}
