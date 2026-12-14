import { configParameterCatalog } from "./parameterCatalog.ts";
import { entityEnum } from "./entityConstraints.ts";
import { matchingParameterCatalog } from "./parameterCatalog.ts";
import { IdentityDetailView } from "./IdentityDetail";
import {
  InventoryNotice,
  TeamInventoryPicker,
  inventoryAccessKey,
  useIdentityInventory,
  type InventoryItem,
} from "./identityInventory";
import { JWTBindingsPanel } from "./JWTBindingsPanel";
import { RowMenu } from "./RowMenu";
import { useEffect, useRef, useState } from "react";
import {
  Copy,
  KeyRound,
  Plus,
  ShieldCheck,
  SquareTerminal,
  Users,
  X,
} from "lucide-react";
import { ClientConnectDialog } from "./ClientConnectDialog";
import { KeyUsageSnippets } from "./KeyUsageSnippets";
import {
  can,
  api,
  type Config,
  type KeyOwner,
  type ManagedKey,
  type Page,
  type Team,
} from "./api";
import { OwnerFields, ownerLabel, useOwnerDirectory } from "./WorkloadsPage";
import { Empty } from "./components";
import { ListToolbar } from "./ListToolbar";
import { matchesSearch, credentialStatus } from "./listFilters";
import { KeySourceCIDRPanel, SourceCIDRField } from "./KeySourceCIDRPanel";
import { KeyStreamSettlePanel } from "./KeyStreamSettlePanel";
import { KeyCacheGroupPanel } from "./KeyCacheGroupPanel";
import { KeyCacheOnlyPanel } from "./KeyCacheOnlyPanel";
import { RequestCeilingPanel } from "./RequestCeilingPanel";
import { parseSourceCIDRDraft } from "./keySourcePolicy";
import { KeyRotationPanel } from "./KeyRotationPanel";
import { KeyExpiryFields } from "./KeyExpiryFields";
import {
  readApplicableKeyPolicy,
  keyPolicyViewAvailable,
} from "./keyPolicyState";
import { KeyPolicyPanel } from "./KeyPolicyPanel";
import { KeyTagsPanel } from "./KeyTagsPanel";
import { parseKeyTagsDraft } from "./keyMetadata";
import { keyExpiryInput, neverKeyExpiry } from "./keyExpiry";
import { keyRouteScopes } from "./endpointCatalog";
import {
  RequireFields,
  emptyRequirement,
  requirementEmpty,
  requirementLabel,
} from "./AttributionRequire";
import type { AttributionRequirement } from "./api.ts";

// A successful inventory page only proves access to that page, never that an
// older configuration snapshot is still authorized. Keep invalidation across
// navigation/remounts; only a newly fetched Config object can restore bootstrap.
const invalidBootstrapSnapshots = new WeakSet<Config>();
const invalidKeyWriteSnapshots = new WeakSet<Config>();

const profiles = [
  {
    id: "discover",
    label: "Discovery",
    scopes: ["route:models"],
    detail: "List permitted models",
  },
  {
    id: "chat",
    label: "Chat",
    scopes: ["route:models", "route:chat"],
    detail: "List models and call chat",
  },
  {
    id: "all",
    label: "All inference",
    scopes: ["route:*"],
    detail: "All current and future inference routes",
  },
  {
    id: "custom",
    label: "Custom routes",
    scopes: [],
    detail: "Choose each allowed endpoint",
  },
] as const;

function Message({ value }: { value: string }) {
  return value ? <div className="identity-message">{value}</div> : null;
}

export function KeysPage({
  config,
  csrf,
  onNavigate,
}: {
  config: Config | null;
  csrf: string;
  onNavigate: (page: Page) => void;
}) {
  const applicablePolicy = readApplicableKeyPolicy(config?.key_policy_view);
  const policyViewValid = keyPolicyViewAvailable(config?.key_policy_view);
  const [rotating, setRotating] = useState<ManagedKey | null>(null);
  const [sourceTarget, setSourceTarget] = useState<ManagedKey | null>(null);
  // The key whose request ceilings are open.
  const [ceilingKey, setCeilingKey] = useState<ManagedKey | null>(null);
  // The open setting panel of a key (settle on disconnect, cache-only,
  // cache group) and the key it is open for: one at a time.
  const [keySetting, setKeySetting] = useState<
    [typeof KeyCacheOnlyPanel, ManagedKey] | null
  >(null);
  const [sourceDraft, setSourceDraft] = useState("");
  const [tagsDraft, setTagsDraft] = useState("");
  const [tagsTarget, setTagsTarget] = useState<ManagedKey | null>(null);
  const sourceAuthority = JSON.stringify([
    config?.admin_user_id,
    config?.admin_role,
    config?.custom_role_id,
    [...(config?.permissions || [])].sort(),
    [...(config?.viewer_team_ids || [])].sort(),
    [...(config?.admin_team_ids || [])].sort(),
    config?.features.source_ip_controls,
    config?.features.key_policies,
    config?.features.key_metadata_tags,
    config?.features.scheduled_key_rotation,
    config?.key_metadata_access,
    config?.scheduled_rotation_access,
    config?.key_policy_view,
    config?.license,
    config?.features.identity_management,
    csrf,
  ]);
  useEffect(() => {
    setSourceTarget(null);
    setSourceDraft("");
    setTagsDraft("");
    setExpiry(neverKeyExpiry());
    setTagsTarget(null);
    setRotating(null);
    setSecret("");
  }, [sourceAuthority]);
  // Anyone but a global admin issues keys inside teams: those they
  // administer and those that delegate the action to members.
  const entitySchemaValid = matchingParameterCatalog(
    configParameterCatalog(config),
  );
  const authority = useRef({
    allowed: false,
    generation: 0,
    scope: sourceAuthority,
  });
  const allowed =
    entitySchemaValid &&
    !!config?.can_manage_keys &&
    !!config.features.identity_management &&
    !invalidKeyWriteSnapshots.has(config);
  if (
    authority.current.allowed !== allowed ||
    authority.current.scope !== sourceAuthority
  )
    authority.current = {
      allowed,
      scope: sourceAuthority,
      generation: authority.current.generation + 1,
    };
  useEffect(
    () => () => {
      authority.current.generation++;
    },
    [],
  );
  const scopedIssuer = config?.admin_role !== "admin";
  const canReadTeams = !!config?.permissions?.includes("teams:read");
  const canReadKeys = !!config?.permissions?.includes("keys:read");
  const delegated = (action: string) =>
    Object.entries(config?.member_key_actions || {})
      .filter(([, actions]) => actions.includes(action))
      .map(([team]) => team);
  // A team administrator config without admin_team_ids predates
  // membership roles: the console does not narrow, the server does.
  const legacyTeamAdmin =
    config?.admin_role === "team_admin" && !config.admin_team_ids;
  const issuableTeams =
    config?.custom_role_id && !config.permissions.includes("keys:create")
      ? []
      : scopedIssuer && !legacyTeamAdmin
        ? [...(config?.admin_team_ids || []), ...delegated("keys:create")]
        : undefined;
  const mayKeyAction = (team: string, action: string) =>
    (!config?.custom_role_id || config.permissions.includes(action)) &&
    (!scopedIssuer ||
      legacyTeamAdmin ||
      (config?.admin_team_ids || []).includes(team) ||
      delegated(action).includes(team));
  const [detailID, setDetailID] = useState("");
  const [query, setQuery] = useState("");
  const [filterStatus, setFilterStatus] = useState("");
  const [filterKind, setFilterKind] = useState("");
  const [filterTeam, setFilterTeam] = useState("");
  const paginated =
    !!config?.features.identity_inventory &&
    !!config?.features.identity_management;
  const inventory = useIdentityInventory<ManagedKey & InventoryItem>({
    resource: "keys",
    enabled: paginated && canReadKeys,
    accessKey: config ? inventoryAccessKey(config) : "",
  });
  if (config && paginated && inventory.error)
    invalidBootstrapSnapshots.add(config);
  const bootstrapInvalidated =
    !!config && invalidBootstrapSnapshots.has(config);
  const [keys, setKeys] = useState<ManagedKey[]>([]);
  const [teams, setTeams] = useState<Team[]>([]);
  // Whether the team list was read: an empty list means "no team" only then.
  const [teamsLoaded, setTeamsLoaded] = useState(false);
  // Rows show the team name the filter shows; a team the list does not hold keeps its ID.
  const teamName = (id: string) => teams.find((t) => t.id === id)?.name || id;
  const [busy, setBusy] = useState(false);
  const [creating, setCreating] = useState(false);
  const [secret, setSecret] = useState("");
  // The key whose secret is shown now, for the coding client dialog.
  const [secretKey, setSecretKey] = useState<ManagedKey | null>(null);
  const [connecting, setConnecting] = useState(false);
  useEffect(() => {
    if (inventory.error) {
      setRotating(null);
      setSourceTarget(null);
      setSecret("");
      setCreating(false);
    }
  }, [inventory.error]);
  const [message, setMessage] = useState("");
  const [alias, setAlias] = useState("");
  const [principal, setPrincipal] = useState("");
  const [kind, setKind] = useState("virtual");
  const [team, setTeam] = useState("");
  const [profile, setProfile] = useState("chat");
  const [customScopes, setCustomScopes] = useState<string[]>(["route:models"]);
  const [mcp, setMcp] = useState(false);
  const [mcpExecute, setMcpExecute] = useState(false);
  // The /metrics scrape scope, granted by global administrators only.
  const [metricsRead, setMetricsRead] = useState(false);
  const [managementKey, setManagementKey] = useState(false);
  const [artifactsKey, setArtifactsKey] = useState(false);
  useEffect(() => {
    if (scopedIssuer || !config?.features.metrics_auth) setMetricsRead(false);
  }, [config?.admin_role, config?.features.metrics_auth]);
  useEffect(() => {
    if (scopedIssuer || !config?.features.mcp_registry) {
      setMcp(false);
      setMcpExecute(false);
    }
    if (!config?.features.mcp_execution) setMcpExecute(false);
  }, [
    config?.admin_role,
    config?.features.mcp_registry,
    config?.features.mcp_execution,
  ]);
  const [models, setModels] = useState<string[]>([]);
  const [expiry, setExpiry] = useState(neverKeyExpiry);
  const [owner, setOwner] = useState<KeyOwner | null>(null);
  const [ownerTarget, setOwnerTarget] = useState<ManagedKey | null>(null);
  const [ownerDraft, setOwnerDraft] = useState<KeyOwner | null>(null);
  const ownership = !!config?.features.identity_ownership;
  const canAssignOwner =
    entitySchemaValid &&
    ownership &&
    config?.admin_role === "admin" &&
    !config.custom_role_id;
  // Attribution a key's requests must declare, on top of its team's.
  const attribution = !!config?.features.attribution_requirements;
  const [keyRequire, setKeyRequire] =
    useState<AttributionRequirement>(emptyRequirement());
  const [requireTarget, setRequireTarget] = useState<ManagedKey | null>(null);
  const [requireDraft, setRequireDraft] =
    useState<AttributionRequirement>(emptyRequirement());
  const mayEditRequire = (team: string) =>
    !config?.custom_role_id &&
    (!scopedIssuer ||
      legacyTeamAdmin ||
      (config?.admin_team_ids || []).includes(team));
  useEffect(() => {
    if (!allowed) {
      setCreating(false);
      setSecret("");
      setOwner(null);
      setOwnerTarget(null);
      setOwnerDraft(null);
      setRequireTarget(null);
      setBusy(false);
    }
  }, [allowed]);
  const createDirectory = useOwnerDirectory(config, creating ? team : "");
  const editDirectory = useOwnerDirectory(config, ownerTarget?.team || "");
  // A workload owner belongs to one team; changing team clears the draft.
  useEffect(() => {
    setOwner((current) => (current?.kind === "workload" ? null : current));
  }, [team]);
  const selectedPolicy = teams.find((item) => item.id === team)?.policy;
  // With team policy enforcement, a key can only use what its team allows, so
  // every issuer sees only those models (the server refuses the rest).
  const policyBound =
    scopedIssuer || Boolean(config?.features.team_policy_enforcement);
  const policyAllows = (
    policy: typeof selectedPolicy,
    model: string,
  ): boolean =>
    Boolean(
      policy?.allowed_models.some(
        (entry) =>
          entry === model ||
          entry === "*" ||
          (entry.endsWith("/*") && model.startsWith(entry.slice(0, -1))),
      ),
    );
  const enabledRouteScopes = new Set(
    keyRouteScopes(config).map((route) => route.scope),
  );
  const availableProfiles = profiles.filter(
    (p) =>
      (p.id === "all" ||
        p.id === "custom" ||
        p.scopes.every((scope) => enabledRouteScopes.has(scope))) &&
      (!scopedIssuer ||
        (p.id !== "all" &&
          (p.id === "custom" ||
            p.scopes.every((scope) =>
              selectedPolicy?.scopes.includes(scope),
            )))),
  );
  useEffect(() => {
    if (!availableProfiles.some((p) => p.id === profile))
      setProfile(scopedIssuer ? "custom" : "discover");
  }, [config, team, profile, teams]);
  async function refresh() {
    if (!config?.features.identity_management) return;
    const scope = sourceAuthority;
    if (!canReadTeams) setTeams([]);
    if (!canReadKeys) setKeys([]);
    setModels((old) =>
      old.length
        ? old
        : config.models.filter((x) => !x.disabled).map((x) => x.id),
    );
    const loadKeys = async () => {
      if (!canReadKeys) return;
      if (paginated) {
        inventory.refresh();
        return;
      }
      try {
        const k = await api<{ data: ManagedKey[] }>("/keys");
        if (authority.current.scope === scope) setKeys(k.data);
      } catch {
        if (authority.current.scope === scope)
          setMessage(
            "Key inventory unavailable. Reload to review current keys.",
          );
      }
    };
    const loadTeams = async () => {
      if (paginated || !canReadTeams) return;
      try {
        const t = await api<{ data: Team[] }>("/teams");
        if (authority.current.scope === scope) {
          setTeams(t.data);
          setTeamsLoaded(true);
        }
      } catch {
        if (authority.current.scope === scope) {
          setTeams([]);
          setTeamsLoaded(false);
          setMessage(
            "Team catalog unavailable. Existing keys remain available; reload before creating a key.",
          );
        }
      }
    };
    // Each inventory has its own permission and publishes independently.
    await Promise.all([loadKeys(), loadTeams()]);
  }
  useEffect(() => {
    void refresh().catch((e) => setMessage(e.message));
  }, [config?.features.identity_management, paginated, sourceAuthority]);
  async function create() {
    if (
      !authority.current.allowed ||
      !canReadTeams ||
      !mayKeyAction(team, "keys:create") ||
      parseSourceCIDRDraft(sourceDraft) === null ||
      keyExpiryInput(expiry) === null ||
      (!policyViewValid && expiry.mode !== "never") ||
      parseKeyTagsDraft(tagsDraft) === null
    )
      return;
    const generation = authority.current.generation;
    setBusy(true);
    setMessage("");
    try {
      const scopes: string[] =
        profile === "custom"
          ? [...customScopes]
          : [...(profiles.find((x) => x.id === profile)?.scopes || [])];
      if (mcp && !scopedIssuer && config?.features.mcp_registry)
        scopes.push("mcp:read");
      if (mcp && mcpExecute && !scopedIssuer && config?.features.mcp_execution)
        scopes.push("mcp:execute");
      if (metricsRead && !scopedIssuer && config?.features.metrics_auth)
        scopes.push("metrics:read");
      if (managementKey && !scopedIssuer && config?.features.management_mcp)
        scopes.push("mcp:management");
      if (artifactsKey && !scopedIssuer && config?.features.artifacts)
        scopes.push("mcp:artifacts");
      const result = await api<{ key: ManagedKey; secret: string }>(
        "/keys",
        {
          method: "POST",
          body: JSON.stringify({
            alias,
            principal,
            kind,
            team,
            allowed_models: models,
            allowed_source_cidrs: parseSourceCIDRDraft(sourceDraft),
            scopes,
            ...keyExpiryInput(expiry),
            ...(Object.keys(parseKeyTagsDraft(tagsDraft) || {}).length
              ? { tags: parseKeyTagsDraft(tagsDraft) }
              : {}),
            ...(canAssignOwner && owner?.id ? { owner } : {}),
            ...(attribution && !requirementEmpty(keyRequire)
              ? { require: keyRequire }
              : {}),
          }),
        },
        csrf,
      );
      if (
        !authority.current.allowed ||
        authority.current.generation !== generation
      )
        return;
      setSecret(result.secret);
      setSecretKey(result.key);
      setCreating(false);
      setAlias("");
      setPrincipal("");
      setOwner(null);
      setKeyRequire(emptyRequirement());
      setSourceDraft("");
      setTagsDraft("");
      setExpiry(neverKeyExpiry());
      await refresh();
    } catch (e) {
      if (
        !authority.current.allowed ||
        authority.current.generation !== generation
      )
        return;
      if (
        [401, 403, 404].includes(
          (e as Error & { status?: number }).status || 0,
        ) &&
        config
      ) {
        invalidKeyWriteSnapshots.add(config);
        setCreating(false);
        setSecret("");
        setOwner(null);
        setTagsDraft("");
        setExpiry(neverKeyExpiry());
      }
      setMessage((e as Error).message);
    } finally {
      if (authority.current.generation === generation) setBusy(false);
    }
  }
  async function saveRequire() {
    if (!requireTarget) return;
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/keys/${encodeURIComponent(requireTarget.id)}/require`,
        {
          method: "PUT",
          body: JSON.stringify({
            require: requireDraft,
            version: requireTarget.require_version || 0,
          }),
        },
        csrf,
      );
      setMessage(
        `${requireTarget.id} now requires ${requirementLabel(requireDraft)}, plus what its team requires, from its next request.`,
      );
      setRequireTarget(null);
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function saveOwner() {
    if (!ownerTarget) return;
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/keys/${encodeURIComponent(ownerTarget.id)}/owner`,
        {
          method: "PUT",
          body: JSON.stringify({
            owner: ownerDraft?.id ? ownerDraft : null,
            version: ownerTarget.owner_version || 0,
          }),
        },
        csrf,
      );
      setMessage(
        `Owner of ${ownerTarget.id} set to ${ownerLabel(ownerDraft?.id ? ownerDraft : null)}. Earlier requests keep their captured owner.`,
      );
      setOwnerTarget(null);
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  // Reversible_disable: disable is reversible and keeps the secret.
  async function setKeyDisabled(id: string, disabled: boolean) {
    setBusy(true);
    try {
      await api(
        `/keys/${encodeURIComponent(id)}/${disabled ? "disable" : "enable"}`,
        { method: "POST" },
        csrf,
      );
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function revoke(id: string) {
    if (
      !window.confirm(`Revoke ${id}? Requests using this key will be rejected.`)
    )
      return;
    setBusy(true);
    try {
      await api(
        `/keys/${encodeURIComponent(id)}/revoke`,
        { method: "POST" },
        csrf,
      );
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function removeKey(id: string) {
    if (
      !window.confirm(
        `Delete ${id}? The key will stop working and disappear from this list. Its audit history remains.`,
      )
    )
      return;
    setBusy(true);
    setMessage("");
    try {
      await api(`/keys/${encodeURIComponent(id)}`, { method: "DELETE" }, csrf);
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const allKeys: (ManagedKey & InventoryItem)[] = !canReadKeys
    ? []
    : config?.features.identity_management
      ? paginated
        ? inventory.items
        : keys
      : config?.keys.map((k) => ({ ...k, alias: k.id, source: "yaml" })) || [];
  const visible = paginated
    ? allKeys
    : allKeys.filter(
        (k) =>
          matchesSearch(
            query,
            k.alias,
            k.id,
            k.principal,
            k.team,
            k.scopes,
            k.allowed_models,
          ) &&
          (!filterStatus || credentialStatus(k) === filterStatus) &&
          (!filterKind || k.kind === filterKind) &&
          (!filterTeam || k.team === filterTeam),
      );
  if (
    detailID &&
    canReadKeys &&
    config?.features.identity_details &&
    config.features.identity_inventory
  )
    return (
      <IdentityDetailView
        resource="keys"
        onInvalidated={() => {
          invalidBootstrapSnapshots.add(config);
          inventory.refresh();
          setSecret("");
          setCreating(false);
          setRotating(null);
        }}
        id={detailID}
        config={config}
        onBack={() => setDetailID("")}
      />
    );
  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">SECURITY / IDENTITIES</div>
          <h1>Virtual keys</h1>
          <p>
            Virtual keys and service accounts with explicit route scopes, models
            and team ownership. Presets control inference routes, not console
            roles.
          </p>
        </div>
        <div className="client-connect-entry">
          {canReadKeys && config?.features.identity_management && (
            <button
              type="button"
              className="identity-button"
              onClick={() => setConnecting(true)}
            >
              <SquareTerminal size={16} aria-hidden="true" /> Connect a coding
              client
            </button>
          )}
          <span className="count-pill">
            {canReadKeys ? (
              <>
                {paginated ? inventory.total : allKeys.length}{" "}
                {paginated
                  ? "matching managed identities"
                  : "loaded identities"}
              </>
            ) : (
              "Key inventory not granted"
            )}
          </span>
        </div>
      </div>
      <Message value={message} />
      {connecting && config && (
        <ClientConnectDialog
          config={config}
          csrf={csrf}
          created={
            secret && secretKey ? { key: secretKey, secret: secret } : null
          }
          teams={teams
            .filter((t) => !t.disabled_at && mayKeyAction(t.id, "keys:create"))
            .map((t) => ({ id: t.id, name: t.name }))}
          paginated={paginated}
          teamsLoaded={teamsLoaded}
          issuableTeams={issuableTeams}
          canCreate={
            entitySchemaValid &&
            allowed &&
            canReadTeams &&
            (!config.custom_role_id ||
              config.permissions.includes("keys:create"))
          }
          onCreated={() => void refresh()}
          onNavigate={onNavigate}
          onClose={() => setConnecting(false)}
        />
      )}
      {config && invalidKeyWriteSnapshots.has(config) && (
        <p>
          Access changed. Recheck permissions and reload the console to restore
          editing.
        </p>
      )}
      {applicablePolicy && (
        <p className="feature-help">
          {applicablePolicy.enabled
            ? `Prospective policy: ${applicablePolicy.policy.require_owner ? "owner required; " : "owner optional; "}${applicablePolicy.policy.required_tags.length ? `static metadata tags required: ${applicablePolicy.policy.required_tags.join(", ")}; ` : ""}explicit-expiry maximum ${applicablePolicy.policy.max_expiring_lifetime} (0s means no maximum). Never remains available.`
            : "Managed key policy is disabled; any configured constraints are staged."}
        </p>
      )}
      {!policyViewValid && (
        <p role="status">
          Prospective key policy is unavailable. Existing keys and basic Never
          issuance remain available; new policy, metadata and scheduling
          controls are read only until the console is reloaded.
        </p>
      )}
      {config?.admin_role === "admin" &&
        [24, 25, 26, 27].includes(
          configParameterCatalog(config)?.version ?? 0,
        ) && <KeyPolicyPanel config={config} csrf={csrf} />}
      {tagsTarget && config && (
        <KeyTagsPanel
          key={tagsTarget.id}
          identity={tagsTarget}
          config={config}
          csrf={csrf}
          onClose={() => setTagsTarget(null)}
          onChanged={refresh}
        />
      )}

      {ceilingKey && config?.features.request_ceilings && (
        <RequestCeilingPanel
          key={ceilingKey.id}
          path={`/keys/${encodeURIComponent(ceilingKey.id)}/request-ceiling`}
          title={ceilingKey.alias || ceilingKey.id}
          csrf={csrf}
          canEdit={can(config, "keys:manage")}
          models={(config.models || []).map((m) => m.id)}
          onClose={() => setCeilingKey(null)}
        />
      )}
      {keySetting &&
        config?.features.identity_management &&
        (([Panel, k]) => (
          <Panel
            key={k.id}
            keyID={k.id}
            title={k.alias || k.id}
            csrf={csrf}
            canEdit={
              can(config, "keys:manage") &&
              ["admin", "team_admin"].includes(config.admin_role)
            }
            onClose={() => setKeySetting(null)}
          />
        ))(keySetting)}
      {sourceTarget &&
        (sourceTarget.source !== "yaml" || !bootstrapInvalidated) &&
        config &&
        (!paginated || (!inventory.error && !inventory.loading)) && (
          <KeySourceCIDRPanel
            key={sourceTarget.id}
            identity={sourceTarget}
            config={config}
            csrf={csrf}
            onClose={() => setSourceTarget(null)}
            onChanged={refresh}
          />
        )}
      {rotating &&
        (!paginated || (!inventory.error && !inventory.loading)) &&
        config?.features.key_rotation && (
          <KeyRotationPanel
            key={rotating.id}
            identity={rotating}
            config={config}
            csrf={csrf}
            canManage={
              config.can_manage_keys &&
              mayKeyAction(rotating.team, "keys:rotate")
            }
            onClose={() => setRotating(null)}
            onChanged={refresh}
          />
        )}
      {secret && (!paginated || (!inventory.error && !inventory.loading)) && (
        <div className="panel secret-once" role="alert">
          <div>
            <ShieldCheck size={20} />
            <strong>Copy your new key now</strong>
            <button
              className="icon-button"
              aria-label="Dismiss key"
              onClick={() => setSecret("")}
            >
              <X size={16} />
            </button>
          </div>
          <p>
            This secret is shown once. Store it in a secret manager; the gateway
            keeps only its hash.
          </p>
          <code>{secret}</code>
          <button
            className="identity-button"
            onClick={() => void navigator.clipboard.writeText(secret)}
          >
            <Copy size={15} /> Copy key
          </button>
          {secretKey && (
            <KeyUsageSnippets
              secret={secret}
              scopes={secretKey.scopes}
              allowedModels={secretKey.allowed_models}
              catalog={config?.models || []}
            />
          )}
        </div>
      )}
      {entitySchemaValid &&
        allowed &&
        config?.can_manage_keys &&
        (!config.custom_role_id ||
          config.permissions.includes("keys:create")) &&
        config.features.identity_management && (
          <div className="identity-actions">
            <button
              className="identity-button primary"
              disabled={!canReadTeams}
              aria-describedby={
                !canReadTeams ? "key-team-catalog-requirement" : undefined
              }
              onClick={() => setCreating((v) => !v)}
            >
              <Plus size={16} /> Create key
            </button>
            <span>
              Secrets appear once. Every managed key requires an active team.
            </span>
            {!canReadTeams && (
              <p id="key-team-catalog-requirement" role="note">
                To create a key here, this role also needs teams:read to review
                the team's current model and route policy. Existing keys remain
                available.
              </p>
            )}
          </div>
        )}
      {creating &&
        canReadTeams &&
        entitySchemaValid &&
        (!paginated || (!inventory.error && !inventory.loading)) &&
        config?.can_manage_keys &&
        (!config.custom_role_id ||
          config.permissions.includes("keys:create")) && (
          <div className="panel identity-form">
            <div className="panel-head">
              <h3>New credential</h3>
              <button
                className="icon-button"
                onClick={() => setCreating(false)}
              >
                <X size={16} />
              </button>
            </div>
            <div className="identity-grid">
              <label>
                Alias
                <input
                  value={alias}
                  maxLength={128}
                  onChange={(e) => setAlias(e.target.value)}
                  placeholder="production-chat"
                />
              </label>
              <label>
                Principal
                <input
                  value={principal}
                  maxLength={128}
                  onChange={(e) => setPrincipal(e.target.value)}
                  placeholder="app or owner name"
                />
              </label>
              <label>
                Type
                <select value={kind} onChange={(e) => setKind(e.target.value)}>
                  {entityEnum("keys[].kind").values.map((value) => (
                    <option key={value} value={value}>
                      {value === "virtual" ? "Virtual key" : "Service account"}
                    </option>
                  ))}
                </select>
              </label>
              {paginated ? (
                <div className="team-membership">
                  <h4>Team ownership</h4>
                  <TeamInventoryPicker
                    accessKey={inventoryAccessKey(config)}
                    allowedIDs={issuableTeams}
                    selected={team ? [team] : []}
                    onChange={(ids) => setTeam(ids[0] || "")}
                    onTeam={(chosen) => {
                      setTeams((old) => [
                        ...old.filter((item) => item.id !== chosen.id),
                        chosen,
                      ]);
                      if (!scopedIssuer && policyBound) {
                        setModels((current) =>
                          current.filter((m) => policyAllows(chosen.policy, m)),
                        );
                      }
                      if (scopedIssuer) {
                        setModels(chosen.policy?.allowed_models || []);
                        setCustomScopes(
                          chosen.policy?.scopes.filter(
                            (scope) =>
                              scope.startsWith("route:") &&
                              enabledRouteScopes.has(scope),
                          ) || [],
                        );
                        setProfile("custom");
                      }
                    }}
                  />
                </div>
              ) : (
                <label>
                  Team
                  <select
                    value={team}
                    onChange={(e) => {
                      const id = e.target.value;
                      setTeam(id);
                      if (!scopedIssuer && policyBound) {
                        const policy = teams.find(
                          (item) => item.id === id,
                        )?.policy;
                        setModels((current) =>
                          current.filter((m) => policyAllows(policy, m)),
                        );
                      }
                      if (scopedIssuer) {
                        const policy = teams.find(
                          (item) => item.id === id,
                        )?.policy;
                        setModels(policy?.allowed_models || []);
                        setCustomScopes(
                          policy?.scopes.filter(
                            (scope) =>
                              scope.startsWith("route:") &&
                              enabledRouteScopes.has(scope),
                          ) || [],
                        );
                        setProfile("custom");
                      }
                    }}
                  >
                    <option value="">Select a team</option>
                    {teams
                      .filter(
                        (t) => !issuableTeams || issuableTeams.includes(t.id),
                      )
                      .map((t) => (
                        <option value={t.id} key={t.id}>
                          {t.name} ({t.id})
                        </option>
                      ))}
                  </select>
                  {!teams.length && !scopedIssuer && (
                    <button
                      type="button"
                      className="identity-inline-action"
                      onClick={() => onNavigate("teams")}
                    >
                      Create a team first →
                    </button>
                  )}
                </label>
              )}
              <label>
                Route access preset
                <select
                  value={profile}
                  onChange={(e) => setProfile(e.target.value)}
                >
                  {availableProfiles.map((p) => (
                    <option value={p.id} key={p.id}>
                      {p.label} — {p.detail}
                    </option>
                  ))}
                </select>
              </label>
              <KeyExpiryFields
                value={expiry}
                onChange={setExpiry}
                disabled={busy}
                extendedAvailable={policyViewValid}
                prefix="New key"
              />
            </div>
            {profile === "all" && (
              <div className="identity-warning" role="note">
                The <code>route:*</code> scope includes future inference routes.
                Review this credential whenever new routes are added.
              </div>
            )}
            {profile === "custom" && (
              <>
                <div className="identity-field-title">Allowed routes</div>
                <div className="identity-checks">
                  {keyRouteScopes(config)
                    .filter(
                      (route) =>
                        !scopedIssuer ||
                        selectedPolicy?.scopes.includes(route.scope),
                    )
                    .map((route) => (
                      <label key={route.scope}>
                        <input
                          type="checkbox"
                          checked={customScopes.includes(route.scope)}
                          onChange={(e) =>
                            setCustomScopes((scopes) =>
                              e.target.checked
                                ? [...scopes, route.scope]
                                : scopes.filter(
                                    (scope) => scope !== route.scope,
                                  ),
                            )
                          }
                        />
                        <span>
                          {route.label}
                          <small>{route.paths.join(" · ")}</small>
                        </span>{" "}
                        <code>{route.scope}</code>
                      </label>
                    ))}
                </div>
              </>
            )}
            <div className="identity-field-title">Allowed models</div>
            {policyBound && team && !selectedPolicy && (
              <p className="identity-hint" role="status">
                This team has no access policy yet, so it allows no model. Set
                one in Teams before issuing keys.
              </p>
            )}
            <div className="identity-checks">
              {config?.models
                .filter(
                  (m) =>
                    !m.disabled &&
                    (!policyBound || policyAllows(selectedPolicy, m.id)),
                )
                .map((m) => (
                  <label key={m.id}>
                    <input
                      type="checkbox"
                      checked={models.includes(m.id)}
                      onChange={(e) =>
                        setModels(
                          e.target.checked
                            ? [...models, m.id]
                            : models.filter((x) => x !== m.id),
                        )
                      }
                    />
                    {m.id}
                  </label>
                ))}
              {!scopedIssuer &&
                (config?.access_groups || [])
                  .filter((g) => !g.disabled)
                  .map((g) => (
                    <label key={"group:" + g.id}>
                      <input
                        type="checkbox"
                        checked={models.includes("group:" + g.id)}
                        onChange={(e) =>
                          setModels(
                            e.target.checked
                              ? [...models, "group:" + g.id]
                              : models.filter((x) => x !== "group:" + g.id),
                          )
                        }
                      />
                      <span>
                        group:{g.id}
                        <small>{g.models.join(", ")}</small>
                      </span>
                    </label>
                  ))}
            </div>
            {config.features.key_metadata_tags && (
              <fieldset
                className="key-policy-fields"
                disabled={busy || !policyViewValid}
              >
                <legend>Static metadata</legend>
                <label>
                  Key metadata tags
                  <textarea
                    aria-label="New key metadata tags"
                    rows={4}
                    value={tagsDraft}
                    onChange={(e) => setTagsDraft(e.target.value)}
                  />
                  <small>
                    One name=value per line, up to 16 slug pairs. Stored key
                    metadata only; never request tags, routing conditions or
                    grants.
                  </small>
                </label>
              </fieldset>
            )}
            <SourceCIDRField
              id="create-key-source-cidrs"
              value={sourceDraft}
              onChange={setSourceDraft}
              disabled={busy}
            />
            <p className="feature-help">
              {config?.features.source_ip_controls
                ? "Source restrictions apply to new requests."
                : "Source enforcement is disabled; a supplied policy is staged."}
            </p>
            {canAssignOwner && (
              <OwnerFields
                value={owner}
                onChange={setOwner}
                users={createDirectory.users}
                workloads={createDirectory.workloads}
                team={team}
              />
            )}
            {attribution && (
              <RequireFields
                label="Attribution every request must declare"
                value={keyRequire}
                onChange={setKeyRequire}
                config={config}
              />
            )}
            {config?.features.mcp_registry && !scopedIssuer && (
              <div className="identity-checks">
                <label>
                  <input
                    type="checkbox"
                    checked={mcp}
                    onChange={(e) => {
                      setMcp(e.target.checked);
                      if (!e.target.checked) setMcpExecute(false);
                    }}
                  />
                  MCP registry read
                </label>
                {config.features.mcp_execution && (
                  <label>
                    <input
                      type="checkbox"
                      checked={mcpExecute}
                      disabled={!mcp}
                      onChange={(e) => setMcpExecute(e.target.checked)}
                    />{" "}
                    MCP tool execution (requires registry read and operator tool
                    grants)
                  </label>
                )}
              </div>
            )}
            {config?.features.metrics_auth && !scopedIssuer && (
              <div className="identity-checks">
                <label>
                  <input
                    type="checkbox"
                    checked={metricsRead}
                    onChange={(e) => setMetricsRead(e.target.checked)}
                  />{" "}
                  Metrics scrape (metrics:read): this key may read /metrics,
                  every series the gateway publishes
                </label>
              </div>
            )}
            {config?.features.management_mcp && !scopedIssuer && (
              <div className="identity-checks">
                <label>
                  <input
                    type="checkbox"
                    checked={managementKey}
                    onChange={(e) => setManagementKey(e.target.checked)}
                  />{" "}
                  Management MCP (mcp:management): with an owner, this key acts
                  as that user on the gateway's own management tools
                </label>
              </div>
            )}
            {config?.features.artifacts && !scopedIssuer && (
              <div className="identity-checks">
                <label>
                  <input
                    type="checkbox"
                    checked={artifactsKey}
                    onChange={(e) => setArtifactsKey(e.target.checked)}
                  />{" "}
                  Artifacts (mcp:artifacts): with an owner, this key publishes
                  pages as that user
                </label>
              </div>
            )}
            <div className="identity-form-foot">
              <span>
                {(profile === "custom"
                  ? customScopes
                  : profiles.find((x) => x.id === profile)?.scopes
                )?.join(", ")}
                {mcp ? ", mcp:read" : ""}
                {mcp && mcpExecute ? ", mcp:execute" : ""}
                {metricsRead ? ", metrics:read" : ""}
                {managementKey ? ", mcp:management" : ""}
                {artifactsKey ? ", mcp:artifacts" : ""}
              </span>
              <button
                className="identity-button primary"
                disabled={
                  busy ||
                  parseSourceCIDRDraft(sourceDraft) === null ||
                  keyExpiryInput(expiry) === null ||
                  parseKeyTagsDraft(tagsDraft) === null ||
                  !team ||
                  (scopedIssuer &&
                    (!selectedPolicy || selectedPolicy.source === "default")) ||
                  !models.length ||
                  !alias ||
                  !principal ||
                  (!!owner && !owner.id) ||
                  (profile === "custom" && !customScopes.length && !mcp)
                }
                onClick={() => void create()}
              >
                <KeyRound size={15} /> Generate key
              </button>
            </div>
          </div>
        )}
      {ownerTarget && canAssignOwner && (
        <div className="panel identity-form" aria-label="Key owner editor">
          <div className="panel-head">
            <h3>Owner of {ownerTarget.alias || ownerTarget.id}</h3>
            <button
              className="icon-button"
              aria-label="Close owner editor"
              onClick={() => setOwnerTarget(null)}
            >
              <X size={16} />
            </button>
          </div>
          <p>
            Current: {ownerLabel(ownerTarget.owner)}. A change applies to
            requests accepted afterwards; history is never reattributed.
          </p>
          <OwnerFields
            value={ownerDraft}
            onChange={setOwnerDraft}
            users={editDirectory.users}
            workloads={editDirectory.workloads}
            team={ownerTarget.team}
          />
          <div className="identity-form-foot">
            <span>owner_version {ownerTarget.owner_version || 0}</span>
            <button
              className="identity-button primary"
              disabled={busy || (!!ownerDraft && !ownerDraft.id)}
              onClick={() => void saveOwner()}
            >
              Save owner
            </button>
          </div>
        </div>
      )}
      {requireTarget && attribution && (
        <div
          className="panel identity-form"
          aria-label="Key attribution editor"
        >
          <div className="panel-head">
            <h3>Attribution of {requireTarget.alias || requireTarget.id}</h3>
            <button
              className="icon-button"
              aria-label="Close attribution editor"
              onClick={() => setRequireTarget(null)}
            >
              <X size={16} />
            </button>
          </div>
          <p>
            Its team&apos;s requirement still applies on top of this one: a key
            can add to it, never relax it.
          </p>
          <RequireFields
            label="Attribution every request must declare"
            value={requireDraft}
            onChange={setRequireDraft}
            config={config}
          />
          <div className="identity-form-foot">
            <span>require_version {requireTarget.require_version || 0}</span>
            <button
              className="identity-button primary"
              disabled={busy}
              onClick={() => void saveRequire()}
            >
              Save attribution
            </button>
          </div>
        </div>
      )}
      {canReadKeys ? (
        <>
          <ListToolbar
            label="Virtual keys"
            query={query}
            onQuery={setQuery}
            count={visible.length}
            total={paginated ? inventory.total : allKeys.length}
            maxLength={paginated ? 128 : undefined}
            onApply={
              paginated
                ? () =>
                    inventory.apply({
                      search: query,
                      status: filterStatus.toLowerCase(),
                      kind: filterKind,
                      team_id: filterTeam,
                    })
                : undefined
            }
            onReset={() => {
              setQuery("");
              setFilterStatus("");
              setFilterKind("");
              setFilterTeam("");
              if (paginated) inventory.apply({});
            }}
          >
            <select
              aria-label="Key status"
              value={filterStatus}
              onChange={(e) => setFilterStatus(e.target.value)}
            >
              <option value="">All statuses</option>
              <option>Active</option>
              <option>Expired</option>
              <option>Revoked</option>
              {paginated &&
                !["user", "team_admin", "team_viewer"].includes(
                  config?.admin_role || "",
                ) && <option>Deleted</option>}
            </select>
            <select
              aria-label="Key type"
              value={filterKind}
              onChange={(e) => setFilterKind(e.target.value)}
            >
              <option value="">All types</option>
              {entityEnum("keys[].kind").values.map((value) => (
                <option key={value} value={value}>
                  {value === "virtual" ? "Virtual key" : "Service account"}
                </option>
              ))}
            </select>
            {paginated ? (
              <input
                aria-label="Key team ID"
                placeholder="Exact team ID"
                maxLength={128}
                value={filterTeam}
                onChange={(e) => setFilterTeam(e.target.value)}
              />
            ) : (
              <select
                aria-label="Key team"
                value={filterTeam}
                onChange={(e) => setFilterTeam(e.target.value)}
              >
                <option value="">All teams</option>
                {teams.map((t) => (
                  <option key={t.id} value={t.id}>
                    {t.name}
                  </option>
                ))}
              </select>
            )}
          </ListToolbar>
          {paginated ? (
            <InventoryNotice inventory={inventory} label="Virtual keys" />
          ) : (
            <p className="muted">
              Filters cover only loaded records; the legacy API is capped at 500
              managed keys.
            </p>
          )}
          {!visible.length ? (
            !inventory.loading && !inventory.error ? (
              <Empty label="No virtual keys match these filters" />
            ) : null
          ) : (
            <div
              className="panel identity-list"
              aria-label="Managed API key results"
            >
              <div className="identity-list-head">
                <span>KEY / PRINCIPAL</span>
                <span>TEAM</span>
                <span>ACCESS</span>
                <span>STATUS</span>
                <span></span>
              </div>
              {visible.map((k) => (
                <div className="identity-row" key={k.id}>
                  <div>
                    {config?.features.identity_details &&
                    config.features.identity_inventory &&
                    k.source === "console" ? (
                      <button
                        className="identity-link"
                        aria-label={`View key ${k.alias || k.id}`}
                        onClick={() => setDetailID(k.id)}
                      >
                        {k.alias || k.id}
                      </button>
                    ) : (
                      <strong>{k.alias || k.id}</strong>
                    )}
                    <small>
                      {k.id} · {k.principal} · {k.kind.replaceAll("_", " ")}
                    </small>
                    <small>Expires: {k.expires_at || "Never"}</small>
                  </div>
                  <span>
                    {k.team ? teamName(k.team) : "Unassigned"}
                    {ownership && (
                      <small className="owner-chip">
                        {ownerLabel(k.owner)}
                      </small>
                    )}
                  </span>
                  <span className="identity-scopes">
                    {k.scopes?.join(", ") || "None"}
                    <small>
                      Models: {k.allowed_models?.join(", ") || "None"}
                    </small>
                    <small>
                      {k.allowed_source_cidrs?.length
                        ? `${k.allowed_source_cidrs.length} source CIDR restriction${k.allowed_source_cidrs.length === 1 ? "" : "s"}`
                        : "No source restriction"}
                      {config?.features.source_ip_controls
                        ? ""
                        : " · enforcement disabled"}
                    </small>
                    {attribution && !requirementEmpty(k.require) && (
                      <small className="owner-chip">
                        Requires {requirementLabel(k.require)}
                      </small>
                    )}
                  </span>
                  <span
                    className={
                      (k.status || credentialStatus(k).toLowerCase()) ===
                      "active"
                        ? "status-on"
                        : "status-off"
                    }
                  >
                    {k.status
                      ? k.status.charAt(0).toUpperCase() + k.status.slice(1)
                      : credentialStatus(k)}
                  </span>
                  <span>
                    <RowMenu label={`Manage ${k.alias || k.id}`}>
                      {!k.deleted_at &&
                        config?.features.identity_management && (
                          <button
                            className="identity-link"
                            aria-label={`Source restrictions of ${k.alias || k.id}`}
                            onClick={() => {
                              setSecret("");
                              setSourceTarget(k);
                            }}
                          >
                            Source restrictions
                          </button>
                        )}
                      {!k.deleted_at && config?.features.request_ceilings && (
                        <button
                          className="identity-link"
                          aria-label={`Request ceilings of ${k.alias || k.id}`}
                          onClick={() => {
                            setSecret("");
                            setCeilingKey(k);
                          }}
                        >
                          Request ceilings
                        </button>
                      )}
                      {!k.deleted_at &&
                        config?.features.identity_management &&
                        (
                          [
                            [
                              "Settle on disconnect",
                              KeyStreamSettlePanel,
                              config.features.stream_usage,
                            ],
                            [
                              "Cache-only",
                              KeyCacheOnlyPanel,
                              config.features.semantic_cache,
                            ],
                            [
                              "Cache group",
                              KeyCacheGroupPanel,
                              config.features.semantic_cache,
                            ],
                          ] as const
                        ).map(
                          ([name, Panel, on]) =>
                            on && (
                              <button
                                key={name}
                                className="identity-link"
                                aria-label={`${name} of ${k.alias || k.id}`}
                                onClick={() => {
                                  setSecret("");
                                  setKeySetting([Panel, k]);
                                }}
                              >
                                {name}
                              </button>
                            ),
                        )}
                      {config?.key_policy_view &&
                        k.source === "console" &&
                        !k.deleted_at && (
                          <button
                            className="identity-link"
                            onClick={() => {
                              setSecret("");
                              setTagsTarget(k);
                            }}
                          >
                            Metadata tags
                          </button>
                        )}
                      {canAssignOwner &&
                        k.source === "console" &&
                        !k.deleted_at && (
                          <button
                            className="identity-link"
                            disabled={busy}
                            onClick={() => {
                              setSecret("");
                              setOwnerTarget(k);
                              setOwnerDraft(k.owner || null);
                            }}
                          >
                            Owner
                          </button>
                        )}
                      {attribution &&
                        config?.can_manage_keys &&
                        mayEditRequire(k.team) &&
                        k.source === "console" &&
                        !k.deleted_at && (
                          <button
                            className="identity-link"
                            aria-label={`Attribution of ${k.alias || k.id}`}
                            disabled={busy}
                            onClick={() => {
                              setSecret("");
                              setRequireTarget(k);
                              setRequireDraft({
                                end_user: !!k.require?.end_user,
                                tags: [...(k.require?.tags || [])],
                              });
                            }}
                          >
                            Attribution
                          </button>
                        )}
                      {config?.features.key_rotation &&
                        !k.deleted_at &&
                        k.source === "console" && (
                          <button
                            className="identity-link"
                            disabled={busy}
                            onClick={() => {
                              setSecret("");
                              setRotating(k);
                            }}
                          >
                            Credentials
                          </button>
                        )}
                      {config?.features.reversible_disable &&
                        config?.can_manage_keys &&
                        mayKeyAction(k.team, "keys:revoke") &&
                        k.source === "console" &&
                        !k.revoked_at &&
                        !k.deleted_at && (
                          <button
                            className="identity-link"
                            disabled={busy}
                            onClick={() =>
                              void setKeyDisabled(k.id, !k.disabled_at)
                            }
                          >
                            {k.disabled_at ? "Enable" : "Disable"}
                          </button>
                        )}
                    </RowMenu>
                    {config?.can_manage_keys &&
                      mayKeyAction(k.team, "keys:revoke") &&
                      k.source === "console" &&
                      !k.revoked_at &&
                      !k.deleted_at && (
                        <button
                          className="identity-link danger"
                          disabled={busy}
                          onClick={() => void revoke(k.id)}
                        >
                          Revoke
                        </button>
                      )}
                    {config?.can_manage_keys &&
                      mayKeyAction(k.team, "keys:delete") &&
                      k.source === "console" &&
                      config.features.key_deletion &&
                      !k.deleted_at && (
                        <button
                          className="identity-link danger"
                          disabled={busy}
                          onClick={() => void removeKey(k.id)}
                        >
                          Delete
                        </button>
                      )}
                  </span>
                </div>
              ))}
            </div>
          )}
          {paginated && bootstrapInvalidated && (
            <p className="identity-message" role="status">
              Declarative bootstrap inventory requires a fresh authorized
              configuration. Reload the console to refresh access.
            </p>
          )}
          {paginated &&
            !bootstrapInvalidated &&
            !inventory.error &&
            !inventory.loading &&
            config &&
            config.keys.length > 0 && (
              <section
                className="panel identity-form inventory-bootstrap"
                aria-label="Declarative bootstrap keys"
              >
                <div className="panel-head">
                  <h3>Declarative bootstrap keys</h3>
                  <span>
                    {config.keys.length} declared identities · separate from
                    managed inventory
                  </span>
                </div>
                <p>
                  Operator-owned YAML credentials. Managed inventory filters and
                  totals do not include these declarations.
                </p>
                <div className="identity-list">
                  {config.keys.map((key) => (
                    <div className="identity-row" key={key.id}>
                      <div>
                        <strong>{key.id}</strong>
                        <small>
                          {key.principal} · {key.kind}
                          {key.cache_only && " · cache-only"}
                          {key.cache_group && ` · group ${key.cache_group}`}
                        </small>
                      </div>
                      <span>
                        {key.team ? teamName(key.team) : "Unassigned"}
                        {ownership && (
                          <small className="owner-chip">
                            {ownerLabel(key.owner)}
                          </small>
                        )}
                      </span>
                      <span className="identity-scopes">
                        {key.scopes.join(", ")}
                        <small>Models: {key.allowed_models.join(", ")}</small>
                        <small>Expires: {key.expires_at || "Never"}</small>
                        <small>
                          {key.allowed_source_cidrs?.length
                            ? `${key.allowed_source_cidrs.length} source CIDR restriction${key.allowed_source_cidrs.length === 1 ? "" : "s"}`
                            : "No source restriction"}
                          {config.features.source_ip_controls
                            ? ""
                            : " · enforcement disabled"}
                        </small>
                      </span>
                      <span>
                        YAML declaration{" "}
                        <button
                          className="identity-link"
                          aria-label={`Source restrictions of ${key.id}`}
                          onClick={() => {
                            setSecret("");
                            setSourceTarget({
                              ...key,
                              alias: key.id,
                              source: "yaml",
                            });
                          }}
                        >
                          Source restrictions
                        </button>
                      </span>
                    </div>
                  ))}
                </div>
              </section>
            )}
          <JWTBindingsPanel
            config={config}
            csrf={csrf}
            keys={allKeys.filter((key) => !key.deleted_at)}
          />
        </>
      ) : (
        <p role="status">
          Key inventory is not granted to this role. Authorized key creation
          remains available; existing keys are not listed.
        </p>
      )}
      <div className="info-strip">
        <ShieldCheck size={18} /> YAML keys remain operator owned. Managed key
        secrets are never returned by the list API.
      </div>
    </>
  );
}

const memberKeyActionLabels = [
  ["keys:create", "Create keys"],
  ["keys:rotate", "Rotate keys"],
  ["keys:revoke", "Revoke keys"],
  ["keys:delete", "Delete keys"],
] as const;

export function TeamsPage({
  config,
  csrf,
}: {
  config: Config | null;
  csrf: string;
}) {
  const [detailID, setDetailID] = useState("");
  const [query, setQuery] = useState("");
  const [sourceFilter, setSourceFilter] = useState("");
  const [teamStatus, setTeamStatus] = useState("");
  const paginated =
    !!config?.features.identity_inventory && !!config?.features.team_management;
  const inventory = useIdentityInventory<Team & InventoryItem>({
    resource: "teams",
    enabled: paginated,
    accessKey: config ? inventoryAccessKey(config) : "",
  });
  const [teams, setTeams] = useState<Team[]>([]);
  const [name, setName] = useState("");
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [editID, setEditID] = useState("");
  const [editName, setEditName] = useState("");
  const [editVersion, setEditVersion] = useState(0);
  const [policyID, setPolicyID] = useState("");
  // The team whose request ceilings are open.
  const [ceilingTeam, setCeilingTeam] = useState<Team | null>(null);
  const [policyVersion, setPolicyVersion] = useState(0);
  const [policyModels, setPolicyModels] = useState<string[]>([]);
  const [policyScopes, setPolicyScopes] = useState<string[]>([]);
  // Key actions the team delegates to plain members.
  const [memberTeam, setMemberTeam] = useState("");
  const [memberActions, setMemberActions] = useState<string[]>([]);
  // Attribution every key of the team must declare; global admins
  // edit it on console teams, YAML teams take it from team_requirements.
  const attribution = !!config?.features.attribution_requirements;
  const [requireTeam, setRequireTeam] = useState<Team | null>(null);
  const [teamRequire, setTeamRequire] =
    useState<AttributionRequirement>(emptyRequirement());
  async function saveTeamRequire() {
    if (!requireTeam) return;
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/teams/${encodeURIComponent(requireTeam.id)}/require`,
        {
          method: "PUT",
          body: JSON.stringify({
            require: teamRequire,
            version: requireTeam.version,
          }),
        },
        csrf,
      );
      setMessage(
        `Every key of ${requireTeam.name} now requires ${requirementLabel(teamRequire)} from its next request, keys issued earlier included.`,
      );
      setRequireTeam(null);
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
      await refresh().catch(() => {});
    } finally {
      setBusy(false);
    }
  }
  const mayDelegate = (team: string) =>
    config?.admin_role === "admin" ||
    (config?.admin_role === "team_admin" &&
      (config.admin_team_ids || []).includes(team));
  async function openMemberPermissions(team: string) {
    setMessage("");
    try {
      const got = await api<{ member_permissions: string[] }>(
        `/teams/${encodeURIComponent(team)}/member-permissions`,
      );
      setMemberActions(got.member_permissions);
      setMemberTeam(team);
    } catch (e) {
      setMessage((e as Error).message);
    }
  }
  async function saveMemberPermissions() {
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/teams/${encodeURIComponent(memberTeam)}/member-permissions`,
        {
          method: "PUT",
          body: JSON.stringify({ member_permissions: memberActions }),
        },
        csrf,
      );
      setMessage("Member permissions saved");
      setMemberTeam("");
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  useEffect(() => {
    if (inventory.error) {
      setEditID("");
      setPolicyID("");
    }
  }, [inventory.error]);
  async function refresh() {
    if (paginated) {
      inventory.refresh();
      return;
    }
    const result = await api<{ data: Team[] }>("/teams");
    setTeams(result.data);
  }
  useEffect(() => {
    if (config?.features.team_management)
      void refresh().catch((e) => setMessage(e.message));
  }, [config?.features.team_management, paginated]);
  async function create() {
    setBusy(true);
    setMessage("");
    try {
      const created = await api<Team>(
        "/teams",
        { method: "POST", body: JSON.stringify({ name }) },
        csrf,
      );
      setName("");
      setMessage(`Team created with ID ${created.id}`);
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function removeTeam(id: string) {
    if (
      !window.confirm(
        `Delete ${id}? All active managed keys in this team will be revoked. Usage history remains.`,
      )
    )
      return;
    setBusy(true);
    setMessage("");
    try {
      await api(`/teams/${encodeURIComponent(id)}`, { method: "DELETE" }, csrf);
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function setTeamDisabled(id: string, disabled: boolean) {
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/teams/${encodeURIComponent(id)}/${disabled ? "disable" : "enable"}`,
        { method: "POST" },
        csrf,
      );
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  function beginEdit(team: Team) {
    setPolicyID("");
    setEditID(team.id);
    setEditName(team.name);
    setEditVersion(team.version);
    setMessage("");
  }
  function beginPolicy(team: Team) {
    setEditID("");
    setPolicyID(team.id);
    setPolicyVersion(team.version);
    setPolicyModels(team.policy?.allowed_models || []);
    setPolicyScopes(team.policy?.scopes || []);
    setMessage("");
  }
  async function savePolicy() {
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/teams/${encodeURIComponent(policyID)}/policy`,
        {
          method: "PUT",
          body: JSON.stringify({
            version: policyVersion,
            allowed_models: policyModels,
            scopes: policyScopes,
          }),
        },
        csrf,
      );
      setPolicyID("");
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
      await refresh().catch(() => {});
    } finally {
      setBusy(false);
    }
  }
  async function revertPolicy(team: Team) {
    if (
      !window.confirm(
        `Revert policy for ${team.id}? YAML policy will apply, or access will be denied if none exists.`,
      )
    )
      return;
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/teams/${encodeURIComponent(team.id)}/policy`,
        { method: "DELETE", body: JSON.stringify({ version: team.version }) },
        csrf,
      );
      setPolicyID("");
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
      await refresh().catch(() => {});
    } finally {
      setBusy(false);
    }
  }
  async function saveEdit() {
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/teams/${encodeURIComponent(editID)}`,
        {
          method: "PUT",
          body: JSON.stringify({ name: editName, version: editVersion }),
        },
        csrf,
      );
      setEditID("");
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
      await refresh().catch(() => {});
    } finally {
      setBusy(false);
    }
  }
  const filteredTeams: (Team & InventoryItem)[] = paginated
    ? inventory.items
    : teams.filter(
        (t) =>
          matchesSearch(
            query,
            t.id,
            t.name,
            t.policy?.allowed_models,
            t.policy?.scopes,
          ) &&
          (!sourceFilter || t.source === sourceFilter),
      );
  if (
    detailID &&
    config?.features.identity_details &&
    config.features.identity_inventory
  )
    return (
      <IdentityDetailView
        resource="teams"
        onInvalidated={() => {
          inventory.refresh();
          setEditID("");
          setPolicyID("");
        }}
        id={detailID}
        config={config}
        onBack={() => setDetailID("")}
      />
    );
  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">SECURITY / OWNERSHIP</div>
          <h1>Teams</h1>
          <p>Group API credentials and filter request activity by team.</p>
        </div>
        <span className="count-pill">
          {paginated ? inventory.total : teams.length}{" "}
          {paginated ? "matching teams" : "loaded teams"}
        </span>
      </div>
      <Message value={message} />
      {ceilingTeam && config?.features.request_ceilings && (
        <RequestCeilingPanel
          key={ceilingTeam.id}
          path={`/teams/${encodeURIComponent(ceilingTeam.id)}/request-ceiling`}
          title={ceilingTeam.name}
          csrf={csrf}
          canEdit={can(config, "teams:manage")}
          models={(config.models || []).map((m) => m.id)}
          onClose={() => setCeilingTeam(null)}
        />
      )}
      {!config?.features.team_management ? (
        <Empty label="Team management is disabled by configuration" />
      ) : (
        <>
          {config.can_manage && (
            <div className="panel identity-form">
              <div className="panel-head">
                <h3>Create team</h3>
                <Users size={19} />
              </div>
              <div className="identity-grid">
                <label>
                  Display name
                  <input
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                    placeholder="Platform"
                    maxLength={128}
                  />
                </label>
              </div>
              <div className="identity-form-foot">
                <span>
                  A unique team ID is generated by PostgreSQL and appears in
                  keys, logs and analytics.
                </span>
                <button
                  className="identity-button primary"
                  disabled={busy || !name.trim()}
                  onClick={() => void create()}
                >
                  <Plus size={15} /> Create team
                </button>
              </div>
            </div>
          )}
          <ListToolbar
            label="Teams"
            query={query}
            onQuery={setQuery}
            count={filteredTeams.length}
            total={paginated ? inventory.total : teams.length}
            maxLength={paginated ? 128 : undefined}
            onApply={
              paginated
                ? () =>
                    inventory.apply({
                      search: query,
                      source: sourceFilter,
                      status: teamStatus,
                    })
                : undefined
            }
            onReset={() => {
              setQuery("");
              setSourceFilter("");
              setTeamStatus("");
              if (paginated) inventory.apply({});
            }}
          >
            <select
              aria-label="Team source"
              value={sourceFilter}
              onChange={(e) => setSourceFilter(e.target.value)}
            >
              <option value="">All sources</option>
              <option value="yaml">YAML</option>
              <option value="console">Console</option>
            </select>
            {paginated &&
              !["user", "team_admin", "team_viewer"].includes(
                config.admin_role,
              ) && (
                <select
                  aria-label="Team status"
                  value={teamStatus}
                  onChange={(e) => setTeamStatus(e.target.value)}
                >
                  <option value="">Active teams</option>
                  <option value="deleted">Deleted teams</option>
                </select>
              )}
          </ListToolbar>
          {paginated ? (
            <InventoryNotice inventory={inventory} label="Teams" />
          ) : (
            <p className="muted">
              Filters cover only loaded teams; the legacy API is capped at 500
              records.
            </p>
          )}
          {!filteredTeams.length && !inventory.loading && !inventory.error && (
            <Empty label="No teams match these filters" />
          )}
          <div className="catalog-grid">
            {filteredTeams.map((t) => (
              <div className="panel catalog-card" key={t.id}>
                <span className="catalog-glyph">
                  <Users size={20} />
                </span>
                <h3>
                  {config?.features.identity_details &&
                  config.features.identity_inventory ? (
                    <button
                      className="identity-link"
                      aria-label={`View team ${t.name}`}
                      onClick={() => setDetailID(t.id)}
                    >
                      {t.name}
                    </button>
                  ) : (
                    t.name
                  )}
                </h3>
                <p>{t.id}</p>
                {t.deleted_at && (
                  <span className="status-off">
                    Deleted · historical record
                  </span>
                )}
                {config.features.team_policy_enforcement && t.policy && (
                  <p>
                    Access policy · {t.policy.source} ·{" "}
                    {t.policy.allowed_models.length} models ·{" "}
                    {t.policy.scopes.length} scopes
                  </p>
                )}
                {attribution &&
                  (!requirementEmpty(t.require) ||
                    !requirementEmpty(t.yaml_require)) && (
                    <p>
                      Requires{" "}
                      {!requirementEmpty(t.require) &&
                        `${requirementLabel(t.require)} (console)`}
                      {!requirementEmpty(t.require) &&
                        !requirementEmpty(t.yaml_require) &&
                        " and "}
                      {!requirementEmpty(t.yaml_require) &&
                        `${requirementLabel(t.yaml_require)} (YAML)`}{" "}
                      on every key
                    </p>
                  )}
                <div className="catalog-foot">
                  {t.source === "yaml"
                    ? "Declared from YAML key"
                    : "Created in console"}
                  {config?.can_manage &&
                    !t.deleted_at &&
                    t.source === "console" && (
                      <button
                        className="identity-link"
                        disabled={busy}
                        onClick={() => beginEdit(t)}
                      >
                        Edit name
                      </button>
                    )}
                  {config?.can_manage &&
                    !t.deleted_at &&
                    t.source === "console" &&
                    config.features.reversible_disable && (
                      <button
                        className="identity-link"
                        disabled={busy}
                        onClick={() =>
                          void setTeamDisabled(t.id, !t.disabled_at)
                        }
                      >
                        {t.disabled_at ? "Enable team" : "Disable team"}
                      </button>
                    )}
                  {config?.can_manage &&
                    !t.deleted_at &&
                    t.source === "console" &&
                    config.features.team_deletion && (
                      <button
                        className="identity-link danger"
                        disabled={busy}
                        onClick={() => void removeTeam(t.id)}
                      >
                        Delete team
                      </button>
                    )}
                  {config?.can_manage &&
                    !t.deleted_at &&
                    config.features.team_policy_management && (
                      <button
                        className="identity-link"
                        disabled={busy}
                        onClick={() => beginPolicy(t)}
                      >
                        Edit access
                      </button>
                    )}
                  {!t.deleted_at && config?.features.request_ceilings && (
                    <button
                      className="identity-link"
                      aria-label={`Request ceilings of ${t.name}`}
                      onClick={() => setCeilingTeam(t)}
                    >
                      Request ceilings
                    </button>
                  )}
                  {config?.can_manage &&
                    !t.deleted_at &&
                    config.features.team_policy_management &&
                    t.policy?.source === "console" && (
                      <button
                        className="identity-link"
                        disabled={busy}
                        onClick={() => void revertPolicy(t)}
                      >
                        Revert policy
                      </button>
                    )}
                  {attribution &&
                    config.admin_role === "admin" &&
                    !t.deleted_at &&
                    t.source === "console" && (
                      <button
                        className="identity-link"
                        aria-label={`Attribution of ${t.name}`}
                        disabled={busy}
                        onClick={() => {
                          setRequireTeam(t);
                          setTeamRequire({
                            end_user: !!t.require?.end_user,
                            tags: [...(t.require?.tags || [])],
                          });
                        }}
                      >
                        Attribution
                      </button>
                    )}
                  {!t.deleted_at && mayDelegate(t.id) && (
                    <button
                      className="identity-link"
                      aria-label={`Member permissions of ${t.name}`}
                      disabled={busy}
                      onClick={() => void openMemberPermissions(t.id)}
                    >
                      Member permissions
                    </button>
                  )}
                </div>
                {requireTeam?.id === t.id && (
                  <div
                    className="identity-form"
                    aria-label={`Attribution form ${t.name}`}
                  >
                    <p>
                      Binds every key of this team, keys issued before the
                      change included. A key&apos;s own requirement only adds to
                      it.
                    </p>
                    <RequireFields
                      label="Attribution every request must declare"
                      value={teamRequire}
                      onChange={setTeamRequire}
                      config={config}
                    />
                    <div className="identity-form-foot">
                      <button
                        className="identity-button"
                        onClick={() => setRequireTeam(null)}
                      >
                        Cancel
                      </button>
                      <button
                        className="identity-button primary"
                        disabled={busy}
                        onClick={() => void saveTeamRequire()}
                      >
                        Save attribution
                      </button>
                    </div>
                  </div>
                )}
                {memberTeam === t.id && (
                  <div
                    className="identity-form"
                    aria-label={`Member permissions form ${t.name}`}
                  >
                    <p>
                      Key actions plain members of this team may take on its
                      keys, with a team administrator's limits. Reading keys,
                      usage and logs is always allowed.
                    </p>
                    <div className="identity-checks">
                      {memberKeyActionLabels.map(([action, label]) => (
                        <label key={action}>
                          <input
                            type="checkbox"
                            checked={memberActions.includes(action)}
                            onChange={(e) =>
                              setMemberActions(
                                e.target.checked
                                  ? [...memberActions, action]
                                  : memberActions.filter((a) => a !== action),
                              )
                            }
                          />
                          {label}
                        </label>
                      ))}
                    </div>
                    <div className="identity-form-foot">
                      <button
                        className="identity-button"
                        onClick={() => setMemberTeam("")}
                      >
                        Cancel
                      </button>
                      <button
                        className="identity-button primary"
                        disabled={busy}
                        onClick={() => void saveMemberPermissions()}
                      >
                        Save member permissions
                      </button>
                    </div>
                  </div>
                )}
                {policyID === t.id && (
                  <div className="identity-form">
                    <p>
                      Policy is a ceiling for every key in this team. Empty
                      lists deny access. Only the global administrator can
                      change it.
                    </p>
                    <div className="identity-field-title">Allowed models</div>
                    <div className="identity-checks">
                      {config.models
                        .filter((m) => !m.disabled)
                        .map((m) => (
                          <label key={m.id}>
                            <input
                              type="checkbox"
                              checked={policyModels.includes(m.id)}
                              onChange={(e) =>
                                setPolicyModels((old) =>
                                  e.target.checked
                                    ? [...old, m.id]
                                    : old.filter((id) => id !== m.id),
                                )
                              }
                            />
                            {m.id}
                          </label>
                        ))}
                    </div>
                    <div className="identity-field-title">Allowed routes</div>
                    <div className="identity-checks">
                      {keyRouteScopes(config).map((route) => (
                        <label key={route.scope}>
                          <input
                            type="checkbox"
                            checked={policyScopes.includes(route.scope)}
                            onChange={(e) =>
                              setPolicyScopes((old) =>
                                e.target.checked
                                  ? [...old, route.scope]
                                  : old.filter(
                                      (scope) => scope !== route.scope,
                                    ),
                              )
                            }
                          />
                          {route.label} <code>{route.scope}</code>
                        </label>
                      ))}
                      {config.features.mcp_registry && (
                        <label>
                          <input
                            type="checkbox"
                            checked={policyScopes.includes("mcp:read")}
                            onChange={(e) =>
                              setPolicyScopes((old) =>
                                e.target.checked
                                  ? [...old, "mcp:read"]
                                  : old.filter(
                                      (scope) =>
                                        scope !== "mcp:read" &&
                                        scope !== "mcp:execute",
                                    ),
                              )
                            }
                          />
                          MCP registry <code>mcp:read</code>
                        </label>
                      )}
                      {config.features.mcp_execution && (
                        <label>
                          <input
                            type="checkbox"
                            checked={policyScopes.includes("mcp:execute")}
                            disabled={!policyScopes.includes("mcp:read")}
                            onChange={(e) =>
                              setPolicyScopes((old) =>
                                e.target.checked
                                  ? [...old, "mcp:execute"]
                                  : old.filter(
                                      (scope) => scope !== "mcp:execute",
                                    ),
                              )
                            }
                          />
                          MCP tool execution <code>mcp:execute</code>
                        </label>
                      )}
                    </div>
                    <div className="identity-actions">
                      <button
                        className="identity-button primary"
                        disabled={busy}
                        onClick={() => void savePolicy()}
                      >
                        Save access policy
                      </button>
                      <button
                        className="identity-button"
                        onClick={() => setPolicyID("")}
                      >
                        Cancel
                      </button>
                    </div>
                  </div>
                )}
                {editID === t.id && (
                  <div className="identity-grid">
                    <label>
                      Team name
                      <input
                        value={editName}
                        maxLength={128}
                        onChange={(e) => setEditName(e.target.value)}
                      />
                    </label>
                    <div className="identity-actions">
                      <button
                        className="identity-button primary"
                        disabled={
                          busy ||
                          editName.trim().length < 2 ||
                          editName.trim() === t.name
                        }
                        onClick={() => void saveEdit()}
                      >
                        Save name
                      </button>
                      <button
                        className="identity-button"
                        onClick={() => setEditID("")}
                      >
                        Cancel
                      </button>
                    </div>
                  </div>
                )}
              </div>
            ))}
          </div>
        </>
      )}
      <div className="info-strip">
        <ShieldCheck size={18} /> Team policies cap model and route access for
        every key. A team without a policy is denied while enforcement is
        enabled.
      </div>
    </>
  );
}
