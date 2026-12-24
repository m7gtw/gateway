import { EstimatedCost } from "./PlaygroundCostLabel";
import { Check, Copy } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { can, number, type Config, type ManagedKey } from "./api";
import { featureAvailable } from "./featureAccess";
import { formatUSD, smallUSD } from "./format";
import { Help } from "./Help";
import { Modal } from "./Modal";
import { sessionPlaygroundAvailable } from "./Playground";
import { PlaygroundTeamSetup } from "./PlaygroundTeamSetup";
import { shellQuoted } from "./PlaygroundCode";
import { sessionCredential } from "./playgroundAuth";
import { pythonLiteral } from "./playgroundParameters";
import {
  readPlaygroundCatalog,
  supportsPlaygroundParameter,
  type PlaygroundCatalog,
  type PlaygroundModelOption,
} from "./playgroundCatalog";
import {
  PlaygroundError,
  playgroundLimits,
  sendPlaygroundChat,
} from "./playgroundClient";
import { resolvePlaygroundCost, type PlaygroundCost } from "./playgroundCost";

const prompt = "Reply with a short hello.";
const messages = [{ role: "user" as const, content: prompt }];
const path = "/v1/chat/completions";
const placeholder = "YOUR_GATEWAY_KEY";

function chatOption(option: PlaygroundModelOption) {
  return (
    option.capabilities.includes("chat") &&
    !option.alias.endsWith("/*") &&
    !!option.model &&
    option.model !== "*"
  );
}
function allowsChat(key: Config["keys"][number], alias: string) {
  return (
    key.scopes?.some((scope) =>
      ["*", "route:*", "route:chat"].includes(scope),
    ) &&
    key.allowed_models?.some(
      (model) =>
        model === "*" ||
        model === alias ||
        (model.endsWith("/*") &&
          alias.startsWith(model.slice(0, -1)) &&
          alias.length > model.length - 1 &&
          !alias.includes("..")),
    )
  );
}

function TryItCode({ alias }: { alias: string }) {
  const [language, setLanguage] = useState<"curl" | "python">("curl");
  const [copiedCode, setCopiedCode] = useState("");
  const [copyFailed, setCopyFailed] = useState(false);
  const url = window.location.origin + path;
  // The basic call only: the model and the message.
  const payload = { model: alias, messages };
  const code =
    language === "curl"
      ? [
          `curl '${shellQuoted(url)}'`,
          `  -H 'Authorization: Bearer ${placeholder}'`,
          "  -H 'Content-Type: application/json'",
          `  -d '${shellQuoted(JSON.stringify(payload, null, 2))}'`,
        ].join(" \\\n")
      : [
          "import json",
          "from urllib.request import Request, urlopen",
          "",
          `body = ${pythonLiteral(payload)}`,
          "request = Request(",
          `    ${JSON.stringify(url)},`,
          "    data=json.dumps(body).encode(),",
          "    headers={",
          `        "Authorization": "Bearer ${placeholder}",`,
          '        "Content-Type": "application/json",',
          "    },",
          ")",
          "with urlopen(request) as response:",
          "    print(response.read().decode())",
        ].join("\n");

  return (
    <div className="home-try-code">
      <div className="home-try-code-head">
        <div
          className="home-periods"
          role="group"
          aria-label="Snippet language"
        >
          {(["curl", "python"] as const).map((id) => (
            <button
              key={id}
              type="button"
              aria-pressed={language === id}
              onClick={() => {
                setLanguage(id);
                setCopyFailed(false);
              }}
            >
              {id === "curl" ? "curl" : "Python"}
            </button>
          ))}
        </div>
        <button
          className="identity-button copy-icon-button"
          aria-label={
            copiedCode === code && !copyFailed ? "Copied" : "Copy code"
          }
          title={copiedCode === code && !copyFailed ? "Copied" : "Copy code"}
          type="button"
          onClick={async () => {
            try {
              await navigator.clipboard.writeText(code);
              setCopiedCode(code);
              setCopyFailed(false);
            } catch {
              setCopyFailed(true);
            }
          }}
        >
          {copiedCode === code && !copyFailed ? (
            <Check size={14} aria-hidden="true" />
          ) : (
            <Copy size={14} aria-hidden="true" />
          )}
        </button>
      </div>
      <pre>
        <code>{code}</code>
      </pre>
      {copyFailed && <span role="status">Select the snippet to copy it.</span>}
    </div>
  );
}

type Reply = {
  answer: string;
  latency: number;
  cost: PlaygroundCost;
  model?: string;
  inputTokens?: number;
  outputTokens?: number;
  requestID?: string;
};

export function HomeTryIt({
  config,
  csrf,
  keyInventory,
}: {
  config: Config;
  csrf: string;
  // undefined is loading. null means the reader has no confirmed key inventory.
  keyInventory: ManagedKey[] | null | undefined;
}) {
  const [requestedTeam, setTeam] = useState("");
  const [aliasChoice, setAlias] = useState("");
  const [load, setLoad] = useState<{
    requestedTeam: string;
    catalog?: PlaygroundCatalog;
    unavailable?: boolean;
    failed?: boolean;
  }>();
  const [busy, setBusy] = useState(false);
  const [codeOpen, setCodeOpen] = useState(false);
  const [reply, setReply] = useState<Reply>();
  const [error, setError] = useState("");
  const request = useRef<AbortController | null>(null);
  useEffect(() => () => request.current?.abort(), []);

  const sessionOn = Boolean(csrf) && sessionPlaygroundAvailable(config);
  const chatOn = !!config.features[config.inference_capability_flags?.chat];
  // The scoped config may omit providers altogether. The session catalog
  // still projects the providers and aliases the selected team can use.
  const seesProviders =
    can(config, "providers:read") &&
    !["team_admin", "team_viewer", "user"].includes(config.admin_role);
  const configured = useMemo(
    () =>
      new Set(
        (config.providers ?? [])
          .filter(
            (provider) =>
              provider.auth_type !== "client_subscription" &&
              provider.credential_configured === true,
          )
          .map((provider) => provider.id),
      ),
    [config.providers],
  );
  const missingProvider = seesProviders && !config.providers?.length;
  const missingCredential =
    seesProviders && !missingProvider && configured.size === 0;

  useEffect(() => {
    if (!sessionOn || !chatOn) return;
    const abort = new AbortController();
    const query = new URLSearchParams();
    if (requestedTeam) query.set("team", requestedTeam);
    const read = (params: URLSearchParams) =>
      readPlaygroundCatalog(params, abort.signal, csrf);
    void read(query)
      .then(async (catalog) => {
        if (
          !abort.signal.aborted &&
          !missingProvider &&
          !missingCredential &&
          !catalog.policyRequired &&
          catalog.team &&
          !catalog.models.some(
            (model) =>
              chatOption(model) &&
              (!seesProviders || configured.has(model.provider)),
          )
        ) {
          const wildcardProviders = new Set(
            catalog.models
              .filter(
                (model) =>
                  model.alias.endsWith("/*") &&
                  model.capabilities.includes("chat") &&
                  (!seesProviders || configured.has(model.provider)),
              )
              .map((model) => model.provider),
          );
          // Discover concrete names only when there is no ready fixed alias.
          for (const provider of wildcardProviders) {
            abort.signal.throwIfAborted();
            const expanded = await read(
              new URLSearchParams({
                team: catalog.team,
                discover_provider: provider,
              }),
            );
            if (
              expanded.models.some(
                (model) => model.provider === provider && chatOption(model),
              )
            ) {
              catalog = expanded;
              break;
            }
          }
        }
        if (!abort.signal.aborted) setLoad({ requestedTeam, catalog });
      })
      .catch((err: { status?: number }) => {
        if (abort.signal.aborted) return;
        const unavailable = err.status === 403 || err.status === 404;
        setLoad({ requestedTeam, unavailable, failed: !unavailable });
      });
    return () => abort.abort();
  }, [
    sessionOn,
    csrf,
    chatOn,
    missingProvider,
    missingCredential,
    requestedTeam,
    seesProviders,
    configured,
  ]);

  const current = load?.requestedTeam === requestedTeam ? load : undefined;
  const catalog = current?.catalog;
  const team = catalog?.team ?? "";
  const session = sessionOn && !current?.unavailable;
  const keys = (keyInventory ?? config.keys ?? []).filter(
    (key) =>
      (!("revoked_at" in key) || !key.revoked_at) &&
      (!("disabled_at" in key) || !key.disabled_at) &&
      (!key.expires_at || Date.parse(key.expires_at) > Date.now()) &&
      (!team || key.team === team),
  );

  let inventory = catalog?.models ?? [];
  if (!session) {
    inventory = (config.models ?? []).flatMap((entry) => {
      const target = entry.targets?.[0];
      if (entry.disabled || !target) return [];
      return [
        {
          alias: entry.id,
          provider: target.provider,
          model: target.model,
          protocol: "",
          capabilities: entry.capabilities?.length
            ? entry.capabilities
            : ["chat"],
          drop: config.features.request_parameter_policy
            ? [
                ...(target.drop_parameters ?? []),
                ...Object.keys(target.request_overrides ?? {}),
              ]
            : undefined,
        },
      ];
    });
  }
  const chat = inventory.filter(chatOption);
  const ready = chat.filter(
    (option) =>
      !seesProviders ||
      configured.has(option.provider) ||
      config.models
        ?.find((model) => model.id === option.alias)
        ?.targets?.some((target) => configured.has(target.provider)),
  );
  const options =
    session || !keyInventory || !keys.length
      ? ready
      : ready.filter((option) =>
          keys.some((key) => allowsChat(key, option.alias)),
        );
  const selected =
    options.find((option) => option.alias === aliasChoice) ?? options[0];
  const maxTokens =
    selected &&
    !supportsPlaygroundParameter(
      selected,
      "max_tokens",
      "max_completion_tokens",
    )
      ? undefined
      : 32;
  const canCreateKey =
    config.features.identity_management &&
    config.can_manage_keys &&
    (!config.custom_role_id || can(config, "keys:create"));
  const docs = "https://m7gtw.com/docs/features/";
  const modelsLink = can(config, "models:read")
    ? "#/models"
    : docs + "model-aliases/";
  const keyLink = canCreateKey
    ? "#/keys?new=1"
    : can(config, "keys:read") && config.features.identity_management
      ? "#/keys"
      : docs + "access-control/#virtual-keys";
  // If the role cannot see the model inventory, the example still works
  // once a reader supplies an alias from their own key's scope.
  const aliasUnknown = !session && !seesProviders && !chat.length;

  let next: { href: string; label: string } | undefined;
  if (missingProvider) {
    next = { href: "#/providers", label: "Add a provider" };
  } else if (missingCredential || (chat.length && !ready.length)) {
    next = { href: "#/providers", label: "Configure a provider credential" };
  } else if (!chatOn) {
    next = {
      href: can(config, "features:read")
        ? "#/configuration"
        : docs + "model-aliases/",
      label: "Enable chat completions",
    };
  } else if (
    !chat.length &&
    !aliasUnknown &&
    !current?.failed &&
    (!session || catalog)
  ) {
    next = { href: modelsLink, label: "Set up a callable chat alias" };
  }
  if (
    !next &&
    keyInventory &&
    !current?.failed &&
    (!session || catalog) &&
    (!keys.length || (!session && ready.length > 0 && !selected))
  ) {
    next = {
      href: keyLink,
      label: canCreateKey ? "Create a virtual key" : "Get a virtual key",
    };
  }

  function clearRequest() {
    request.current?.abort();
    request.current = null;
    setBusy(false);
    setReply(undefined);
    setError("");
  }

  async function send() {
    if (!session || !team || !selected || next || request.current) return;
    const abort = new AbortController();
    request.current = abort;
    setBusy(true);
    setReply(undefined);
    setError("");
    const startedAt = Date.now();
    const start = performance.now();
    const timer = window.setTimeout(() => {
      if (request.current !== abort) return;
      setError("The test request timed out.");
      abort.abort();
    }, playgroundLimits.timeoutMS);
    try {
      const result = await sendPlaygroundChat({
        key: sessionCredential(team, csrf),
        model: selected.alias,
        messages,
        maxTokens,
        requestID: `playground-${crypto.randomUUID()}`,
        signal: abort.signal,
      });
      window.clearTimeout(timer);
      if (abort.signal.aborted) return;
      const latency = Math.round(performance.now() - start);
      const facts = {
        answer: result.content,
        latency,
        model: result.model,
        inputTokens: result.inputTokens,
        outputTokens: result.outputTokens,
        requestID: result.requestID,
      };
      setReply({ ...facts, cost: { state: "pending" } });
      const cost = await resolvePlaygroundCost({
        features: config.features,
        canReadValuation: can(config, "analytics:read"),
        canReadRequests: can(config, "logs:read"),
        requestID: result.requestID,
        operation: "chat",
        model:
          config.models?.find((model) => model.id === selected.alias)
            ?.alias_of ?? selected.alias,
        startedAt,
        streamed: false,
        header: result.costHeader,
        costState: result.costState,
        signal: abort.signal,
      }).catch((): PlaygroundCost => ({
        state: "unknown",
        reason: "Cost lookup failed",
      }));
      if (!abort.signal.aborted) setReply({ ...facts, cost });
    } catch (failure) {
      if (!abort.signal.aborted) {
        setError(
          failure instanceof PlaygroundError
            ? failure.message
            : "The test request could not be completed.",
        );
      }
    } finally {
      window.clearTimeout(timer);
      if (request.current === abort) {
        request.current = null;
        setBusy(false);
      }
    }
  }

  const loading = !next && session && !current;
  const amount = reply?.cost.state === "known" ? reply.cost.amountUSD : null;
  // Keep team selection available when the current team has a setup step.
  const teams = catalog?.teams ?? load?.catalog?.teams ?? [];

  return (
    <section className="panel home-try" aria-label="Test request">
      <div className="heading-with-help">
        <h3>Test request</h3>
        <Help label="About Test request">
          Checks that a model answers through the gateway: Send makes one short
          chat request as you, for the chosen team, and shows the reply, its
          latency and available cost. Code gives the same call in curl or Python
          for your application: replace YOUR_GATEWAY_KEY with a virtual key
          allowed to call the alias.
        </Help>
      </div>
      {session && teams.length > 1 && (
        <label className="home-try-team">
          <span>Team</span>
          <select
            aria-label="Team"
            value={team || requestedTeam}
            onChange={(event) => {
              clearRequest();
              setAlias("");
              setTeam(event.target.value);
            }}
          >
            {teams.map((item) => (
              <option key={item.id} value={item.id}>
                {item.name}
              </option>
            ))}
          </select>
        </label>
      )}
      {session &&
      catalog &&
      (catalog.policyRequired || !catalog.teams.length) ? (
        <PlaygroundTeamSetup catalog={catalog} config={config} />
      ) : next ? (
        <a className="home-link" href={next.href}>
          {next.label}
        </a>
      ) : loading || keyInventory === undefined ? (
        <span role="status" className="home-muted">
          Checking setup…
        </span>
      ) : current?.failed ? (
        <span role="status" className="home-muted">
          Model access could not be checked.
        </span>
      ) : (
        (selected || aliasUnknown) && (
          <div className={selected ? "home-try-grid" : undefined}>
            {selected && (
              <div className="home-try-run">
                <div className="home-try-controls">
                  <label>
                    <span>Chat alias</span>
                    <select
                      aria-label="Chat alias"
                      value={selected.alias}
                      title={selected.model}
                      onChange={(event) => {
                        clearRequest();
                        setAlias(event.target.value);
                      }}
                    >
                      {options.map((option) => (
                        <option
                          key={option.alias}
                          value={option.alias}
                          title={option.model}
                        >
                          {option.alias === option.model
                            ? option.alias
                            : `${option.alias} · ${option.model}`}
                        </option>
                      ))}
                    </select>
                  </label>
                  {session && (
                    <button
                      className="identity-button primary"
                      type="button"
                      onClick={send}
                      disabled={busy}
                    >
                      {busy && !reply ? "Sending…" : "Send"}
                    </button>
                  )}
                </div>
                {session && (
                  <div aria-live="polite">
                    {reply && (
                      <>
                        <p className="home-try-answer">{reply.answer}</p>
                        <div className="home-try-measures">
                          {reply.model && (
                            <span
                              className="home-try-model"
                              title="The model that answered"
                            >
                              {reply.model}
                            </span>
                          )}
                          <span>Latency {number(reply.latency)} ms</span>
                          {reply.inputTokens !== undefined && (
                            <span>
                              Tokens {number(reply.inputTokens)} in ·{" "}
                              {number(reply.outputTokens ?? 0)} out
                            </span>
                          )}
                          <span
                            title={
                              amount !== null
                                ? formatUSD(amount)
                                : reply.cost.state === "unknown"
                                  ? reply.cost.reason
                                  : undefined
                            }
                          >
                            Cost{" "}
                            {amount !== null
                              ? smallUSD(Number(amount))
                              : reply.cost.state === "pending"
                                ? "checking…"
                                : "unavailable"}
                          </span>
                          {reply.cost.state === "known" &&
                            reply.cost.estimated && (
                              <EstimatedCost basis={reply.cost.basis} />
                            )}
                          {reply.requestID &&
                            can(config, "logs:read") &&
                            // The same gate as the #/logs/request/<id> permalink.
                            [
                              "request_journey",
                              "request_logs",
                              "usage_analytics",
                            ].every((id) => featureAvailable(config, id)) && (
                              <a
                                className="home-link"
                                href={`#/logs/request/${encodeURIComponent(reply.requestID)}`}
                              >
                                Open in logs
                              </a>
                            )}
                        </div>
                      </>
                    )}
                    {error && <p role="alert">{error}</p>}
                  </div>
                )}
              </div>
            )}
            <button
              type="button"
              className="identity-button home-try-code-toggle"
              aria-haspopup="dialog"
              onClick={() => setCodeOpen(true)}
            >
              Code
            </button>
            {codeOpen && (
              <Modal title="Request code" onClose={() => setCodeOpen(false)}>
                <TryItCode alias={selected?.alias ?? "YOUR_CHAT_ALIAS"} />
              </Modal>
            )}
          </div>
        )
      )}
    </section>
  );
}
