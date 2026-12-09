import { useEffect, useId, useRef, useState } from "react";
import { Check, Copy, X } from "lucide-react";
import { api, can, type Config, type ManagedKey, type Page } from "./api";
import { TeamInventoryPicker, inventoryAccessKey } from "./identityInventory";
import {
  antigravityStart,
  clientScopes,
  codexModel,
  plainHTTPElsewhere,
  clientSystems,
  codingClients,
  setupCommand,
  type ClientSystem,
  type CodingClient,
} from "./clientConnect";
import "./ClientConnectDialog.css";

// What GET /client-connect answers (api/openapi.yaml, clientConnect).
type LastRequest = { at: string; model: string; status: number };
type ConnectView = {
  subscription_passthrough: boolean;
  gateway_version?: string;
  clients: Record<string, { route_enabled: boolean; connection: boolean }>;
  team?: { id: string; aliases: Record<string, string[]> };
  key?: {
    id: string;
    status: string;
    requests: "available" | "unavailable";
    latest?: LastRequest;
    clients: Record<
      string,
      { aliases: string[]; route: boolean; last?: LastRequest }
    >;
  };
};

// The route flag each client's requests need, named in what is missing.
const routeFlags: Record<CodingClient, string> = {
  claude_code: "anthropic_messages",
  codex: "openai_responses",
  antigravity: "google_code_assist",
};

// How often the dialog asks whether the first request arrived, and for how
// long: setting up a client takes minutes, not hours.
const pollMillis = 4000;
const pollLimitMillis = 20 * 60 * 1000;

export type ConnectKey = { key: ManagedKey; secret: string };

export function ClientConnectDialog({
  config,
  csrf,
  created,
  teams,
  paginated,
  teamsLoaded,
  issuableTeams,
  canCreate,
  onCreated,
  onNavigate,
  onClose,
}: {
  config: Config;
  csrf: string;
  // A key whose secret the page holds right now (shown once).
  created: ConnectKey | null;
  // Teams this session may issue keys in, when the page holds the list.
  teams: { id: string; name: string }[];
  // With the paginated inventory, teams are found with the team picker.
  paginated: boolean;
  // Whether the page read its team list (an empty list means no team only
  // then).
  teamsLoaded: boolean;
  issuableTeams?: string[];
  canCreate: boolean;
  onCreated: (created: ConnectKey) => void;
  onNavigate: (page: Page) => void;
  onClose: () => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const id = useId();
  const [client, setClient] = useState<CodingClient>("claude_code");
  const [system, setSystem] = useState<ClientSystem>(() =>
    typeof navigator !== "undefined" && /Windows/i.test(navigator.userAgent)
      ? "windows"
      : "posix",
  );
  const [view, setView] = useState<ConnectView | null>(null);
  const [error, setError] = useState("");
  // The key the command uses: the page's new key, or one made here.
  const [own, setOwn] = useState<ConnectKey | null>(null);
  const current = own || created;
  const [keyView, setKeyView] = useState<ConnectView["key"] | null>(null);
  const [team, setTeam] = useState(teams.length === 1 ? teams[0].id : "");
  useEffect(() => {
    if (!team && teams.length === 1) setTeam(teams[0].id);
  }, [teams]);
  const [teamAliases, setTeamAliases] = useState<Record<
    string,
    string[]
  > | null>(null);
  const [busy, setBusy] = useState(false);
  const [pollError, setPollError] = useState("");
  const [copied, setCopied] = useState(false);
  const [copyFailed, setCopyFailed] = useState(false);
  const commandRef = useRef<HTMLPreElement>(null);
  const info = codingClients.find((c) => c.id === client)!;

  useEffect(() => {
    const element = dialog.current;
    if (element && !element.open) element.showModal();
  }, []);
  useEffect(() => {
    let live = true;
    api<ConnectView>("/client-connect")
      .then((v) => live && setView(v))
      .catch((e: Error) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, []);
  useEffect(() => {
    setTeamAliases(null);
    if (!team) return;
    let live = true;
    api<ConnectView>(`/client-connect?team_id=${encodeURIComponent(team)}`)
      .then((v) => live && setTeamAliases(v.team?.aliases || {}))
      .catch((e: Error) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [team]);
  // The key's fit for the client and its first request: asked again until
  // a request through the plan arrives, while the dialog is open.
  const keyID = current?.key.id || "";
  useEffect(() => {
    setKeyView(null);
    if (!keyID) return;
    let live = true,
      timer = 0;
    const started = Date.now();
    const again = () => {
      if (live && Date.now() - started < pollLimitMillis)
        timer = window.setTimeout(read, pollMillis);
    };
    const read = () =>
      api<ConnectView>(`/client-connect?key_id=${encodeURIComponent(keyID)}`)
        .then((v) => {
          if (!live || !v.key) return;
          setKeyView(v.key);
          setPollError("");
          const fit = v.key.clients[client];
          const last = fit?.last;
          // Nothing more to learn: connected, no request log to read, or a
          // key that cannot serve this client (no command is shown).
          const done =
            (last && last.status < 400) ||
            v.key.requests !== "available" ||
            v.key.status !== "active" ||
            !fit?.route ||
            !fit.aliases.length;
          if (!done) again();
        })
        .catch((e: Error) => {
          // A passing failure (a restart, a dropped connection) is said
          // and the next read is tried as planned.
          if (!live) return;
          setPollError(e.message);
          again();
        });
    void read();
    return () => {
      live = false;
      window.clearTimeout(timer);
    };
  }, [keyID, client]);

  const admin = {
    flags: can(config, "features:manage"),
    providers: can(config, "providers:manage"),
    models: can(config, "models:manage"),
    teams: can(config, "teams:manage"),
  };
  const go = (page: Page) => {
    dialog.current?.close();
    onNavigate(page);
  };
  const missing: { text: string; fix?: { label: string; page: Page }[] }[] = [];
  if (view && !view.subscription_passthrough)
    missing.push({
      text: "Subscription passthrough is off on this gateway, so it cannot relay a plan sign-in.",
      fix: admin.flags
        ? [{ label: "Turn it on in feature flags", page: "configuration" }]
        : undefined,
    });
  if (view && !view.clients[client]?.route_enabled)
    missing.push({
      text: `The route ${info.label} calls is off (flag ${routeFlags[client]}).`,
      fix: admin.flags
        ? [{ label: "Turn it on in feature flags", page: "configuration" }]
        : undefined,
    });
  if (view && !view.clients[client]?.connection)
    missing.push({
      text: `No model here is served by a ${info.plan} plan: it needs a provider with authentication client_subscription and an alias on it.`,
      fix:
        admin.providers || admin.models
          ? [
              ...(admin.providers
                ? [{ label: "Add the provider", page: "providers" as Page }]
                : []),
              ...(admin.models
                ? [{ label: "Add the alias", page: "models" as Page }]
                : []),
            ]
          : undefined,
    });
  const ready = !!view && missing.length === 0;
  const fit = keyView?.clients[client];
  const keyFits =
    !!current &&
    !!keyView &&
    keyView.status === "active" &&
    !!fit?.route &&
    fit.aliases.length > 0;
  const command =
    keyFits && current
      ? setupCommand(client, system, {
          origin: window.location.origin,
          key: current.secret,
          model:
            client === "codex" ? codexModel(fit?.aliases ?? []) : undefined,
          version:
            client === "antigravity"
              ? view?.gateway_version || undefined
              : undefined,
        })
      : null;
  const createModels = teamAliases?.[client] || [];

  async function createKey() {
    if (!team || !createModels.length) return;
    setBusy(true);
    setError("");
    try {
      const day = new Date().toISOString().slice(0, 10);
      const result = await api<{ key: ManagedKey; secret: string }>(
        "/keys",
        {
          method: "POST",
          body: JSON.stringify({
            alias: `${info.label}, ${day}`,
            principal:
              config.admin_user_id && config.admin_user_id.length >= 2
                ? config.admin_user_id
                : "coding-client",
            kind: "virtual",
            team,
            allowed_models: createModels,
            scopes: clientScopes[client],
          }),
        },
        csrf,
      );
      const made = { key: result.key, secret: result.secret };
      setOwn(made);
      onCreated(made);
    } catch (e) {
      setError(
        `The key could not be created: ${(e as Error).message}. You can create it under Virtual keys and open this dialog again.`,
      );
    } finally {
      setBusy(false);
    }
  }

  async function copy() {
    if (!command) return;
    try {
      await navigator.clipboard.writeText(command);
      setCopied(true);
      setCopyFailed(false);
      window.setTimeout(() => setCopied(false), 2000);
    } catch {
      // No clipboard (a page served over plain HTTP): select the command.
      setCopyFailed(true);
      const range = document.createRange();
      if (commandRef.current) {
        range.selectNodeContents(commandRef.current);
        window.getSelection()?.removeAllRanges();
        window.getSelection()?.addRange(range);
      }
    }
  }

  const status = keyView ? statusOf(keyView, client, info.signIn) : null;
  return (
    <dialog
      ref={dialog}
      className="client-connect-dialog"
      aria-labelledby={id + "-title"}
      aria-describedby={id + "-intro"}
      onClose={onClose}
      onKeyDown={(event) => {
        if (event.key !== "Tab" || !dialog.current) return;
        const controls = [
          ...dialog.current.querySelectorAll<HTMLElement>(
            "button:not([disabled]), input:not([disabled]), select:not([disabled]), a[href], [tabindex]:not([tabindex='-1'])",
          ),
        ];
        if (!controls.length) return;
        const first = controls[0],
          final = controls[controls.length - 1];
        if (
          event.shiftKey
            ? document.activeElement === first
            : document.activeElement === final
        ) {
          event.preventDefault();
          (event.shiftKey ? final : first).focus();
        }
      }}
    >
      <div className="client-connect-head">
        <div>
          <h2 id={id + "-title"}>Connect a coding client</h2>
          <p id={id + "-intro"}>
            Use your own Claude, ChatGPT or Google Antigravity plan through this
            gateway. You sign in to the plan in the official client; the gateway
            never keeps that sign-in.
          </p>
        </div>
        <button
          type="button"
          className="client-connect-close"
          aria-label="Close"
          onClick={() => dialog.current?.close()}
        >
          <X size={18} aria-hidden="true" />
        </button>
      </div>
      <div className="client-connect-choices">
        <div
          role="group"
          aria-label="Client"
          className="client-connect-segment"
        >
          {codingClients.map((c) => (
            <button
              key={c.id}
              type="button"
              aria-pressed={client === c.id}
              onClick={() => setClient(c.id)}
            >
              {c.label}
            </button>
          ))}
        </div>
        <div
          role="group"
          aria-label="System"
          className="client-connect-segment"
        >
          {clientSystems.map((s) => (
            <button
              key={s.id}
              type="button"
              aria-pressed={system === s.id}
              onClick={() => setSystem(s.id)}
            >
              {s.label}
            </button>
          ))}
        </div>
      </div>
      {error && (
        <p className="client-connect-error" role="alert">
          {error}
        </p>
      )}
      {!view && !error && <p role="status">Checking this gateway…</p>}
      {missing.length > 0 && (
        <div className="client-connect-missing" role="status">
          <strong>Not ready yet for {info.label}</strong>
          <ul>
            {missing.map((m) => (
              <li key={m.text}>
                {m.text}{" "}
                {m.fix
                  ? m.fix.map((f) => (
                      <button
                        key={f.label}
                        type="button"
                        className="client-connect-link"
                        onClick={() => go(f.page)}
                      >
                        {f.label}
                      </button>
                    ))
                  : "Ask an administrator of this gateway to set it up."}
              </li>
            ))}
          </ul>
        </div>
      )}
      {client === "antigravity" && (
        <div className="client-connect-terms" role="note">
          <strong>Your Antigravity account is at stake</strong>
          <p>
            Google's Antigravity terms forbid modifying the client, using it as
            a general model proxy, and sharing, pooling or reselling a plan. The
            gateway leaves <code>agy</code> unmodified and relays only the calls{" "}
            <code>agy</code> makes itself; one plan stays one person's, and
            sharing it is neither allowed nor supported. <code>agy</code>{" "}
            reaches the gateway through <code>CLOUD_CODE_URL</code>, a variable
            Google does not document, which a future release may drop. Google
            may suspend the Antigravity access of an account it finds in breach
            of its terms; by connecting, you accept that risk.
          </p>
        </div>
      )}
      {ready && (
        <ol className="client-connect-steps">
          <li>
            <span>
              Sign in to your {info.plan} plan in {info.label}:{" "}
              {client === "claude_code" ? (
                <>
                  start <code>claude</code> and run <code>/login</code>.
                </>
              ) : client === "antigravity" ? (
                <>
                  start <code>agy</code> and sign in with your Google account.
                </>
              ) : (
                <>
                  run <code>codex login</code>.
                </>
              )}
            </span>
          </li>
          <li>
            {!current && (
              <KeyChoice
                label={info.label}
                canCreate={canCreate}
                teams={teams}
                paginated={paginated}
                teamsLoaded={teamsLoaded}
                issuableTeams={issuableTeams}
                accessKey={inventoryAccessKey(config)}
                team={team}
                onTeam={setTeam}
                models={teamAliases ? createModels : null}
                busy={busy}
                onCreate={createKey}
                onTeams={admin.teams ? () => go("teams") : undefined}
                reason="Your key's secret is shown only once, when it is created, so the command needs a new key."
              />
            )}
            {current && !keyView && <p role="status">Checking your key…</p>}
            {current && keyView && !keyFits && (
              <KeyChoice
                label={info.label}
                canCreate={canCreate}
                teams={teams}
                paginated={paginated}
                teamsLoaded={teamsLoaded}
                issuableTeams={issuableTeams}
                accessKey={inventoryAccessKey(config)}
                team={team}
                onTeam={setTeam}
                models={teamAliases ? createModels : null}
                busy={busy}
                onCreate={createKey}
                onTeams={admin.teams ? () => go("teams") : undefined}
                reason={
                  keyView.status !== "active"
                    ? `Key ${current.key.alias || current.key.id} is ${keyView.status}.`
                    : `Key ${current.key.alias || current.key.id} cannot call a model served by your ${info.plan} plan.`
                }
              />
            )}
            {keyFits && !command && (
              <p className="client-connect-error" role="alert">
                This console's address ({window.location.origin}) cannot be put
                in a command safely. Open the console at the gateway's own
                address (letters, digits, dots, dashes and underscores) and try
                again.
              </p>
            )}
            {command && (
              <>
                <div className="client-connect-run">
                  <span>
                    Run this once in{" "}
                    {system === "posix"
                      ? "a terminal (zsh or bash)"
                      : "PowerShell"}
                    .{" "}
                    {client === "antigravity"
                      ? "It saves this gateway's address and key"
                      : `It points ${info.label} at this gateway`}{" "}
                    with key{" "}
                    <code>{current?.key.alias || current?.key.id}</code>
                    {client === "antigravity"
                      ? ", and installs this gateway's own executable, which runs the local forwarder Antigravity is pointed at"
                      : " and keeps your other settings"}
                    ; running it again changes nothing.
                  </span>
                  <button
                    type="button"
                    className="identity-button primary client-connect-copy"
                    onClick={() => void copy()}
                  >
                    {copied ? (
                      <Check size={15} aria-hidden="true" />
                    ) : (
                      <Copy size={15} aria-hidden="true" />
                    )}{" "}
                    {copied ? "Copied" : "Copy command"}
                  </button>
                </div>
                <pre
                  ref={commandRef}
                  className="client-connect-command"
                  tabIndex={0}
                  aria-label={`Setup command for ${info.label}`}
                >
                  {command}
                </pre>
                {plainHTTPElsewhere(window.location.origin) && (
                  <p className="client-connect-error" role="alert">
                    This gateway is reached over plain HTTP: your key and your
                    plan's sign-in would cross the network unencrypted. Use the
                    gateway's HTTPS address if it has one.
                  </p>
                )}
                <p className="client-connect-note" aria-live="polite">
                  {copyFailed
                    ? "This page cannot write to the clipboard. The command is selected: copy it with your keyboard."
                    : "The command holds your key; your shell may keep it in its history."}
                </p>
              </>
            )}
          </li>
          <li>
            <span>
              {client === "claude_code" ? (
                <>
                  Start <code>claude</code> and send a message.{" "}
                  <code>/status</code> shows this gateway's address.
                </>
              ) : client === "antigravity" ? (
                <>
                  Start Antigravity through the gateway and send a message:{" "}
                  <code>{antigravityStart[system]}</code>. It starts{" "}
                  <code>agy</code> with your arguments (after <code>--</code>)
                  and stops the forwarder when <code>agy</code> exits.
                </>
              ) : system === "posix" ? (
                <>
                  Open a new terminal and start Codex through the gateway:{" "}
                  <code>codex --profile m7gtw</code>. If Codex keeps a shared
                  background server (remote control), restart it from that
                  terminal or add <code>--no-daemon</code>: it started without
                  your key. With two Codex installs, <code>type -a codex</code>{" "}
                  shows which one runs.
                </>
              ) : (
                <>
                  Start Codex through the gateway:{" "}
                  <code>codex --profile m7gtw</code>. If Codex keeps a shared
                  background server (remote control), restart it from a new
                  window or add <code>--no-daemon</code>: it started without
                  your key.
                </>
              )}
            </span>
          </li>
        </ol>
      )}
      {ready && client === "antigravity" && (
        <p className="client-connect-note">
          agy calls more than one model: the one that answers and, in an
          interactive session, a smaller one for background calls. Each needs an
          alias with the <code>code_assist</code> capability; a call to a model
          without one is refused with <code>403 model_forbidden</code> naming
          the model, in agy and in the request log. An administrator adds that
          alias; a key may call only the aliases that existed when it was
          created, so then create a new key here.
        </p>
      )}
      {ready && command && status && (
        <p
          className="client-connect-status"
          aria-live="polite"
          data-state={status.state}
        >
          <span aria-hidden="true" className="client-connect-dot" />
          {status.text}
        </p>
      )}
      {ready && pollError && (
        <p className="client-connect-note" role="status">
          The connection check failed ({pollError}); it tries again in a few
          seconds.
        </p>
      )}
      {ready && (
        <p className="client-connect-note">
          Using Orca? Run the same command on the machine where Orca's agents
          run; for Codex add <code>--profile m7gtw</code> in Orca's agent
          arguments. An Orca Codex chat is a Codex server that does not get
          those arguments: select the gateway's provider in{" "}
          <code>config.toml</code> for chats.
        </p>
      )}
    </dialog>
  );
}

// What the status line says: connected once a request of the key went
// through the client's plan; a refusal when the key's latest request was
// refused, through the plan or before it reached a provider; a request
// that did not use the plan; otherwise the wait.
function statusOf(
  key: NonNullable<ConnectView["key"]>,
  client: CodingClient,
  signIn: string,
): { state: string; text: string } {
  if (key.requests !== "available")
    return {
      state: "unknown",
      text: "This gateway's request log is not available to you, so it cannot confirm the connection here.",
    };
  const time = (at: string) =>
    new Date(at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  const last = key.clients[client]?.last;
  const latest = key.latest;
  if (last && last.status < 400)
    return {
      state: "connected",
      text: `Connected: last request at ${time(last.at)}, model ${last.model}.`,
    };
  const shown =
    latest && (!last || Date.parse(latest.at) >= Date.parse(last.at))
      ? latest
      : last;
  // Whether the request shown went through this client's plan, through
  // another client's plan, or reached no plan at all.
  const same = (r?: LastRequest) =>
    !!r && !!shown && r.at === shown.at && r.status === shown.status;
  const throughPlan = same(last);
  const other = codingClients.find(
    (c) => c.id !== client && same(key.clients[c.id]?.last),
  );
  if (shown && shown.status >= 400)
    return {
      state: "refused",
      text: `Your last request with this key, at ${time(shown.at)}${shown.model ? ` for ${shown.model}` : ""}, was refused with status ${shown.status}. ${throughPlan && (shown.status === 401 || shown.status === 403) ? `Check your plan sign-in (${signIn}) and run the command again.` : "The request log shows the reason."}`,
    };
  if (shown)
    return {
      state: "waiting",
      text: other
        ? `A request with this key arrived at ${time(shown.at)} through ${other.label}. Waiting for one from this client…`
        : `A request with this key arrived at ${time(shown.at)} for ${shown.model}, but not through your plan. Use a model your plan serves.`,
    };
  return { state: "waiting", text: "Waiting for your first request…" };
}

function KeyChoice({
  label,
  canCreate,
  teams,
  paginated,
  teamsLoaded,
  issuableTeams,
  accessKey,
  team,
  onTeam,
  models,
  busy,
  onCreate,
  onTeams,
  reason,
}: {
  label: string;
  canCreate: boolean;
  teams: { id: string; name: string }[];
  paginated: boolean;
  teamsLoaded: boolean;
  issuableTeams?: string[];
  accessKey: string;
  team: string;
  onTeam: (team: string) => void;
  models: string[] | null;
  busy: boolean;
  onCreate: () => void;
  // Opens the Teams screen, for a reader who may manage teams.
  onTeams?: () => void;
  reason: string;
}) {
  const id = useId();
  // A key belongs to a team: with none this session may issue keys in,
  // nothing here can create one, and the reader is told who fixes it.
  const noTeam = paginated
    ? !!issuableTeams && issuableTeams.length === 0
    : teamsLoaded && teams.length === 0;
  // Not read yet, or the read failed (the page says so): no claim is made.
  const notLoaded = !paginated && !teamsLoaded && teams.length === 0;
  if (!canCreate)
    return (
      <p>
        {reason} Your role cannot create keys: ask a team administrator to
        create one for {label} with this dialog.
      </p>
    );
  return (
    <div className="client-connect-key">
      <p>
        {reason} Create a key for {label}: it may call only the models your plan
        serves
        {models && models.length > 0 ? ` here: ${models.join(", ")}` : ""}.
      </p>
      {paginated ? (
        <TeamInventoryPicker
          accessKey={accessKey}
          allowedIDs={issuableTeams}
          selected={team ? [team] : []}
          onChange={(ids) => onTeam(ids[0] || "")}
          label="Team of the new key"
        />
      ) : teams.length > 1 ? (
        <label>
          Team
          <select value={team} onChange={(e) => onTeam(e.target.value)}>
            <option value="">Choose a team</option>
            {teams.map((t) => (
              <option key={t.id} value={t.id}>
                {t.name}
              </option>
            ))}
          </select>
        </label>
      ) : null}
      {noTeam && (
        <div className="client-connect-no-team">
          <p id={id + "-no-team"} role="status">
            You are in no team you can create keys in, and a key belongs to a
            team. An administrator creates a team, or adds you to one with a
            role that can create keys, on the Teams screen.
            {onTeams ? "" : " Ask an administrator of this gateway."}
          </p>
          {onTeams && (
            <button
              type="button"
              className="client-connect-link"
              onClick={onTeams}
            >
              Open Teams
            </button>
          )}
        </div>
      )}
      {notLoaded && (
        <p role="status">
          The teams you can create keys in are not loaded; reload the page if
          this stays.
        </p>
      )}
      {team && models && models.length === 0 && (
        <p role="status">
          This team's policy allows no model served by the plan. Ask an
          administrator to add the plan's model to the team's policy.
        </p>
      )}
      <button
        type="button"
        className="identity-button primary"
        disabled={busy || noTeam || !team || !models || models.length === 0}
        aria-describedby={noTeam ? id + "-no-team" : undefined}
        onClick={onCreate}
      >
        {busy ? "Creating…" : `Create a key for ${label}`}
      </button>
    </div>
  );
}
