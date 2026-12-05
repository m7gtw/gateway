import type { PromptCache, Target } from "./api";

// Prompt cache points of a Claude target: Anthropic Messages or
// Claude on Amazon Bedrock. Off keeps the request as the client sent it;
// the client's own cache_control is carried either way.
const points: {
  id: NonNullable<PromptCache["points"]>[number];
  label: string;
}[] = [
  { id: "tools", label: "End of the tool definitions" },
  { id: "system", label: "End of the system prompt" },
  { id: "history", label: "End of the conversation before the last turn" },
  { id: "last_message", label: "End of the last turn" },
];
const defaultPoints = ["tools", "system", "history"];

export function TargetPromptCacheFields({
  target,
  protocol,
  onChange,
}: {
  target: Target;
  protocol?: string;
  onChange: (target: Target) => void;
}) {
  const cache = target.prompt_cache;
  const auto = cache?.mode === "auto";
  const chosen = cache?.points?.length ? cache.points : defaultPoints;
  const update = (next: PromptCache | undefined) => {
    const t = { ...target };
    if (next) t.prompt_cache = next;
    else delete t.prompt_cache;
    onChange(t);
  };
  if (protocol !== "anthropic" && protocol !== "bedrock") {
    // A provider change leaves a stored setting the server refuses on this
    // protocol: say so and offer to remove it.
    if (!cache) return null;
    return (
      <fieldset className="target-routing" aria-label="Target prompt cache">
        <legend>Prompt cache</legend>
        <small>
          Prompt cache applies to Anthropic and Bedrock Claude targets only;
          remove it to save this target.
        </small>
        <button type="button" onClick={() => update(undefined)}>
          Remove prompt cache
        </button>
      </fieldset>
    );
  }
  // Bedrock places automatic points only on a model ID that names Claude.
  const claude =
    protocol === "anthropic" || target.model.includes("anthropic.claude");
  return (
    <fieldset className="target-routing" aria-label="Target prompt cache">
      <legend>Prompt cache</legend>
      <label>
        Automatic cache points
        <select
          value={auto ? "auto" : "off"}
          onChange={(e) =>
            update(
              e.target.value === "auto"
                ? { ...cache, mode: "auto" }
                : undefined,
            )
          }
        >
          <option value="off">Off (client cache_control only)</option>
          <option value="auto" disabled={!claude && !auto}>
            Auto
          </option>
        </select>
      </label>
      <small>
        {!claude
          ? "Auto needs a Claude model ID on Bedrock (anthropic.claude-…)."
          : auto
            ? "The gateway marks cache points when the client marked none; at most four per request, and only where the prefix reaches the model's minimum."
            : "Requests go as the client sent them; cache_control the client sends still reaches Claude."}
      </small>
      {auto && (
        <>
          <label>
            Cache lifetime
            <select
              value={cache?.ttl || "5m"}
              onChange={(e) =>
                update({
                  ...cache,
                  mode: "auto",
                  ttl: e.target.value as PromptCache["ttl"],
                })
              }
            >
              <option value="5m">5 minutes (writes at 1.25x input)</option>
              <option value="1h">1 hour (writes at 2x input)</option>
            </select>
          </label>
          <div className="editor-label">Cache points</div>
          {points.map((point) => (
            <label key={point.id}>
              <input
                type="checkbox"
                checked={chosen.includes(point.id)}
                // One point at least: an empty list means the defaults.
                disabled={chosen.length === 1 && chosen.includes(point.id)}
                onChange={(e) => {
                  const next = points
                    .map((p) => p.id)
                    .filter((id) =>
                      id === point.id ? e.target.checked : chosen.includes(id),
                    );
                  const t: PromptCache = { ...cache, mode: "auto" };
                  if (next.length && next.join() !== defaultPoints.join())
                    t.points = next;
                  else delete t.points;
                  update(t);
                }}
              />
              {point.label}
            </label>
          ))}
          <label>
            Minimum prefix tokens
            <input
              type="number"
              min={1}
              max={1000000}
              step={1}
              placeholder="Unset: the model's documented minimum"
              value={cache?.min_prefix_tokens ?? ""}
              onChange={(e) => {
                const t: PromptCache = { ...cache, mode: "auto" };
                if (e.target.value === "") delete t.min_prefix_tokens;
                else t.min_prefix_tokens = Number(e.target.value);
                update(t);
              }}
            />
          </label>
        </>
      )}
    </fieldset>
  );
}
