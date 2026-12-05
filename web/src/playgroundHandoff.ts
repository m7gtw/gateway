import type { PlaygroundMessage } from "./playgroundClient";

// "Open in Playground": a
// captured conversation opens in the Playground to be tried again. It
// stays in memory for this tab and authorization generation only. Reload,
// logout or a changed identity/access context discards it; content never enters
// browser storage, URLs or telemetry.

export type PlaygroundHandoff = {
  model: string;
  system: string;
  messages: PlaygroundMessage[];
  prompt: string;
  source: string;
};

// The owner is an in-memory capability for one committed console session/access
// generation. Re-enabling the same permissions creates a new owner; old async
// capture responses cannot become current again.
export type PlaygroundHandoffOwner = Readonly<{ generation: symbol }>;
let currentOwner: PlaygroundHandoffOwner | null = null;
let pending: {
  owner: PlaygroundHandoffOwner;
  handoff: PlaygroundHandoff;
} | null = null;

export function setPlaygroundHandoffOwner(
  owner: PlaygroundHandoffOwner | null,
) {
  if (owner !== currentOwner) pending = null;
  currentOwner = owner;
}

export function revokePlaygroundHandoffOwner(
  owner: PlaygroundHandoffOwner | null,
) {
  if (owner === currentOwner) setPlaygroundHandoffOwner(null);
}

// text reads an OpenAI message content: a string or text parts.
function text(content: unknown): string {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  return content
    .map((p) =>
      p && typeof p === "object" && (p as { type?: string }).type === "text"
        ? String((p as { text?: unknown }).text ?? "")
        : "",
    )
    .filter(Boolean)
    .join("\n");
}

// handoffFromMessages keeps system turns as the system prompt, the user and
// assistant turns as history, and the last user turn in the prompt box, so
// the reviewer sends it again. Tool turns and images are left out.
export function handoffFromMessages(
  input: unknown,
  model: string,
  source: string,
): PlaygroundHandoff | null {
  const list = Array.isArray(input)
    ? input
    : input &&
        typeof input === "object" &&
        Array.isArray((input as { messages?: unknown }).messages)
      ? (input as { messages: unknown[] }).messages
      : null;
  if (!list) return null;
  const system: string[] = [];
  const messages: PlaygroundMessage[] = [];
  for (const m of list) {
    if (!m || typeof m !== "object") continue;
    const { role, content } = m as { role?: string; content?: unknown };
    const body = text(content);
    if (!body) continue;
    if (role === "system" || role === "developer") system.push(body);
    else if (role === "user" || role === "assistant")
      messages.push({ role, content: body });
  }
  let prompt = "";
  if (messages.at(-1)?.role === "user") prompt = messages.pop()!.content;
  if (!prompt && !messages.length) return null;
  return { model, system: system.join("\n\n"), messages, prompt, source };
}

export function openInPlayground(
  handoff: PlaygroundHandoff,
  owner: PlaygroundHandoffOwner | null,
): boolean {
  if (!owner || owner !== currentOwner) return false;
  // Copy the finite payload so a source's later state mutation cannot change it.
  pending = {
    owner,
    handoff: {
      model: handoff.model,
      system: handoff.system,
      messages: handoff.messages.map((m) => ({ ...m })),
      prompt: handoff.prompt,
      source: handoff.source,
    },
  };
  try {
    window.location.hash = "#/playground";
    return true;
  } catch {
    pending = null;
    return false;
  }
}

export function takePlaygroundHandoff(
  owner: PlaygroundHandoffOwner | null,
): PlaygroundHandoff | null {
  const next = pending;
  pending = null;
  return owner && owner === currentOwner && next?.owner === owner
    ? next.handoff
    : null;
}
