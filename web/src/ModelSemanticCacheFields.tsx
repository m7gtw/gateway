import {
  cacheDurationPolicy,
  cacheDurationRange,
  cacheThresholdPolicy,
  cacheEnumPolicy,
  cacheIntegerPolicy,
} from "./cachePolicy.ts";
import type { Model, SemanticCachePolicy } from "./api";
import { Help } from "./Help";

function supports(model: Model, capability: string) {
  return (model.capabilities?.length ? model.capabilities : ["chat"]).includes(
    capability,
  );
}

// Chat answer cache: exact, or by meaning of the last user
// message when an embeddings alias is chosen. The threshold has no default
// on purpose; the similarity header of each hit is how it is calibrated.
export function ModelSemanticCacheFields({
  model,
  models,
  enabled,
  crossTenant = false,
  onChange,
}: {
  model: Model;
  models: Model[];
  enabled: boolean;
  // Features.chat_cache_cross_tenant; share applies only with it.
  crossTenant?: boolean;
  onChange: (model: Model) => void;
}) {
  const eligible = !model.auto_route && supports(model, "chat");
  if (!eligible && !model.semantic_cache) return null;
  const policy = model.semantic_cache;
  const set = (patch: Partial<SemanticCachePolicy>) =>
    onChange({ ...model, semantic_cache: { ...policy!, ...patch } });
  const embedders = models.filter(
    (m) => !m.auto_route && !m.disabled && supports(m, "embeddings"),
  );
  return (
    <fieldset className="target-routing" aria-label="Chat answer cache policy">
      <legend>
        Chat answer cache
        <Help>
          Repeats a stored answer when the conversation is identical up to the
          last user message and that message is the same, or close enough by
          meaning. Answers never cross keys, or teams with team scope.
        </Help>
      </legend>
      {!enabled && (
        <small>
          {"Semantic cache flag disabled; stored policy is inactive"}
        </small>
      )}
      <label>
        <input
          type="checkbox"
          checked={Boolean(policy)}
          disabled={!eligible && !policy}
          onChange={(e) =>
            onChange({
              ...model,
              semantic_cache: e.target.checked
                ? {
                    enabled: true,
                    ttl: cacheDurationPolicy("models[].semantic_cache.ttl")
                      .creation_preset!,
                  }
                : undefined,
            })
          }
        />
        Configure chat answer cache
      </label>
      {!eligible && (
        <p role="alert">
          This policy requires a chat alias that is not auto-routed. Put it on
          the routed aliases instead.
        </p>
      )}
      {policy && (
        <>
          <label>
            <input
              type="checkbox"
              checked={policy.enabled}
              onChange={(e) => set({ enabled: e.target.checked })}
            />
            Enable chat cache for this alias
          </label>
          <label>
            Chat cache TTL
            <input
              type="text"
              required
              placeholder={
                cacheDurationPolicy("models[].semantic_cache.ttl")
                  .creation_preset!
              }
              value={policy.ttl}
              onChange={(e) => set({ ttl: e.target.value })}
            />
          </label>
          <label>
            Match by meaning with
            <select
              aria-label="Cache embedding model"
              value={policy.embedding_model || ""}
              onChange={(e) =>
                set({
                  embedding_model: e.target.value || undefined,
                  threshold: e.target.value
                    ? policy.threshold ||
                      Number(cacheThresholdPolicy().creation_preset)
                    : undefined,
                })
              }
            >
              <option value="">Exact question only</option>
              {embedders.map((m) => (
                <option key={m.id} value={m.id}>
                  {m.id}
                </option>
              ))}
            </select>
          </label>
          {policy.embedding_model && (
            <label>
              Similarity threshold
              <input
                type="number"
                min={Number(cacheThresholdPolicy().minimum)}
                max={Number(cacheThresholdPolicy().maximum)}
                step="any"
                required
                value={policy.threshold ?? ""}
                onChange={(e) =>
                  set({
                    threshold:
                      e.target.value === ""
                        ? undefined
                        : Number(e.target.value),
                  })
                }
              />
            </label>
          )}
          <label>
            Shared with
            <select
              aria-label="Cache scope"
              value={
                policy.scope ||
                cacheEnumPolicy("models[].semantic_cache.scope").default
              }
              onChange={(e) => set({ scope: e.target.value as "key" | "team" })}
            >
              {cacheEnumPolicy("models[].semantic_cache.scope").values.map(
                (value) => (
                  <option key={value} value={value}>
                    {value === "key" ? "The same key" : "The same team"}
                  </option>
                ),
              )}
            </select>
          </label>
          <label>
            Shared past the team
            <select
              aria-label="Cache sharing past the team"
              value={policy.share ?? ""}
              onChange={(e) => {
                const share = e.target.value as "" | "organization" | "all";
                const next = { ...policy };
                if (share) next.share = share;
                else delete next.share;
                onChange({ ...model, semantic_cache: next });
              }}
            >
              <option value="">No (scope decides)</option>
              <option value="organization">
                Every team of the organization
              </option>
              <option value="all">Every organization</option>
            </select>
          </label>
          <small>
            {crossTenant
              ? "Sharing past the team is on (chat_cache_cross_tenant): an answer stored for one team can be served to the others it names."
              : "Sharing past the team needs chat_cache_cross_tenant; until then it is saved but ignored, and answers stay within the key or team."}
          </small>
          <label>
            Maximum embedding input characters
            <input
              type="number"
              min={0}
              max={Number(
                cacheIntegerPolicy("models[].semantic_cache.max_input_chars")
                  .maximum,
              )}
              step={1}
              value={policy.max_input_chars ?? ""}
              placeholder={`0 uses ${cacheIntegerPolicy("models[].semantic_cache.max_input_chars").default}`}
              onChange={(e) =>
                set({
                  max_input_chars:
                    e.target.value === "" ? undefined : Number(e.target.value),
                })
              }
            />
          </label>
          <Help>
            Zero or empty uses{" "}
            {
              cacheIntegerPolicy("models[].semantic_cache.max_input_chars")
                .default
            }{" "}
            Unicode characters (runes); positive values{" "}
            {
              cacheIntegerPolicy("models[].semantic_cache.max_input_chars")
                .minimum
            }
            –
            {
              cacheIntegerPolicy("models[].semantic_cache.max_input_chars")
                .maximum
            }
            . Inactive without an embedding model.
          </Help>
          <Help>
            TTL between {cacheDurationRange("models[].semantic_cache.ttl")}.
            Calibrate the threshold with the X-Gateway-Cache-Similarity header
            of each hit: it depends on the embedding model. Clients opt out with
            Cache-Control no-cache or no-store, or X-Gateway-Cache: bypass.
          </Help>
        </>
      )}
    </fieldset>
  );
}
