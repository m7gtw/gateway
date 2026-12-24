import type { ComponentType } from "react";
import type { Config } from "./api";
import type { PlaygroundToolbar } from "./Playground";
import { PlaygroundMedia, MediaResultView } from "./PlaygroundMedia";
import {
  PlaygroundA2A,
  PlaygroundImageEdits,
  PlaygroundInteractions,
  PlaygroundMCP,
} from "./PlaygroundDirect";
import { PlaygroundRealtime } from "./PlaygroundRealtime";
import type { TraceSelection } from "./PlaygroundTrace";
import type { PlaygroundModelOption } from "./playgroundCatalog";
import { dialects, type Dialect } from "./playgroundDialects";
import type { MediaMode } from "./playgroundMediaClient";

export type EndpointInput =
  | "messages"
  | "prompt"
  | "text-list"
  | "file-upload"
  | "images+prompt"
  | "agent-message"
  | "tool-args"
  | "realtime-mic";

export type EndpointComposerProps = {
  config: Config;
  selection: PlaygroundModelOption;
  gatewayKey: string;
  requestHeaders: Record<string, string>;
  useSession: boolean;
  session: number;
  codeHost: HTMLElement | null;
  toolbar: PlaygroundToolbar;
  onTrace: (trace: TraceSelection | null) => void;
  onBusy: (busy: boolean) => void;
};

type Endpoint = {
  id: string;
  path: string;
  label: string;
  capability: string;
  target?: "agent" | "server";
  flags: readonly string[];
  inputKind: EndpointInput;
} & (
  | { dialect: Dialect; Composer?: undefined }
  | { dialect?: undefined; Composer: ComponentType<EndpointComposerProps> }
);

function media(
  id: string,
  path: string,
  label: string,
  mode: MediaMode,
  inputKind: EndpointInput,
  inputLabel: string,
): Endpoint {
  return {
    id,
    path,
    label,
    capability: id,
    inputKind,
    flags: ["playground_media"],
    Composer: (props) => (
      <PlaygroundMedia
        {...props}
        mode={mode}
        path={path}
        label={label}
        inputKind={inputKind}
        inputLabel={inputLabel}
        Result={MediaResultView}
      />
    ),
  };
}

// Each composer owns its endpoint's options, submission and result view.
// Message dialects share the conversation composer and differ at the wire.
export const playgroundEndpoints: readonly Endpoint[] = [
  ...dialects.map(({ id, path, label }): Endpoint => ({
    id,
    path,
    label,
    capability: id,
    dialect: id,
    inputKind: "messages",
    flags: id === "chat" ? [] : ["playground_dialects"],
  })),
  media(
    "images",
    "/v1/images/generations",
    "Images",
    "images",
    "prompt",
    "Describe the image",
  ),
  media(
    "embeddings",
    "/v1/embeddings",
    "Embeddings",
    "embeddings",
    "text-list",
    "Texts to embed, one per line (up to 8)",
  ),
  media(
    "audio_speech",
    "/v1/audio/speech",
    "Speech",
    "speech",
    "prompt",
    "Text to speak",
  ),
  media(
    "audio_transcriptions",
    "/v1/audio/transcriptions",
    "Transcription",
    "transcription",
    "file-upload",
    "Audio file",
  ),
  media(
    "moderations",
    "/v1/moderations",
    "Moderation",
    "moderations",
    "text-list",
    "Texts to moderate, one per line",
  ),
  media("rerank", "/v1/rerank", "Rerank", "rerank", "text-list", "Query"),
  media(
    "video",
    "/v1/videos/generations",
    "Video",
    "video",
    "prompt",
    "Describe the video",
  ),
  {
    id: "image_edits",
    path: "/v1/images/edits",
    label: "Image edits",
    capability: "image_edits",
    inputKind: "images+prompt",
    flags: ["playground_media"],
    Composer: PlaygroundImageEdits,
  },
  {
    id: "a2a",
    path: "/a2a/{agent_id}",
    label: "A2A",
    capability: "a2a",
    target: "agent",
    inputKind: "agent-message",
    flags: ["a2a_agents"],
    Composer: PlaygroundA2A,
  },
  {
    id: "mcp_call",
    path: "/v1/mcp/servers/{id}/tools/call",
    label: "MCP tool call",
    capability: "mcp_call",
    target: "server",
    inputKind: "tool-args",
    flags: ["playground_tools", "mcp_registry", "mcp_execution"],
    Composer: PlaygroundMCP,
  },
  {
    id: "interactions",
    path: "/v1beta/interactions",
    label: "Gemini Interactions",
    capability: "interactions",
    inputKind: "prompt",
    flags: ["playground_dialects"],
    Composer: PlaygroundInteractions,
  },
  {
    id: "realtime",
    path: "/v1/realtime",
    label: "Realtime",
    capability: "realtime",
    inputKind: "realtime-mic",
    flags: ["playground_realtime", "realtime_client_secrets"],
    Composer: ({ selection, ...props }) => (
      <PlaygroundRealtime {...props} model={selection.alias} />
    ),
  },
];

export function enabledPlaygroundEndpoints(config: Config) {
  return playgroundEndpoints.filter(
    ({ capability, flags, target }) =>
      config.features.playground &&
      flags.every((flag) => config.features[flag]) &&
      (target ||
        config.features[
          config.inference_capability_flags[capability] ??
            (capability === "realtime" ? "realtime" : "")
        ]),
  );
}
