import { useEffect, useState } from "react";
import { api, can, type Config } from "./api";
import { contentLevelLabels } from "./contentAccess";
import { conversationOf, type ChatMessage } from "./traceModel.ts";

// Captured content in the trace detail. Everything here comes
// from the two content read APIs, which ask the server's content ladder
// (contentAccessFor) for the record's team: the reveal answers the views
// this reader's permissions cover and names what it withheld, and the
// media read answers an attachment only to a reader with
// content_media:read. Both are explicit, audited reads: nothing is fetched
// until the reader asks.

type Side = {
  format: string;
  encoding: string;
  body: string;
  truncated: boolean;
  dialect?: string;
  same_as_received?: boolean;
};
type MediaRef = {
  id: string;
  source: string;
  kind: string;
  content_type: string;
  bytes: number;
  stored: boolean;
  reason?: string;
};
type Revealed = {
  level?: string;
  withheld?: string[];
  request?: Side;
  request_sent?: Side;
  response?: Side;
  reasoning?: Side;
  media?: MediaRef[];
  // Text level: the conversation and the answer's text.
  input?: unknown;
  input_unreadable?: boolean;
  output?: string;
  output_truncated?: boolean;
  // Raw level: the same exchange as messages, beside the exchanged bytes.
  conversation?: unknown;
  answer?: string;
  answer_truncated?: boolean;
};
type CaptureRecord = {
  id: string;
  captured: string;
  expires_at: string;
  media_count?: number;
  reasoning_bytes?: number;
  purposes?: string[];
  output_blocked?: boolean;
};

const imageTypes = new Set([
  "image/png",
  "image/jpeg",
  "image/gif",
  "image/webp",
]);

// The media read answers bytes as a download; the console turns an image
// into a data URL and audio into an object URL, the two sources its
// content security policy admits. Anything else is offered as a file.
async function fetchMedia(
  captureID: string,
  mediaID: string,
  kind: string,
  csrf: string,
  signal: AbortSignal,
): Promise<{ kind: "image" | "audio" | "file"; url: string; type: string }> {
  const res = await fetch(
    `/api/v1/admin/content-captures/${encodeURIComponent(captureID)}/media/${encodeURIComponent(mediaID)}`,
    {
      method: "POST",
      credentials: "same-origin",
      headers: { "X-CSRF-Token": csrf },
      signal,
    },
  );
  if (!res.ok) {
    const body = await res.json().catch(() => null);
    throw new Error(
      body?.error?.message || `Media unavailable (${res.status})`,
    );
  }
  const type = res.headers.get("Content-Type") ?? "application/octet-stream";
  const blob = await res.blob();
  if (imageTypes.has(type)) {
    const url = await new Promise<string>((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(String(reader.result));
      reader.onerror = () => reject(new Error("The image could not be read"));
      reader.readAsDataURL(blob);
    });
    return { kind: "image", url, type };
  }
  const url = URL.createObjectURL(blob);
  // Audio whose format the capture could not name is served as bytes; a
  // player can still read it, and it can run nothing.
  return {
    kind: type.startsWith("audio/") || kind === "audio" ? "audio" : "file",
    url,
    type,
  };
}

function InlineMedia({
  captureID,
  media,
  csrf,
}: {
  captureID: string;
  media: MediaRef;
  csrf: string;
}) {
  const [state, setState] = useState<
    | { kind: "loading" }
    | { kind: "error"; text: string }
    | { kind: "image" | "audio" | "file"; url: string; type: string }
  >({ kind: "loading" });
  useEffect(() => {
    if (!media.stored) return;
    const controller = new AbortController();
    let objectURL = "";
    fetchMedia(captureID, media.id, media.kind, csrf, controller.signal)
      .then((m) => {
        if (m.kind !== "image") objectURL = m.url;
        setState(m);
      })
      .catch((e: Error) => {
        if (!controller.signal.aborted)
          setState({ kind: "error", text: e.message });
      });
    return () => {
      controller.abort();
      if (objectURL) URL.revokeObjectURL(objectURL);
    };
  }, [captureID, media.id, media.kind, media.stored, csrf]);
  const caption = `${media.kind} · ${media.content_type} · ${media.bytes.toLocaleString()} bytes · ${media.source}`;
  if (!media.stored)
    return (
      <figure className="span-media span-media-missing">
        <figcaption>
          {caption} · not stored ({(media.reason ?? "limit").replace(/_/g, " ")}
          )
        </figcaption>
      </figure>
    );
  return (
    <figure className="span-media" data-media-id={media.id}>
      {state.kind === "loading" && (
        <div className="span-media-wait" aria-busy="true">
          Loading {media.kind}…
        </div>
      )}
      {state.kind === "error" && (
        <div className="span-media-wait" role="alert">
          {state.text}
        </div>
      )}
      {state.kind === "image" && (
        <img src={state.url} alt={`Captured ${media.kind} ${media.id}`} />
      )}
      {state.kind === "audio" && (
        <>
          <audio
            controls
            src={state.url}
            aria-label={`Captured audio ${media.id}`}
          />
          {!state.type.startsWith("audio/") && (
            <a href={state.url} download={media.id}>
              Download the audio
            </a>
          )}
        </>
      )}
      {state.kind === "file" && (
        <a href={state.url} download={media.id}>
          Download {media.kind}
        </a>
      )}
      <figcaption>{caption}</figcaption>
    </figure>
  );
}

function Conversation({
  messages,
  captureID,
  media,
  csrf,
}: {
  messages: ChatMessage[];
  captureID: string;
  media: MediaRef[];
  csrf: string;
}) {
  const byID = new Map(media.map((m) => [m.id, m]));
  return (
    <ol className="span-chat" aria-label="Conversation">
      {messages.map((m, i) => (
        <li key={i} className={`span-chat-message span-chat-${m.role}`}>
          <span className="span-chat-role">{m.role}</span>
          <div className="span-chat-body">
            {m.parts.length === 0 && (
              <span className="span-chat-empty">(empty)</span>
            )}
            {m.parts.map((p, j) => {
              switch (p.type) {
                case "text":
                  return <p key={j}>{p.text}</p>;
                case "tool":
                  return (
                    <div key={j} className="span-chat-tool">
                      <strong>Tool call: {p.name}</strong>
                      <pre>{p.text}</pre>
                    </div>
                  );
                case "withheld":
                  return (
                    <p key={j} className="span-chat-withheld">
                      {p.kind} not shown with your permissions
                    </p>
                  );
                case "media": {
                  const ref = byID.get(p.id);
                  return ref ? (
                    <InlineMedia
                      key={j}
                      captureID={captureID}
                      media={ref}
                      csrf={csrf}
                    />
                  ) : (
                    <p key={j} className="span-chat-withheld">
                      {p.label || "media"} attachment
                    </p>
                  );
                }
                default:
                  return <pre key={j}>{p.text}</pre>;
              }
            })}
          </div>
        </li>
      ))}
    </ol>
  );
}

function RawSide({ label, side }: { label: string; side: Side }) {
  let body = side.encoding === "base64" ? `base64: ${side.body}` : side.body;
  if (side.encoding !== "base64") {
    try {
      body = JSON.stringify(JSON.parse(side.body), null, 2);
    } catch {
      // Not JSON (streamed text): shown as it is.
    }
  }
  return (
    <div className="span-raw">
      <strong>
        {label}
        {side.format === "stream_text" ? " (streamed text)" : ""}
        {side.truncated ? " · truncated" : ""}
      </strong>
      <pre>{body}</pre>
    </div>
  );
}

// SpanContent shows the captured content of a request span.
export function SpanContent({
  config,
  csrf,
  requestID,
}: {
  config: Config | null;
  csrf: string;
  requestID: string;
}) {
  const allowed =
    !!config?.features.content_capture && can(config, "content_structure:read");
  const [records, setRecords] = useState<CaptureRecord[] | null>(null);
  const [levels, setLevels] = useState<Record<string, string>>({});
  const [shown, setShown] = useState<Record<string, Revealed>>({});
  const [raw, setRaw] = useState(false);
  const [message, setMessage] = useState("");
  useEffect(() => {
    setRecords(null);
    setShown({});
    setMessage("");
    if (!allowed || !requestID) return;
    const controller = new AbortController();
    api<{ data: CaptureRecord[]; levels?: Record<string, string> }>(
      `/content-captures?request_id=${encodeURIComponent(requestID)}`,
      { signal: controller.signal },
    )
      .then((r) => {
        setRecords(r.data || []);
        setLevels(r.levels || {});
      })
      .catch((e: Error) => {
        if (!controller.signal.aborted) setMessage(e.message);
      });
    return () => controller.abort();
  }, [allowed, requestID]);
  if (!allowed)
    return (
      <p className="span-content-note" role="note">
        Captured content is shown to readers with a content permission.
      </p>
    );
  if (message)
    return (
      <p className="span-content-note" role="alert">
        {message}
      </p>
    );
  if (!records) return null;
  if (!records.length)
    return (
      <p className="span-content-note" role="note">
        No content was captured for this request.
      </p>
    );
  return (
    <section className="span-content" aria-label="Captured content">
      {records.map((rec) => {
        const content = shown[rec.id];
        const level = levels[rec.id];
        const media = content?.media ?? [];
        const messages = conversationOf(
          content?.input ?? content?.conversation,
        );
        const answer = content?.output ?? content?.answer;
        const used = new Set(
          messages.flatMap((m) =>
            m.parts.flatMap((p) => (p.type === "media" ? [p.id] : [])),
          ),
        );
        const loose = media.filter((m) => !used.has(m.id));
        return (
          <div key={rec.id} className="span-content-record">
            <p className="span-content-note">
              Captured{" "}
              {rec.captured === "both" ? "request and response" : rec.captured}
              {rec.output_blocked ? " · answer blocked by a guardrail" : ""}
              {rec.media_count
                ? ` · ${rec.media_count} media attachment${rec.media_count === 1 ? "" : "s"}`
                : ""}
              {rec.reasoning_bytes ? " · reasoning kept apart" : ""}
              {" · "}kept until {new Date(rec.expires_at).toLocaleDateString()}
            </p>
            {level === "structure" || level === "none" ? (
              <p className="span-content-note" role="note">
                Your permissions cover this record's metadata, not its content.
              </p>
            ) : !content ? (
              <button
                type="button"
                className="identity-button"
                onClick={async () => {
                  try {
                    const out = await api<Revealed>(
                      `/content-captures/${encodeURIComponent(rec.id)}/reveal`,
                      { method: "POST" },
                      csrf,
                    );
                    setShown((prev) => ({ ...prev, [rec.id]: out }));
                  } catch (e) {
                    setMessage((e as Error).message);
                  }
                }}
              >
                Show input and output
              </button>
            ) : (
              <>
                <div className="span-content-bar">
                  <small>
                    This read was recorded in the audit log. You were shown{" "}
                    {contentLevelLabels[content.level ?? ""] ?? "this record"}.
                  </small>
                  {(content.request ||
                    content.request_sent ||
                    content.response) && (
                    <div
                      className="span-toggle"
                      role="group"
                      aria-label="Content rendering"
                    >
                      <button
                        type="button"
                        aria-pressed={!raw}
                        onClick={() => setRaw(false)}
                      >
                        Chat
                      </button>
                      <button
                        type="button"
                        aria-pressed={raw}
                        onClick={() => setRaw(true)}
                      >
                        Raw JSON
                      </button>
                    </div>
                  )}
                </div>
                {raw ? (
                  <>
                    {content.request && (
                      <RawSide
                        label="Request as received"
                        side={content.request}
                      />
                    )}
                    {content.request_sent &&
                      (content.request_sent.same_as_received ? (
                        <p className="span-content-note">
                          Request as sent: identical to the request as received
                          (no input guardrail changed it).
                        </p>
                      ) : (
                        <RawSide
                          label="Request as sent (after input guardrails)"
                          side={content.request_sent}
                        />
                      ))}
                    {content.response && (
                      <RawSide label="Response" side={content.response} />
                    )}
                  </>
                ) : (
                  <>
                    <h5>Input (sent view)</h5>
                    {messages.length ? (
                      <Conversation
                        messages={messages}
                        captureID={rec.id}
                        media={media}
                        csrf={csrf}
                      />
                    ) : (
                      <p className="span-content-note">
                        {content.input_unreadable
                          ? "The sent view cannot be shown as a conversation (truncated or not a conversation)."
                          : content.withheld?.includes("sent")
                            ? "The sent view is not shown with your permissions."
                            : "No conversation in this record; see Raw JSON."}
                      </p>
                    )}
                    <h5>
                      Output
                      {(content.output_truncated ?? content.answer_truncated)
                        ? " · truncated"
                        : ""}
                    </h5>
                    {answer !== undefined && answer !== "" ? (
                      <div className="span-chat-message span-chat-assistant">
                        <span className="span-chat-role">assistant</span>
                        <div className="span-chat-body">
                          <p>{answer}</p>
                        </div>
                      </div>
                    ) : (
                      <p className="span-content-note">
                        No answer text in this record.
                      </p>
                    )}
                  </>
                )}
                {content.reasoning && (
                  <details className="span-reasoning">
                    <summary>Model reasoning</summary>
                    <pre>
                      {content.reasoning.encoding === "base64"
                        ? `base64: ${content.reasoning.body}`
                        : content.reasoning.body}
                    </pre>
                  </details>
                )}
                {loose.length > 0 && (
                  <div className="span-media-list" aria-label="Attachments">
                    <h5>Attachments</h5>
                    {loose.map((m) => (
                      <InlineMedia
                        key={m.id}
                        captureID={rec.id}
                        media={m}
                        csrf={csrf}
                      />
                    ))}
                  </div>
                )}
                {content.withheld && content.withheld.length > 0 && (
                  <p className="span-content-note" role="note">
                    Not shown with your permissions:{" "}
                    {content.withheld.join(", ")}.
                  </p>
                )}
              </>
            )}
          </div>
        );
      })}
    </section>
  );
}
