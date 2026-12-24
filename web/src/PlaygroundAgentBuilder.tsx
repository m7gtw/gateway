import { useEffect, useRef, useState } from "react";
import { api, can, getConfig, type Config, type Model } from "./api";
import { PlaygroundCode } from "./PlaygroundCode";
import { directCurl } from "./PlaygroundDirect";
import { modelSaveBody } from "./modelSaveBody";
import {
  newPromptBody,
  placeholderIn,
  type SessionMessage,
} from "./playgroundSaveBodies";
import type { PlaygroundTarget } from "./playgroundCatalog";
import { mcpOperation } from "./mcpExecutionClient";
import { mcpToolName, toolLimits, type ToolSpec } from "./playgroundToolSpec";
import { More } from "./Help";
import { playgroundTraceparent } from "./playgroundProtocol";

type Saved = { alias: string; model: Model };
type BuilderDraft = {
  id: string;
  name: string;
  prompt: string;
  base: string;
  servers: string[];
  revision?: { version: number; current_revision: number };
  published?: boolean;
};

function writeHeaders() {
  return {
    "X-Request-Id": `playground-${crypto.randomUUID()}`,
    traceparent: playgroundTraceparent(),
  };
}

function eligibleBase(config: Config, alias: string): Model | undefined {
  let model = config.models.find(({ id }) => id === alias);
  if (model?.alias_of)
    model = config.models.find(({ id }) => id === model?.alias_of);
  if (
    model?.targets.length &&
    !model.disabled &&
    !model.auto_route &&
    !model.system_prompt &&
    !model.passthrough &&
    !model.follows &&
    !model.id.endsWith("/*")
  )
    return model;
}

export function agentBuilderAvailable(config: Config) {
  return (
    config.features.playground &&
    config.features.playground_agent_builder &&
    config.admin_role === "admin" &&
    !config.admin_organization_id &&
    can(config, "models:manage") &&
    can(config, "prompts:manage")
  );
}

export function PlaygroundAgentBuilder({
  config,
  csrf,
  credential,
  team,
  aliases,
  servers,
  onBusy,
  onSaved,
  onChat,
  onCompliance,
}: {
  config: Config;
  csrf: string;
  credential: string;
  team: string;
  aliases: string[];
  servers: PlaygroundTarget[];
  onBusy: (busy: boolean) => void;
  onSaved: () => void;
  onChat: (model: Model, tools: ToolSpec[]) => void;
  onCompliance?: (alias: string) => void;
}) {
  const choices = aliases.filter((alias) => eligibleBase(config, alias));
  const [name, setName] = useState("");
  const [system, setSystem] = useState("");
  const [base, setBase] = useState("");
  const [selectedServers, setSelectedServers] = useState<string[]>([]);
  const [saved, setSaved] = useState<Saved>();
  const [created, setCreated] = useState<Model[]>([]);
  const savedModels = [
    ...config.models,
    ...created.filter(
      (model) => !config.models.some(({ id }) => id === model.id),
    ),
  ].filter(
    ({ id, system_prompt: binding }) =>
      id.startsWith("agent-") &&
      binding?.prompt_id === id &&
      binding.owner_team === team &&
      aliases.includes(id),
  );

  const [secret, setSecret] = useState("");
  const [keyPendingReview, setKeyPendingReview] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const draft = useRef<BuilderDraft>();
  const active = useRef<AbortController>();
  useEffect(
    () => () => {
      active.current?.abort();
      active.current = undefined;
    },
    [],
  );
  const choice = choices.includes(base) ? base : (choices[0] ?? "");
  const prerequisites =
    config.features.prompt_registry &&
    config.features.prompt_management &&
    config.features.admin_model_editor &&
    config.features.system_prompt;

  async function run(action: (signal: AbortSignal) => Promise<void>) {
    if (active.current) return;
    const controller = new AbortController();
    active.current = controller;
    setBusy(true);
    onBusy(true);
    setError("");
    try {
      await action(controller.signal);
    } catch (failure) {
      if (!controller.signal.aborted)
        setError(
          failure instanceof Error ? failure.message : "The operation failed.",
        );
    } finally {
      if (active.current === controller) {
        active.current = undefined;
        setBusy(false);
        onBusy(false);
      }
    }
  }

  function save() {
    const messages: SessionMessage[] = [
      { role: "system", content: system.trim() },
    ];
    if (placeholderIn(messages)) {
      setError("Use a static system prompt without template variables.");
      return;
    }
    const slug = name
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, "-")
      .replace(/^-|-$/g, "")
      .slice(0, 35);
    const current: BuilderDraft = draft.current ?? {
      id: `agent-${slug || "chat"}-${crypto.randomUUID().slice(0, 8)}`,
      name: name.trim(),
      prompt: messages[0].content,
      base: choice,
      servers: selectedServers,
    };
    draft.current = current;
    void run(async (signal) => {
      const latest = await getConfig(signal);
      if (!agentBuilderAvailable(latest) || !latest.features.system_prompt)
        throw new Error(
          "Agent builder is unavailable. Check the current console permissions and flags.",
        );
      const source = eligibleBase(latest, current.base);
      if (!source)
        throw new Error("The selected model alias is no longer available.");
      const promptPath = `/prompts/${current.id}`;
      const scope = `?team=${encodeURIComponent(team)}`;
      const existing = latest.models.find(({ id }) => id === current.id);
      if (existing) {
        if (
          existing.system_prompt?.prompt_id !== current.id ||
          existing.system_prompt.owner_team !== team
        )
          throw new Error(
            "This agent alias already exists with a different binding.",
          );
        signal.throwIfAborted();
        setCreated((models) => [
          ...models.filter(({ id }) => id !== existing.id),
          existing,
        ]);
        setSaved({ alias: current.id, model: existing });
        onSaved();
        return;
      }
      if (!current.revision) {
        try {
          current.revision = await api<{
            version: number;
            current_revision: number;
          }>(
            promptPath + scope,
            {
              method: "PUT",
              headers: writeHeaders(),
              signal,
              body: JSON.stringify(
                newPromptBody(current.id, team, current.name, [
                  { role: "system", content: current.prompt },
                ]),
              ),
            },
            csrf,
          );
        } catch (error) {
          if ((error as { status?: number }).status !== 409) throw error;
          const detail = await api<{
            entry: { version: number; current_revision: number };
            prompt: { name: string; messages: SessionMessage[] };
            published_revision?: number;
          }>(promptPath + scope, { signal });
          if (
            detail.prompt.name !== current.name ||
            detail.prompt.messages.length !== 1 ||
            detail.prompt.messages[0].role !== "system" ||
            detail.prompt.messages[0].content !== current.prompt
          )
            throw error;
          current.revision = detail.entry;
          current.published =
            detail.published_revision === detail.entry.current_revision;
        }
      }
      if (!current.published) {
        const revision = current.revision.current_revision;
        try {
          await api(
            promptPath + "/publish" + scope,
            {
              method: "POST",
              headers: writeHeaders(),
              signal,
              body: JSON.stringify({
                version: current.revision.version,
                expected_base_fingerprint: "",
                revision,
              }),
            },
            csrf,
          );
        } catch (error) {
          if ((error as { status?: number }).status !== 409) throw error;
          const state = await api<{ published_revision?: number }>(
            promptPath + scope,
            { signal },
          );
          if (state.published_revision !== revision) throw error;
        }
        current.published = true;
      }
      const model: Model = {
        ...source,
        id: current.id,
        capabilities: ["chat"],
        context_window_fallback: undefined,
        content_policy_fallback: undefined,
        hub: undefined,
        system_prompt: {
          prompt_id: current.id,
          owner_team: team,
          revision: current.revision.current_revision,
          ...(current.servers.length
            ? { playground_mcp_servers: current.servers }
            : {}),
        },
      };
      await api(
        `/models/${current.id}`,
        {
          method: "PUT",
          headers: writeHeaders(),
          signal,
          body: JSON.stringify(modelSaveBody(model, latest.version)),
        },
        csrf,
      );
      signal.throwIfAborted();
      setCreated((models) => [...models, model]);
      setSaved({ alias: current.id, model });
      onSaved();
    });
  }

  function connect() {
    if (!saved) return;
    void run(async (signal) => {
      try {
        const result = await api<{ secret: string }>(
          "/keys",
          {
            method: "POST",
            headers: writeHeaders(),
            signal,
            body: JSON.stringify({
              alias: `Agent ${saved.alias}`,
              principal: config.admin_user_id || "agent-client",
              kind: "virtual",
              team,
              allowed_models: [saved.alias],
              scopes: ["route:chat"],
            }),
          },
          csrf,
        );
        signal.throwIfAborted();
        setSecret(result.secret);
      } catch (error) {
        const status = (error as { status?: number }).status;
        if (!signal.aborted && (!status || status >= 500)) {
          setKeyPendingReview(true);
          throw new Error(
            "The key may already exist. Check Virtual keys before creating another.",
          );
        }
        throw error;
      }
    });
  }

  function testInChat() {
    if (!saved) return;
    void run(async (signal) => {
      const tools: ToolSpec[] = [];
      const used = new Set<string>();
      for (const server of (
        saved.model.system_prompt?.playground_mcp_servers ?? []
      ).filter((id) => servers.some((entry) => entry.id === id))) {
        const loaded = await mcpOperation({
          serverID: server,
          key: credential,
          signal,
        });
        for (const tool of loaded.tools ?? []) {
          if (tools.length >= toolLimits.tools) break;
          const name = mcpToolName(server, tool.name, used);
          used.add(name);
          tools.push({
            name,
            description: (tool.description ?? "").slice(
              0,
              toolLimits.description,
            ),
            parameters: tool.inputSchema,
            origin: { kind: "mcp", server, tool: tool.name },
          });
        }
      }
      signal.throwIfAborted();
      onChat(saved.model, tools);
    });
  }

  const callable = saved && aliases.includes(saved.alias);
  const serverPicker = servers.length > 0 && (
    <More summary="MCP tools (optional)">
      <fieldset disabled={busy || !!draft.current}>
        {servers.map((server) => (
          <label key={server.id}>
            <input
              type="checkbox"
              checked={selectedServers.includes(server.id)}
              disabled={
                !selectedServers.includes(server.id) &&
                selectedServers.length >= 8
              }
              onChange={(event) =>
                setSelectedServers((selected) =>
                  event.target.checked
                    ? [...selected, server.id]
                    : selected.filter((id) => id !== server.id),
                )
              }
            />
            {server.name}
          </label>
        ))}
      </fieldset>
    </More>
  );
  return (
    <section className="panel playground-controls" aria-label="Agent builder">
      {!prerequisites && (
        <p>
          Enable Prompt registry, Prompt management, Model editor and System
          prompt in <a href="#/configuration">Settings &amp; sources</a>.
        </p>
      )}
      {!team && <p>Select an active team to own the agent.</p>}
      {!choices.length && team && (
        <p>
          Add a callable Chat model with concrete targets in{" "}
          <a href="#/models">Model catalog</a>.
        </p>
      )}
      {!saved && !!savedModels.length && (
        <label>
          Saved agents
          <select
            value=""
            disabled={busy}
            onChange={(event) => {
              const model = savedModels.find(
                ({ id }) => id === event.target.value,
              );
              if (model) setSaved({ alias: model.id, model });
            }}
          >
            <option value="">Open a saved agent</option>
            {savedModels.map(({ id }) => (
              <option key={id}>{id}</option>
            ))}
          </select>
        </label>
      )}
      {!saved && (
        <form
          onSubmit={(event) => {
            event.preventDefault();
            if (
              !saved &&
              prerequisites &&
              team &&
              choice &&
              name.trim() &&
              system.trim()
            )
              save();
          }}
        >
          <fieldset
            className="playground-media-form"
            disabled={busy || !!saved || !prerequisites || !team}
          >
            <label>
              Agent name
              <input
                required
                maxLength={100}
                value={name}
                disabled={!!draft.current}
                onChange={(event) => setName(event.target.value)}
              />
            </label>
            <label>
              System prompt
              <textarea
                required
                rows={4}
                maxLength={8000}
                value={system}
                disabled={!!draft.current}
                onChange={(event) => setSystem(event.target.value)}
              />
            </label>
            <label>
              Base model alias
              <select
                required
                value={choice}
                disabled={!!draft.current}
                onChange={(event) => setBase(event.target.value)}
              >
                {!choices.length && (
                  <option value="">No eligible Chat alias</option>
                )}
                {choices.map((alias) => (
                  <option key={alias}>{alias}</option>
                ))}
              </select>
            </label>
            {serverPicker}
            <button
              className="identity-button primary"
              type="submit"
              disabled={!choice || !name.trim() || !system.trim()}
            >
              {draft.current ? "Resume save" : "Save agent"}
            </button>
          </fieldset>
        </form>
      )}
      {saved && (
        <>
          <p role="status">
            Agent alias <code>{saved.alias}</code> is bound to its published
            prompt.
          </p>
          {!callable && (
            <p>
              Allow this alias in the selected team’s policy to test or connect
              it.
            </p>
          )}
          <div className="playground-media-actions">
            <button
              type="button"
              className="identity-button"
              disabled={busy}
              onClick={() => {
                draft.current = undefined;
                setSaved(undefined);
                setSecret("");
                setKeyPendingReview(false);
                setName("");
                setSystem("");
                setBase("");
                setSelectedServers([]);
                setError("");
              }}
            >
              Build another agent
            </button>
            <button
              type="button"
              className="identity-button"
              disabled={busy || !credential || !callable}
              onClick={testInChat}
            >
              Test in Chat
            </button>
            {onCompliance && (
              <button
                type="button"
                className="identity-button"
                disabled={busy || !callable}
                onClick={() => onCompliance(saved.alias)}
              >
                Batch test in Compliance
              </button>
            )}
            {config.features.identity_management &&
              can(config, "keys:manage") && (
                <button
                  type="button"
                  className="identity-button"
                  disabled={busy || !callable || !!secret || keyPendingReview}
                  onClick={connect}
                >
                  Connect · Create key
                </button>
              )}
          </div>
          {secret && (
            <>
              <p>
                Copy this key now. Set <code>GATEWAY_KEY</code> to use the
                example.
              </p>
              <input
                aria-label="New agent inference key"
                value={secret}
                readOnly
                autoComplete="off"
              />
              <PlaygroundCode
                curl={directCurl("/v1/chat/completions", {
                  model: saved.alias,
                  messages: [{ role: "user", content: "Hello" }],
                })}
              />
            </>
          )}
        </>
      )}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
    </section>
  );
}
