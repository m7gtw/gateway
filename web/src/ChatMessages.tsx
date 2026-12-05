import { useState } from "react";
import "./dataDisplay.css";

type Part = { type?: string; text?: string; image_url?: unknown };
type Message = { role: string; content: unknown };

function isMessages(value: unknown): value is Message[] {
  return (
    Array.isArray(value) &&
    value.length > 0 &&
    value.every(
      (m) =>
        !!m &&
        typeof m === "object" &&
        typeof (m as Message).role === "string" &&
        "content" in (m as object),
    )
  );
}

function partText(content: unknown): string {
  if (typeof content === "string") return content;
  if (Array.isArray(content))
    return content
      .map((p: Part) =>
        typeof p === "string"
          ? p
          : p?.type === "text" || typeof p?.text === "string"
            ? p.text || ""
            : p?.type === "image_url" || p?.image_url
              ? "[image]"
              : `[${p?.type || "part"}]`,
      )
      .join("\n");
  return content === null || content === undefined
    ? ""
    : JSON.stringify(content);
}

// ChatMessages renders captured chat input as turns, with the raw JSON one
// click away. The review screen printed the input as a raw JSON
// array string (`[{"role":"user",...}]`). Anything that is not a message
// list prints as text.
export function ChatMessages({
  value,
  label = "Input",
}: {
  value: unknown;
  label?: string;
}) {
  const [raw, setRaw] = useState(false);
  if (!isMessages(value))
    return (
      <p>
        <b>{label}</b>{" "}
        {typeof value === "string" ? value : JSON.stringify(value ?? "")}
      </p>
    );
  return (
    <div className="chat-messages" aria-label={label}>
      <div className="chat-messages-head">
        <b>{label}</b>
        <button
          type="button"
          className="identity-link"
          aria-pressed={raw}
          onClick={() => setRaw((v) => !v)}
        >
          {raw ? "Show as chat" : "Raw JSON"}
        </button>
      </div>
      {raw ? (
        <pre className="chat-messages-raw">
          {JSON.stringify(value, null, 2)}
        </pre>
      ) : (
        <ol className="chat-turns">
          {value.map((m, i) => (
            <li key={i} className={`chat-turn chat-turn-${m.role}`}>
              <small>{m.role}</small>
              <p>{partText(m.content)}</p>
            </li>
          ))}
        </ol>
      )}
    </div>
  );
}
