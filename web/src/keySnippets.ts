// "Use it from an app": the first call with a key the console just
// created, for the clients people point at a gateway with a key (not a
// plan sign-in, which is the "Connect a coding client" dialog). Each
// snippet has this gateway's address, the key and a model the key may call
// filled in. The key is set once in GATEWAY_KEY and read from there.

import { connectValuesValid } from "./clientConnect.ts";

export type KeySnippetClient = "curl" | "python" | "claude_code" | "codex";

export const keySnippetClients: {
  id: KeySnippetClient;
  label: string;
  // The route scopes that let the key make this call; route:* allows all.
  scopes: string[];
}[] = [
  { id: "curl", label: "curl", scopes: ["route:chat"] },
  { id: "python", label: "Python (OpenAI SDK)", scopes: ["route:chat"] },
  { id: "claude_code", label: "Claude Code", scopes: ["route:messages"] },
  { id: "codex", label: "Codex", scopes: ["route:responses"] },
];

// The clients a key's scopes allow.
export function snippetClientsFor(scopes: string[]): KeySnippetClient[] {
  return keySnippetClients
    .filter(
      (c) =>
        scopes.includes("route:*") ||
        c.scopes.every((scope) => scopes.includes(scope)),
    )
    .map((c) => c.id);
}

// The route capability each app calls.
const appCapability: Record<KeySnippetClient, string> = {
  curl: "chat",
  python: "chat",
  claude_code: "messages",
  codex: "responses",
};

export type CatalogModel = {
  id: string;
  disabled?: boolean;
  capabilities?: string[];
};

// The model a snippet names: an alias the key allows that the catalog the
// console shows says serves the app's route (an alias without
// capabilities serves chat, as the gateway reads it); for a key with "*" or
// a prefix, the first such catalog alias it covers, never a wildcard alias
// itself. "" when none can be checked: the panel then says so instead of
// naming a model the route would refuse.
export function snippetModel(
  client: KeySnippetClient,
  allowed: string[],
  catalog: CatalogModel[],
): string {
  const capability = appCapability[client];
  const usable = catalog.filter(
    (m) =>
      !m.disabled &&
      !m.id.endsWith("/*") &&
      (m.capabilities?.length
        ? m.capabilities.includes(capability)
        : capability === "chat"),
  );
  const named = allowed.find((a) => usable.some((m) => m.id === a));
  if (named) return named;
  return (
    usable.find((m) =>
      allowed.some(
        (entry) =>
          entry === "*" ||
          (entry.endsWith("/*") && m.id.startsWith(entry.slice(0, -1))),
      ),
    )?.id || ""
  );
}

export function keySnippet(
  client: KeySnippetClient,
  values: { origin: string; key: string; model: string },
): string | null {
  if (!connectValuesValid(values) || !values.model) return null;
  const { origin, key, model } = values;
  const setKey = `export GATEWAY_KEY='${key}'`;
  switch (client) {
    case "curl":
      // The header reaches curl on stdin (--config -), written by the
      // shell's printf: never in curl's arguments, which other users of
      // the machine can read.
      return `${setKey}
printf 'header = "Authorization: Bearer %s"\\n' "$GATEWAY_KEY" | curl --config - \\
  ${origin}/v1/chat/completions \\
  -H 'Content-Type: application/json' \\
  -d '{"model": "${model}", "messages": [{"role": "user", "content": "Hello"}]}'`;
    case "python":
      return `${setKey}
pip install openai
python3 - <<'EOF'
import os
from openai import OpenAI

client = OpenAI(base_url="${origin}/v1", api_key=os.environ["GATEWAY_KEY"])
answer = client.chat.completions.create(
    model="${model}",
    messages=[{"role": "user", "content": "Hello"}],
)
print(answer.choices[0].message.content)
EOF`;
    case "claude_code":
      // The gateway key replaces a plan sign-in: Claude Code sends it as
      // a bearer token and bills the gateway's connection, per token.
      return `${setKey}
ANTHROPIC_BASE_URL='${origin}' ANTHROPIC_AUTH_TOKEN="$GATEWAY_KEY" ANTHROPIC_MODEL='${model}' claude`;
    case "codex":
      // A provider given on the command line: nothing is written to
      // Codex's configuration.
      return `${setKey}
codex -c 'model_provider="m7gtw-key"' \\
  -c 'model_providers.m7gtw-key={name="m7gtw",base_url="${origin}/v1",env_key="GATEWAY_KEY",wire_api="responses"}' \\
  -c 'model="${model}"'`;
  }
}
