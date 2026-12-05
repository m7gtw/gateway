import type { PlaygroundMessage } from "./playgroundClient.ts";

// Save a Playground session (playground_save_session) as a new
// prompt revision or as an eval dataset item. Only text turns are saved: a
// prompt holds system, user and assistant messages, never tool turns,
// images or audio.

export type SessionMessage = {
  role: "system" | "user" | "assistant";
  content: string;
};

// sessionMessages: the system prompt, the text turns and the message still
// in the box, as one list. Tool calls, tool results and images are left out
// and counted.
export function sessionMessages(
  system: string,
  history: PlaygroundMessage[],
  prompt: string,
): { messages: SessionMessage[]; skipped: number } {
  const messages: SessionMessage[] = [];
  let skipped = 0;
  if (system.trim()) messages.push({ role: "system", content: system.trim() });
  for (const m of history) {
    if (m.role === "tool" || m.toolCalls?.length || m.image) {
      skipped++;
      if (m.role === "tool" || !m.content) continue;
    }
    if (m.content.trim())
      messages.push({
        role: m.role as "user" | "assistant",
        content: m.content,
      });
  }
  if (prompt.trim()) messages.push({ role: "user", content: prompt.trim() });
  return { messages, skipped };
}

// A template placeholder in saved text would be read as an undeclared
// variable; the registry refuses it, and the console says why first.
export function placeholderIn(messages: SessionMessage[]): boolean {
  return messages.some((m) =>
    /\{\{\s*[A-Za-z_][A-Za-z0-9_]*\s*\}\}/.test(m.content),
  );
}

export const promptIDPattern = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
export const itemIDPattern = /^[A-Za-z0-9_.-]{1,64}$/;

// promptVersionBody is the PUT /prompts/{id} body for a new draft revision
// of an existing prompt: its definition with the session's messages.
export function promptVersionBody(
  entry: { version: number; base_fingerprint: string },
  prompt: Record<string, unknown>,
  messages: SessionMessage[],
) {
  return {
    version: entry.version,
    expected_base_fingerprint: entry.base_fingerprint ?? "",
    prompt: { ...prompt, messages },
  };
}

// newPromptBody is the PUT /prompts/{id} body for a new prompt.
export function newPromptBody(
  id: string,
  team: string,
  name: string,
  messages: SessionMessage[],
) {
  return {
    version: 0,
    expected_base_fingerprint: "",
    prompt: {
      id,
      team,
      name,
      description: "Saved from the Playground",
      disabled: false,
      schema_profile: "flat_strings_v1",
      messages,
      variables: {},
    },
  };
}

// evalItemBody is the PUT /evals/datasets/{id}/items/{item} body: the
// conversation up to the last user message as input, and the last answer
// after it, if any, as the expected output.
export function evalItemBody(messages: SessionMessage[], model: string) {
  let last = messages.length - 1;
  while (last >= 0 && messages[last].role !== "assistant") last--;
  const lastUser = messages.map((m) => m.role).lastIndexOf("user");
  const answered = last > lastUser;
  return {
    input: { messages: answered ? messages.slice(0, last) : messages },
    ...(answered
      ? { expected_output: { content: messages[last].content } }
      : {}),
    metadata: { source: "playground", model },
  };
}

// defaultItemID adds a random suffix: two saves in the same second, or
// another tab, never replace each other's item.
export function defaultItemID(
  now = new Date(),
  suffix = crypto.randomUUID().slice(0, 8),
): string {
  const stamp = now
    .toISOString()
    .replace(/[^0-9]/g, "")
    .slice(0, 14);
  return `playground-${stamp}-${suffix}`;
}
