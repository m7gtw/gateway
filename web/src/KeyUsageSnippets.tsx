import { Help } from "./Help";
import { useState } from "react";
import { Check, Copy } from "lucide-react";
import {
  keySnippet,
  keySnippetClients,
  snippetClientsFor,
  snippetModel,
  type CatalogModel,
  type KeySnippetClient,
} from "./keySnippets";

// "Use it from an app", under a key's one-time secret: the first call from
// curl, the OpenAI SDK, Claude Code or Codex with this gateway's address,
// the key and a model it may call filled in. Only the clients the key's
// scopes allow are offered.
export function KeyUsageSnippets({
  secret,
  scopes,
  allowedModels,
  catalog,
}: {
  secret: string;
  scopes: string[];
  allowedModels: string[];
  catalog: CatalogModel[];
}) {
  const clients = snippetClientsFor(scopes);
  const [client, setClient] = useState<KeySnippetClient | "">(clients[0] || "");
  const [copied, setCopied] = useState(false);
  const chosen = clients.includes(client as KeySnippetClient)
    ? (client as KeySnippetClient)
    : clients[0];
  if (!chosen) return null;
  const model = snippetModel(chosen, allowedModels, catalog);
  const code = model
    ? keySnippet(chosen, { origin: window.location.origin, key: secret, model })
    : null;
  const label = keySnippetClients.find((c) => c.id === chosen)!.label;
  return (
    <div className="key-usage">
      <strong>
        Use it from an app
        {code && (
          <Help>
            {chosen === "claude_code"
              ? "Claude Code then uses this key instead of a plan sign-in: requests are billed per token to the gateway's connection."
              : `This gateway's address, the key and the model ${model} are filled in.`}
          </Help>
        )}
      </strong>
      <div role="group" aria-label="App" className="client-connect-segment">
        {keySnippetClients
          .filter((c) => clients.includes(c.id))
          .map((c) => (
            <button
              key={c.id}
              type="button"
              aria-pressed={chosen === c.id}
              onClick={() => {
                setClient(c.id);
                setCopied(false);
              }}
            >
              {c.label}
            </button>
          ))}
      </div>
      {!code && (
        <p className="feature-help" role="status">
          {model
            ? "This console's address or the model's name cannot be put in a command safely; use the values above by hand."
            : `No model this key may call is listed for ${label} in the model catalog you can see. Name a model your key allows that serves ${routeOf(chosen)}.`}
        </p>
      )}
      {code && (
        <pre
          className="client-connect-command"
          tabIndex={0}
          aria-label={`First call from ${label}`}
        >
          {code}
        </pre>
      )}
      {code && (
        <div className="client-connect-run">
          <button
            type="button"
            className="identity-button client-connect-copy copy-icon-button"
            aria-label={copied ? "Copied" : "Copy"}
            title={copied ? "Copied" : "Copy"}
            onClick={() =>
              void navigator.clipboard
                .writeText(code)
                .then(() => setCopied(true))
                .catch(() => setCopied(false))
            }
          >
            {copied ? (
              <Check size={15} aria-hidden="true" />
            ) : (
              <Copy size={15} aria-hidden="true" />
            )}
          </button>
        </div>
      )}
    </div>
  );
}

const routeOf = (client: KeySnippetClient) =>
  client === "claude_code"
    ? "the Messages route"
    : client === "codex"
      ? "the Responses route"
      : "the chat route";
