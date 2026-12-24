import type { Model } from "./api";

export function modelSaveBody(value: Model, version?: number) {
  // A model alias carries only its ID, canonical model (or, for a moving
  // alias, what it follows) and disabled state.
  const modelPayload = value.follows
    ? {
        id: value.id,
        follows: {
          family: value.follows.family.trim(),
          provider: value.follows.provider,
        },
        targets: [],
        passthrough: null,
        disabled: value.disabled,
      }
    : value.alias_of
      ? {
          id: value.id,
          alias_of: value.alias_of,
          targets: [],
          passthrough: null,
          disabled: value.disabled,
        }
      : {
          hub: value.hub,
          system_prompt: value.system_prompt,
          passthrough: value.passthrough ?? null,
          request_timeout: value.request_timeout,
          attempt_timeout: value.attempt_timeout,
          stream_timeouts: value.stream_timeouts,
          id: value.id,
          targets: value.targets,
          capabilities: value.capabilities,
          input_modalities: value.input_modalities,
          cache: value.cache,
          semantic_cache: value.semantic_cache,
          retry: value.retry,
          latency_routing: value.latency_routing,
          adaptive_routing: value.adaptive_routing,
          affinity: value.affinity,
          canary: value.canary,
          prompt_compression: value.prompt_compression,
          context_overflow: value.context_overflow,
          auto_route: value.auto_route,
          routing_strategy: value.routing_strategy,
          context_window_fallback: value.context_window_fallback,
          content_policy_fallback: value.content_policy_fallback,
          unsupported_parameters: value.unsupported_parameters,
          stream_usage: value.stream_usage,
          stream_settle_on_disconnect: value.stream_settle_on_disconnect,
          batch: value.batch,
          speech: value.speech,
          file_defaults: value.file_defaults,
          max_request_body_mib: value.max_request_body_mib,
          // models[].codex: edited in ModelCodexFields; passed on
          // as it stands so a save of another field does not erase it.
          codex: value.codex,
          disabled: value.disabled,
        };
  return { version, model: modelPayload };
}
