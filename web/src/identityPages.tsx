import { useAccessColumns, useAccessSelection } from "./AccessListTools";
import "./accessControl.css";
import { PageTitle } from "./PageTitle";
import { canCreateTeam, canEditTeamPolicy } from "./PlaygroundTeamSetup";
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
import React, { Fragment, useEffect, useMemo, useRef, useState } from "react";
import {
  Copy,
  KeyRound,
  Plus,
  ShieldCheck,
  SquareTerminal,
  X,
} from "lucide-react";
import { ClientConnectDialog } from "./ClientConnectDialog";
import { KeyUsageSnippets } from "./KeyUsageSnippets";
import { Help, More } from "./Help";
import { KeyDetail, KeySettingRow, type KeyDetailTab } from "./KeyDetail";
import {
  canCreateKeyBudget,
  canCreateKeyRate,
  keyBudgetAmountValid,
  keyBudgetPeriods,
  saveKeyLimit,
  type KeyLimit,
} from "./keyLimitPolicies";
import { budgetPeriodLabel } from "./QuotaCalendar";
import type { QuotaBudgetPeriod } from "./QuotaTypes";
import { legacyRateBounds, rateDefinition } from "./ratePolicyState";
import {
  can,
  api,
  type Config,
  type ConsoleUser,
  type KeyOwner,
  type ManagedKey,
  type Page,
  type Team,
  type Workload,
} from "./api";
import { OwnerFields, ownerLabel, useOwnerDirectory } from "./WorkloadsPage";
import { useKeyLookup, type Project } from "./keyOwnership";
import { Modal } from "./Modal";
import type { Organization } from "./OrganizationsPage";
import {
  revokeManagedKey,
  VirtualKeyList,
  virtualKeyStatus,
} from "./VirtualKeyList";
import { ListToolbar } from "./ListToolbar";
import { matchesSearch } from "./listFilters";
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
import { parseKeyTagsDraft, keyTagsDraft } from "./keyMetadata";
import { keyExpiryInput, neverKeyExpiry } from "./keyExpiry";
import { keyRouteScopes } from "./keyRouteScopes";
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

const keyOwnerChoices = [
  ["me", "Me"],
  ["user", "Another user"],
  ["service", "Service account"],
  ["workload", "Workload or agent"],
] as const;
type KeyOwnerChoice = (typeof keyOwnerChoices)[number][0];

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

// #/keys?key=<id>[&tab=usage] opens one key; #/keys?new=1 opens the create
// form (the Home page's "Create virtual key").
function keysHashParams(): URLSearchParams {
  const hash = window.location.hash;
  return new URLSearchParams(
    hash.startsWith("#/keys?") ? hash.slice("#/keys?".length) : "",
  );
}
const keyFilterNames = [
  "q",
  "team",
  "organization",
  "project",
  "owner",
  "creator",
  "status",
  "kind",
  "source",
  "model",
] as const;
type KeyFilter = (typeof keyFilterNames)[number];
type KeyFilters = Record<KeyFilter, string>;

function keyFiltersFromHash(): KeyFilters {
  const params = keysHashParams();
  return {
    q: (params.get("q") ?? "").slice(0, 128),
    team: (params.get("team") ?? "").slice(0, 128),
    organization: (params.get("organization") ?? "").slice(0, 128),
    project: (params.get("project") ?? "").slice(0, 128),
    owner: (params.get("owner") ?? "").slice(0, 128),
    creator: (params.get("creator") ?? "").slice(0, 128),
    status: (params.get("status") ?? "").toLowerCase(),
    kind: params.get("kind") ?? "",
    source: params.get("source") ?? "",
    model: params.get("model") ?? "",
  };
}
function inventoryKeyFilters(filters: KeyFilters) {
  return {
    search: filters.q,
    team_id: filters.team,
    organization_id: filters.organization,
    project_id: filters.project,
    owner_id: filters.owner,
    created_by: filters.creator,
    status: filters.status,
    kind: filters.kind,
  };
}
function setKeysHash(params: Record<string, string>, replace = false) {
  const query = new URLSearchParams(
    Object.entries(params).filter(([, value]) => value),
  );
  const next = "#/keys" + (query.size ? "?" + query : "");
  if (window.location.hash !== next) {
    if (replace) window.history.replaceState(null, "", next);
    else window.history.pushState(null, "", next);
  }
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
    config?.admin_organization_id,
    config?.admin_role,
    config?.custom_role_id,
    [...(config?.permissions || [])].sort(),
    [...(config?.viewer_team_ids || [])].sort(),
    [...(config?.admin_team_ids || [])].sort(),
    config?.member_key_actions,
    config?.feature_access,
    config?.features.source_ip_controls,
    config?.features.key_policies,
    config?.features.key_metadata_tags,
    config?.features.scheduled_key_rotation,
    config?.key_metadata_access,
    config?.scheduled_rotation_access,
    config?.key_policy_view,
    config?.license,
    config?.features.identity_management,
    config?.features.identity_inventory,
    config?.features.identity_ownership,
    config?.features.console_users,
    config?.features.quota_management,
    csrf,
  ]);
  useEffect(() => {
    setEditingKey(null);
    setOrganization("");
    setReason("");
    setSourceTarget(null);
    setSourceDraft("");
    setTagsDraft("");
    setExpiry(neverKeyExpiry());
    setTagsTarget(null);
    setRotating(null);
    setSecret("");
    setFailedLimits(null);
    setSavingLimits(false);
    setBudgetAmount("");
    setBudgetPeriod("month");
    setKeyRPM("");
    setProjectID("");
    setOwnerChoice(null);
    setOwnerID("");
    setOwnerSearch("");
    setWorkloadOffset(0);
    setBusy(false);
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
  // The key open in the detail view, and its tab, follow the URL so a key
  // can be linked and Back returns to the list.
  const [openKeyID, setOpenKeyID] = useState(
    () => keysHashParams().get("key") || "",
  );
  const [detailTab, setDetailTab] = useState<KeyDetailTab>(
    () => (keysHashParams().get("tab") as KeyDetailTab) || "overview",
  );
  const [filters, setFilters] = useState(keyFiltersFromHash);
  const [draftFilters, setDraftFilters] = useState(filters);
  const [search, setSearch] = useState(filters.q);
  const paginated =
    !!config?.features.identity_inventory &&
    !!config?.features.identity_management;
  // The paged endpoint cannot filter models or return YAML keys. Use the
  // authorized bounded list when the user explicitly filters either one.
  const boundedList =
    paginated &&
    (filters.source === "yaml" ||
      (!!filters.model && filters.status !== "deleted"));
  const inventory = useIdentityInventory<ManagedKey & InventoryItem>({
    resource: "keys",
    enabled: paginated && canReadKeys,
    accessKey: sourceAuthority,
    initialFilters: inventoryKeyFilters(filters),
  });
  useEffect(() => {
    const onPop = () => {
      const params = keysHashParams();
      const next = keyFiltersFromHash();
      setOpenKeyID(params.get("key") || "");
      setDetailTab((params.get("tab") as KeyDetailTab) || "overview");
      setCreating(params.get("new") === "1");
      setDraftFilters(next);
      setFilters((current) =>
        keyFilterNames.every((name) => next[name] === current[name])
          ? current
          : next,
      );
    };
    window.addEventListener("popstate", onPop);
    window.addEventListener("hashchange", onPop);
    return () => {
      window.removeEventListener("popstate", onPop);
      window.removeEventListener("hashchange", onPop);
    };
  }, []);
  const appliedInventory = useRef(JSON.stringify(inventoryKeyFilters(filters)));
  useEffect(() => {
    if (!paginated) return;
    const values = inventoryKeyFilters(filters);
    const signature = JSON.stringify(values);
    if (signature !== appliedInventory.current) {
      appliedInventory.current = signature;
      inventory.apply(values);
    }
  }, [paginated, filters]);
  useEffect(() => {
    if (paginated) return;
    const timer = window.setTimeout(() => setSearch(filters.q), 200);
    return () => window.clearTimeout(timer);
  }, [filters.q, paginated]);
  function applyFilters(next: KeyFilters, replace = false) {
    setDraftFilters(next);
    setFilters(next);
    if (paginated) {
      const values = inventoryKeyFilters(next);
      appliedInventory.current = JSON.stringify(values);
      inventory.apply(values);
    }
    const creatingParam = keysHashParams().get("new");
    setKeysHash({ ...next, new: creatingParam || "" }, replace);
  }
  function filterBy(name: KeyFilter, value: string) {
    const next = { ...draftFilters, [name]: value };
    if (paginated) setDraftFilters(next);
    else applyFilters(next, name === "q");
  }
  function closeKeyEditors() {
    setSourceTarget(null);
    setCeilingKey(null);
    setKeySetting(null);
    setTagsTarget(null);
    setOwnerTarget(null);
    setRequireTarget(null);
    setRotating(null);
  }
  function openKey(id: string, tab: KeyDetailTab = "overview") {
    closeKeyEditors();
    setSecret("");
    setCreating(false);
    setOpenKeyID(id);
    setDetailTab(tab);
    setKeysHash({ ...filters, key: id, tab: tab === "overview" ? "" : tab });
  }
  function closeKey() {
    closeKeyEditors();
    setOpenKeyID("");
    setKeysHash(filters);
  }
  if (config && paginated && inventory.error)
    invalidBootstrapSnapshots.add(config);
  const bootstrapInvalidated =
    !!config && invalidBootstrapSnapshots.has(config);
  const [keySnapshot, setKeySnapshot] = useState<{
    scope: string;
    rows: ManagedKey[];
  }>();
  const keyRead = useRef(0);
  const [teamSnapshot, setTeamSnapshot] = useState<{
    scope: string;
    rows: Team[];
    complete: boolean;
  }>();
  const currentTeams =
    canReadTeams && teamSnapshot?.scope === sourceAuthority
      ? teamSnapshot
      : undefined;
  const teams = currentTeams?.rows ?? [];
  const teamsLoaded = currentTeams?.complete ?? false;
  // Rows show the team name the filter shows; a team the list does not hold keeps its ID.
  const teamName = (id: string) => teams.find((t) => t.id === id)?.name || id;
  const [busy, setBusy] = useState(false);
  const [creating, setCreating] = useState(
    () => keysHashParams().get("new") === "1",
  );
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
  const [ownerChoice, setOwnerChoice] = useState<KeyOwnerChoice | null>(null);
  const [ownerID, setOwnerID] = useState("");
  const [ownerSearch, setOwnerSearch] = useState("");
  const [workloadSearch, setWorkloadSearch] = useState("");
  const [workloadOffset, setWorkloadOffset] = useState(0);
  const [projectID, setProjectID] = useState("");
  const [limitsRevision, setLimitsRevision] = useState(0);
  const [editingKey, setEditingKey] = useState<ManagedKey | null>(null);
  const [organization, setOrganization] = useState("");
  const [reason, setReason] = useState("");
  const [budgetAmount, setBudgetAmount] = useState("");
  const [budgetPeriod, setBudgetPeriod] = useState<QuotaBudgetPeriod>("month");
  const [keyRPM, setKeyRPM] = useState("");
  const [failedLimits, setFailedLimits] = useState<{
    keyID: string;
    generation: number;
    items: { limit: KeyLimit; error: string }[];
  } | null>(null);
  const [savingLimits, setSavingLimits] = useState(false);
  const limitWrite = useRef<AbortController | null>(null);
  const budgetOffered = canCreateKeyBudget(config);
  const rateOffered = canCreateKeyRate(config);
  const periods = config && budgetOffered ? keyBudgetPeriods(config) : [];
  const rpmMax = legacyRateBounds(
    rateDefinition(configParameterCatalog(config)),
  ).rpm.maximum;
  const currentLimits = useRef({ periods, rateOffered });
  currentLimits.current = { periods, rateOffered };
  const canSaveLimit = (limit: KeyLimit) =>
    limit.kind === "spending"
      ? currentLimits.current.periods.includes(limit.period)
      : currentLimits.current.rateOffered;
  const invalidBudget =
    budgetOffered &&
    budgetAmount.trim() !== "" &&
    (!keyBudgetAmountValid(budgetAmount.trim()) ||
      !periods.includes(budgetPeriod));
  const invalidRPM =
    rateOffered &&
    keyRPM.trim() !== "" &&
    (!/^\d+$/.test(keyRPM.trim()) ||
      Number(keyRPM) < 1 ||
      Number(keyRPM) > rpmMax);
  const limitAccess = JSON.stringify([sourceAuthority, periods, rateOffered]);
  useEffect(() => () => limitWrite.current?.abort(), [limitAccess]);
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
      setOwnerTarget(null);
      setOwnerDraft(null);
      setRequireTarget(null);
      setBusy(false);
    }
  }, [allowed]);
  const editDirectory = useOwnerDirectory(config, ownerTarget?.team || "");
  const canChooseOwner = canAssignOwner && can(config, "ownership:manage");
  const canChooseWorkload = canChooseOwner && can(config, "workloads:read");
  const selfID = config?.admin_user_id;
  const hasUserOwner = ownership && !!selfID && selfID !== "bootstrap_admin";
  const ownerChoices = keyOwnerChoices.filter(([choice]) => {
    if (choice === "me") return ownership && !!selfID;
    if (choice === "service")
      return canChooseWorkload || !ownership || !!editingKey;
    if (!canChooseOwner) return false;
    if (choice === "user")
      return !!config?.features.console_users && can(config, "users:manage");
    return canChooseWorkload;
  });
  const defaultOwnerChoice = ownerChoices.some(([choice]) => choice === "me")
    ? "me"
    : "service";
  const selectedOwnerChoice = ownerChoices.some(
    ([choice]) => choice === ownerChoice,
  )
    ? ownerChoice
    : defaultOwnerChoice;
  const pickingUser = selectedOwnerChoice === "user";
  const pickingService =
    !editingKey && selectedOwnerChoice === "service" && canChooseWorkload;
  const pickingWorkload = selectedOwnerChoice === "workload" || pickingService;
  const searchTooLong =
    pickingWorkload &&
    new TextEncoder().encode(ownerSearch.trim()).length > 128;
  useEffect(() => {
    if (!pickingWorkload) return;
    const timer = setTimeout(() => setWorkloadSearch(ownerSearch.trim()), 200);
    return () => clearTimeout(timer);
  }, [pickingWorkload, ownerSearch]);
  const kind =
    selectedOwnerChoice === "service" ||
    (selectedOwnerChoice === "me" && !hasUserOwner)
      ? "service_account"
      : "virtual";
  const userLookup = useKeyLookup<{ data: ConsoleUser[] }>(
    creating && team && selectedOwnerChoice === "user" ? "/users" : "",
    sourceAuthority,
  );
  const teamUsers = (userLookup?.data?.data || []).filter(
    (u) =>
      !u.disabled_at &&
      u.approval !== "pending" &&
      u.approval !== "rejected" &&
      (u.team_ids.includes(team) ||
        (!u.organization_id &&
          ["admin", "viewer", "operator"].includes(u.role))),
  );
  const workloadLookup = useKeyLookup<{ items: Workload[]; total: number }>(
    creating &&
      team &&
      pickingWorkload &&
      !searchTooLong &&
      workloadSearch === ownerSearch.trim()
      ? `/workloads?status=active&limit=100&offset=${workloadOffset}&team=${encodeURIComponent(team)}${workloadSearch ? `&search=${encodeURIComponent(workloadSearch)}` : ""}`
      : "",
    sourceAuthority,
  );
  const workloads = (workloadLookup?.data?.items || []).filter(
    (w) => w.team === team && !w.disabled,
  );
  const ownerLookup = pickingUser ? userLookup : workloadLookup;
  const availableOwners = pickingUser
    ? teamUsers.filter((u) => u.id !== config?.admin_user_id)
    : workloads;
  const existingOwner = editingKey?.owner;
  const ownerOptions =
    existingOwner &&
    existingOwner.kind === selectedOwnerChoice &&
    !availableOwners.some((option) => option.id === existingOwner.id)
      ? [
          ...availableOwners,
          {
            id: existingOwner.id,
            name: editingKey?.owner_name || "Current owner",
          },
        ]
      : availableOwners;
  const workloadTotal = workloadLookup?.data?.total ?? 0;
  const hasMoreWorkloads = workloadOffset + 100 < workloadTotal;
  const chosenOwnerID = ownerOptions.some((option) => option.id === ownerID)
    ? ownerID
    : ownerOptions.length === 1 &&
        (pickingUser || (!workloadSearch && workloadTotal === 1))
      ? ownerOptions[0].id
      : "";
  const owner: KeyOwner | undefined =
    selectedOwnerChoice === "me" && hasUserOwner && selfID
      ? { kind: "user", id: selfID }
      : chosenOwnerID && (pickingUser || pickingWorkload)
        ? { kind: pickingUser ? "user" : "workload", id: chosenOwnerID }
        : undefined;
  const projectLookup = useKeyLookup<{ items: Project[] }>(
    canReadKeys && config?.features.identity_management ? "/projects" : "",
    sourceAuthority,
  );
  const organizationLookup = useKeyLookup<{ data: Organization[] }>(
    !config?.admin_organization_id &&
      can(config, "organizations:read") &&
      config?.features.organizations
      ? "/organizations"
      : "",
    sourceAuthority,
  );
  const ownOrganization = useKeyLookup<{ organization: Organization }>(
    creating &&
      canReadTeams &&
      config?.admin_organization_id &&
      config.features.organizations
      ? "/organization"
      : "",
    sourceAuthority,
  )?.data?.organization;
  const organizations = organizationLookup?.data?.data || [];
  const selectedTeam = teams.find((item) => item.id === team);
  const selectedOrganization =
    editingKey?.organization_id ||
    organization ||
    selectedTeam?.organization_id ||
    config?.admin_organization_id ||
    (organizations.length === 1 ? organizations[0].id : "");
  const projects = (projectLookup?.data?.items || []).filter(
    (account) => account.team_id === team && !account.disabled,
  );
  const projectReady =
    !projectID ||
    projects.some((project) => project.id === projectID) ||
    editingKey?.project_id === projectID;
  const reasonValid = new TextEncoder().encode(reason).length <= 512;
  const effectivePrincipal = pickingService
    ? chosenOwnerID
    : principal.trim() || alias.trim();
  const missingOwner =
    (kind === "virtual" && !owner) || (pickingService && !chosenOwnerID);
  const ownerLabels = pickingUser
    ? { select: "Owner user", search: "Find users" }
    : pickingService
      ? { select: "Owner service account", search: "Find service accounts" }
      : { select: "Owner workload", search: "Find workloads" };
  const visibleOwners = ownerOptions.filter(
    (item) =>
      item.id === chosenOwnerID || matchesSearch(ownerSearch, item.name),
  );
  // The only team a person may issue in is preselected (web/AGENTS.md,
  // "Sensible defaults fill the form").
  const creatableTeams = teams.filter(
    (t) =>
      !t.disabled_at &&
      (!selectedOrganization ||
        (t.organization_id || "org_default") === selectedOrganization) &&
      (!issuableTeams || issuableTeams.includes(t.id)),
  );
  const onlyCreatableTeam =
    creatableTeams.length === 1 ? creatableTeams[0].id : "";
  useEffect(() => {
    if (creating && !team && !paginated && onlyCreatableTeam)
      setTeam(onlyCreatableTeam);
  }, [creating, team, paginated, onlyCreatableTeam]);
  const selectedPolicy = selectedTeam?.policy;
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
  async function refresh(refreshInventory = true) {
    if (!config?.features.identity_management) return;
    const scope = sourceAuthority;
    setModels((old) =>
      old.length
        ? old
        : config.models.filter((x) => !x.disabled).map((x) => x.id),
    );
    const loadKeys = async () => {
      if (!canReadKeys) return;
      if (paginated && refreshInventory) inventory.refresh();
      if (paginated && !boundedList) return;
      const current = ++keyRead.current;
      const publish = () =>
        authority.current.scope === scope && keyRead.current === current;
      try {
        const k = await api<{ data: ManagedKey[] }>("/keys");
        if (!Array.isArray(k.data)) throw new Error("Invalid key inventory");
        if (publish()) setKeySnapshot({ scope, rows: k.data });
      } catch (error) {
        if (publish()) {
          if (
            config &&
            [401, 403].includes((error as { status?: number }).status || 0)
          )
            invalidBootstrapSnapshots.add(config);
          setKeySnapshot(undefined);
          setMessage(
            "Key inventory unavailable. Reload to review current keys.",
          );
        }
      }
    };
    const loadTeams = async () => {
      if (paginated || !canReadTeams) return;
      try {
        const t = await api<{ data: Team[] }>("/teams");
        if (authority.current.scope === scope) {
          setTeamSnapshot({ scope, rows: t.data, complete: true });
        }
      } catch {
        if (authority.current.scope === scope) {
          setTeamSnapshot(undefined);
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
    void refresh(false).catch((e) => setMessage(e.message));
  }, [
    config?.features.identity_management,
    paginated,
    sourceAuthority,
    boundedList,
  ]);
  async function saveLimits(
    keyID: string,
    limits: KeyLimit[],
    generation: number,
  ) {
    if (!limits.length || authority.current.generation !== generation) return;
    limitWrite.current?.abort();
    const controller = new AbortController();
    limitWrite.current = controller;
    setSavingLimits(true);
    const active = () => authority.current.generation === generation;
    const items: NonNullable<typeof failedLimits>["items"] = [];
    for (const limit of limits) {
      if (!active()) return;
      try {
        if (!canSaveLimit(limit))
          throw new Error("This limit is unavailable for editing.");
        await saveKeyLimit(
          keyID,
          limit,
          csrf,
          controller.signal,
          config?.admin_organization_id,
        );
      } catch (e) {
        items.push({
          limit,
          error: controller.signal.aborted
            ? "Access or feature availability changed."
            : (e as Error).message,
        });
      }
    }
    if (active()) {
      setFailedLimits(items.length ? { keyID, generation, items } : null);
      setSavingLimits(false);
      setLimitsRevision((revision) => revision + 1);
    }
  }
  function closeOwnershipModal() {
    if (busy) return;
    if (editingKey) {
      setEditingKey(null);
      setOrganization("");
      setTeam("");
      setAlias("");
      setProjectID("");
      setOwnerID("");
      setOwnerChoice(null);
      setTagsDraft("");
      setReason("");
    }
    setCreating(false);
    setMessage("");
    if (keysHashParams().get("new")) setKeysHash(filters, true);
  }
  function editOwnership(key: ManagedKey) {
    setEditingKey(key);
    setOrganization("");
    setTeam(key.team);
    setAlias(key.alias);
    setProjectID(key.project_id || "");
    setReason(key.reason || "");
    setOwnerChoice(
      key.owner?.id === config?.admin_user_id && key.owner?.kind === "user"
        ? "me"
        : key.owner?.kind || "service",
    );
    setOwnerID(key.owner?.id || "");
    setOwnerSearch("");
    setWorkloadOffset(0);
    setTagsDraft(keyTagsDraft(key.tags || {}));
    setMessage("");
    setCreating(true);
  }
  async function saveOwnership() {
    if (!editingKey || busy || !authority.current.allowed) return;
    const generation = authority.current.generation;
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/keys/${encodeURIComponent(editingKey.id)}/ownership`,
        {
          method: "PATCH",
          body: JSON.stringify({
            updated_at: editingKey.updated_at ?? null,
            project_id: projectID,
            reason,
            ...(config?.features.identity_ownership
              ? { owner: owner ?? null }
              : {}),
            ...(config?.features.key_metadata_tags &&
            config.key_metadata_access?.write
              ? { tags: parseKeyTagsDraft(tagsDraft) }
              : {}),
          }),
        },
        csrf,
      );
      if (authority.current.generation !== generation) return;
      closeOwnershipModal();
      await refresh();
    } catch (error) {
      if (authority.current.generation === generation)
        setMessage((error as Error).message);
    } finally {
      if (authority.current.generation === generation) setBusy(false);
    }
  }
  async function create() {
    if (
      busy ||
      !authority.current.allowed ||
      !canReadTeams ||
      missingOwner ||
      effectivePrincipal.length < 2 ||
      !projectReady ||
      !reasonValid ||
      (organizations.length > 1 && !selectedOrganization) ||
      invalidBudget ||
      invalidRPM ||
      !mayKeyAction(team, "keys:create") ||
      parseSourceCIDRDraft(sourceDraft) === null ||
      keyExpiryInput(expiry) === null ||
      (!policyViewValid && expiry.mode !== "never") ||
      parseKeyTagsDraft(tagsDraft) === null
    )
      return;
    const generation = authority.current.generation;
    const limits: KeyLimit[] = [];
    if (budgetOffered && budgetAmount.trim())
      limits.push({
        kind: "spending",
        amount: budgetAmount.trim(),
        period: budgetPeriod,
      });
    if (rateOffered && keyRPM.trim())
      limits.push({ kind: "rate", rpm: Number(keyRPM) });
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
            principal: effectivePrincipal,
            kind,
            team,
            ...(selectedOrganization
              ? { organization_id: selectedOrganization }
              : {}),
            ...(projectID ? { project_id: projectID } : {}),
            ...(reason ? { reason } : {}),
            allowed_models: models,
            allowed_source_cidrs: parseSourceCIDRDraft(sourceDraft),
            scopes,
            ...keyExpiryInput(expiry),
            ...(Object.keys(parseKeyTagsDraft(tagsDraft) || {}).length
              ? { tags: parseKeyTagsDraft(tagsDraft) }
              : {}),
            ...(owner ? { owner } : {}),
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
      setFailedLimits(null);
      setCreating(false);
      if (keysHashParams().get("new")) setKeysHash(filters, true);
      setAlias("");
      setPrincipal("");
      setOwnerChoice(null);
      setOwnerID("");
      setOwnerSearch("");
      setWorkloadOffset(0);
      setProjectID("");
      setReason("");
      setBudgetAmount("");
      setBudgetPeriod("month");
      setKeyRPM("");
      setKeyRequire(emptyRequirement());
      setSourceDraft("");
      setTagsDraft("");
      setExpiry(neverKeyExpiry());
      await saveLimits(result.key.id, limits, generation);
      if (authority.current.generation === generation) await refresh();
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
        setOwnerID("");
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
      await revokeManagedKey(id, csrf);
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
  const declaredKeys = useKeyLookup<{ data: ManagedKey[] }>(
    canReadKeys &&
      paginated &&
      config?.features.identity_management &&
      !bootstrapInvalidated
      ? "/keys?source=yaml"
      : "",
    sourceAuthority,
  );
  const yamlKeys = useMemo<ManagedKey[]>(
    () =>
      canReadKeys && !bootstrapInvalidated
        ? paginated && config?.features.identity_management
          ? (declaredKeys?.data?.data || []).filter(
              (key) => key.source === "yaml",
            )
          : (config?.keys || []).map((k) => ({
              ...k,
              alias: k.id,
              source: "yaml",
            }))
        : [],
    [config, canReadKeys, bootstrapInvalidated, declaredKeys?.data, paginated],
  );
  const keys = keySnapshot?.scope === sourceAuthority ? keySnapshot.rows : [];
  const organizationName =
    editingKey?.organization_name ||
    (ownOrganization?.id === selectedOrganization && ownOrganization?.name) ||
    organizations.find((item) => item.id === selectedOrganization)?.name ||
    keys.find(
      (key) =>
        key.organization_id === selectedOrganization && key.organization_name,
    )?.organization_name ||
    (selectedOrganization === "org_default" ? "Default" : "");
  const allKeys: (ManagedKey & InventoryItem)[] =
    !canReadKeys || (paginated && !!inventory.error)
      ? []
      : config?.features.identity_management
        ? paginated && !boundedList
          ? inventory.items
          : keys
        : yamlKeys;
  // The model filter lists real models, never alias names: an alias matches
  // the model it reaches, and a wildcard alias ("anthropic/*") matches every
  // model of its provider.
  const realOf = (alias: string) =>
    config?.models?.find((m) => m.id === alias)?.targets?.[0];
  const providerOfReal = new Map(
    (config?.models || []).flatMap((m) =>
      (m.targets || [])
        .filter((t) => t.model !== "*")
        .map((t) => [t.model, t.provider] as const),
    ),
  );
  const reaches = (alias: string, real: string) => {
    const target = realOf(alias);
    if (alias.endsWith("/*") || target?.model === "*")
      return (
        (target?.provider ?? alias.slice(0, -2)) === providerOfReal.get(real)
      );
    return (target?.model ?? alias) === real;
  };
  const matchesOwnership = (key: ManagedKey) =>
    (!filters.team || key.team === filters.team) &&
    (!filters.organization ||
      (key.organization_id ||
        teams.find((t) => t.id === key.team)?.organization_id) ===
        filters.organization) &&
    (!filters.project || key.project_id === filters.project) &&
    (!filters.owner || key.owner?.id === filters.owner) &&
    (!filters.creator || key.created_by === filters.creator);
  const matchingYAML = yamlKeys.filter(
    (key) =>
      matchesOwnership(key) &&
      (!filters.q ||
        matchesSearch(filters.q, key.alias, key.id, key.principal)) &&
      (!filters.kind || key.kind === filters.kind) &&
      (!filters.status ||
        virtualKeyStatus(key).toLowerCase() === filters.status) &&
      (!filters.model ||
        key.allowed_models.some(
          (model) => model === filters.model || reaches(model, filters.model),
        )),
  );
  const filteredRows = useMemo(() => {
    if (paginated && (inventory.loading || inventory.error)) return [];
    const local = !paginated || boundedList;
    const explicitModel = filters.model.startsWith("group:")
      ? ""
      : filters.model;
    return allKeys.filter(
      (key) =>
        (!local ||
          ((!filters.q ||
            matchesSearch(
              paginated ? filters.q : search,
              key.alias,
              key.id,
              key.principal,
            )) &&
            (!filters.status ||
              virtualKeyStatus(key).toLowerCase() === filters.status) &&
            (!filters.kind || key.kind === filters.kind) &&
            matchesOwnership(key))) &&
        (!filters.source || key.source === filters.source) &&
        (!filters.model ||
          key.allowed_models?.some(
            (model) =>
              model === filters.model ||
              reaches(model, filters.model) ||
              (!!explicitModel &&
                (model === "*" ||
                  (model.endsWith("/*") &&
                    explicitModel.startsWith(model.slice(0, -1))) ||
                  (model.startsWith("group:") &&
                    config?.access_groups?.some(
                      (group) =>
                        !group.disabled &&
                        group.id === model.slice(6) &&
                        group.models.includes(explicitModel),
                    )))),
          )),
    );
  }, [
    allKeys,
    boundedList,
    config?.access_groups,
    filters,
    inventory.error,
    inventory.loading,
    paginated,
    search,
    teams,
  ]);
  const keyTeams = new Set(
    [
      ...teams.map((item) => item.id),
      ...(config?.viewer_team_ids || []),
      ...allKeys.map((key) => key.team),
      ...yamlKeys.map((key) => key.team),
    ].filter(Boolean),
  );
  const keyModels = new Set(
    [
      ...(config?.models || []).map((model) => model.id),
      ...allKeys.flatMap((key) => key.allowed_models || []),
      ...yamlKeys.flatMap((key) => key.allowed_models || []),
    ]
      .map((alias) => realOf(alias)?.model ?? alias)
      .filter((model) => model !== "*" && !model.endsWith("/*")),
  );
  const knownRecord = openKeyID
    ? allKeys.find((key) => key.id === openKeyID) ||
      (!inventory.error &&
        !inventory.loading &&
        yamlKeys.find((key) => key.id === openKeyID)) ||
      undefined
    : undefined;
  const detailScope = JSON.stringify([sourceAuthority, openKeyID]);
  const [linked, setLinked] = useState<{
    scope: string;
    record: ManagedKey & InventoryItem;
  }>();
  useEffect(() => {
    if (
      !paginated ||
      !canReadKeys ||
      !openKeyID ||
      knownRecord ||
      inventory.loading ||
      inventory.error
    )
      return;
    setLinked(undefined);
    const abort = new AbortController();
    const params = new URLSearchParams({ search: openKeyID, limit: "100" });
    void api<{ items: (ManagedKey & InventoryItem)[] }>(
      `/keys/page?${params}`,
      { signal: abort.signal },
    )
      .then(({ items }) => {
        const record = items.find((item) => item.id === openKeyID);
        if (record && !abort.signal.aborted)
          setLinked({ scope: detailScope, record });
      })
      .catch(() => {
        /* The list remains available when the link cannot be resolved. */
      });
    return () => abort.abort();
  }, [
    detailScope,
    !!knownRecord,
    canReadKeys,
    paginated,
    inventory.error,
    inventory.loading,
  ]);
  const openRecord =
    knownRecord ||
    (canReadKeys &&
    paginated &&
    !inventory.loading &&
    !inventory.error &&
    linked?.scope === detailScope
      ? linked.record
      : undefined);
  const listScope = JSON.stringify([
    sourceAuthority,
    config?.features.usage_analytics,
    config?.features.usage_valuation,
    config?.features.budget_limits,
    config?.features.feature_plan_entitlements,
  ]);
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
        onBack={() => {
          setDetailID("");
          closeKey();
        }}
      />
    );
  const selectableModels = (config?.models || [])
    .filter(
      (m) =>
        !m.disabled && (!policyBound || policyAllows(selectedPolicy, m.id)),
    )
    .map((m) => m.id);
  const allModelsChosen =
    selectableModels.length > 0 &&
    selectableModels.every((id) => models.includes(id));
  const mayCreate =
    entitySchemaValid &&
    allowed &&
    !!config?.can_manage_keys &&
    (!config.custom_role_id || config.permissions.includes("keys:create")) &&
    !!config.features.identity_management;
  // The per-key editors, shown in the open key's Settings tab, one at a time.
  const editors = (
    <>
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
            onClose={() => {
              setKeySetting(null);
              void refresh();
            }}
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
      {ownerTarget && canAssignOwner && (
        <Modal
          title="Key owner editor"
          onClose={() => setOwnerTarget(null)}
          busy={busy}
          help={
            <Help>
              Current: {ownerLabel(ownerTarget.owner)}. A change applies to
              requests accepted afterwards; history is never reattributed.
            </Help>
          }
        >
          {message && (
            <p role="alert" className="identity-message">
              {message}
            </p>
          )}
          <div className="identity-form">
            <OwnerFields
              value={ownerDraft}
              onChange={setOwnerDraft}
              users={editDirectory.users}
              workloads={editDirectory.workloads}
              team={ownerTarget.team}
            />
            <div className="identity-form-foot">
              <span />
              <button
                className="identity-button primary"
                disabled={busy || (!!ownerDraft && !ownerDraft.id)}
                onClick={() => void saveOwner()}
              >
                Save owner
              </button>
            </div>
          </div>
        </Modal>
      )}
      {requireTarget && attribution && (
        <Modal
          title="Key attribution editor"
          onClose={() => setRequireTarget(null)}
          busy={busy}
          help={
            <Help>
              Its team&apos;s requirement still applies on top of this one: a
              key can add to it, never relax it.
            </Help>
          }
        >
          {message && (
            <p role="alert" className="identity-message">
              {message}
            </p>
          )}
          <div className="identity-form">
            <RequireFields
              label="Attribution every request must declare"
              value={requireDraft}
              onChange={setRequireDraft}
              config={config}
            />
            <div className="identity-form-foot">
              <span />
              <button
                className="identity-button primary"
                disabled={busy}
                onClick={() => void saveRequire()}
              >
                Save attribution
              </button>
            </div>
          </div>
        </Modal>
      )}
    </>
  );
  // Lifecycle actions of a key: in its row menu and in its detail header.
  const lifecycleActions = (
    k: ManagedKey & InventoryItem,
    inDetail: boolean,
  ) => (
    <>
      {config?.features.reversible_disable &&
        config?.can_manage_keys &&
        mayKeyAction(k.team, "keys:revoke") &&
        k.source === "console" &&
        !k.revoked_at &&
        !k.deleted_at && (
          <button
            className={inDetail ? "identity-button" : "identity-link"}
            disabled={busy}
            onClick={() => void setKeyDisabled(k.id, !k.disabled_at)}
          >
            {k.disabled_at ? "Enable" : "Disable"}
          </button>
        )}
      {config?.can_manage_keys &&
        mayKeyAction(k.team, "keys:revoke") &&
        k.source === "console" &&
        !k.revoked_at &&
        !k.deleted_at && (
          <button
            className={
              inDetail ? "identity-button danger" : "identity-link danger"
            }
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
            className={
              inDetail ? "identity-button danger" : "identity-link danger"
            }
            disabled={busy}
            onClick={() =>
              void removeKey(k.id).then(() => inDetail && closeKey())
            }
          >
            Delete
          </button>
        )}
    </>
  );
  const settingRows = (k: ManagedKey & InventoryItem) => {
    const live = !k.deleted_at;
    const managed = k.source === "console";
    const declared =
      k.source === "yaml" && config?.keys.find((key) => key.id === k.id);
    const rows: React.ReactNode[] = [];
    if (live && (config?.features.identity_management || !managed))
      rows.push(
        <KeySettingRow
          key="source"
          title="Source networks"
          help="Limits the networks this key may be used from. It does not define a team perimeter or grant any permission."
          value={
            k.allowed_source_cidrs?.length
              ? `${k.allowed_source_cidrs.length} CIDR restriction${k.allowed_source_cidrs.length === 1 ? "" : "s"}${config?.features.source_ip_controls ? "" : " (enforcement off)"}`
              : "Any network"
          }
          onEdit={() => {
            closeKeyEditors();
            setSourceTarget(k);
          }}
        />,
      );
    if (live && config?.features.request_ceilings)
      rows.push(
        <KeySettingRow
          key="ceilings"
          title="Request ceilings"
          help="Upper bounds on what one request of this key may ask for (tokens, size), per model."
          value="Per-request limits"
          onEdit={() => {
            closeKeyEditors();
            setCeilingKey(k);
          }}
        />,
      );
    if (live && config?.features.identity_management)
      (
        [
          [
            "Settle on disconnect",
            KeyStreamSettlePanel,
            config.features.stream_usage,
            "What happens to a measured stream when the client disconnects.",
            "Inherited unless set",
          ],
          [
            "Cache-only",
            KeyCacheOnlyPanel,
            config.features.semantic_cache,
            "Answer this key only from the semantic cache.",
            declared
              ? declared.cache_only
                ? "On (YAML)"
                : "Off (YAML)"
              : "View setting",
          ],
          [
            "Cache group",
            KeyCacheGroupPanel,
            config.features.semantic_cache,
            "The cache partition this key reads and writes.",
            declared
              ? declared.cache_group || "Request chooses (YAML)"
              : "View setting",
          ],
        ] as const
      ).forEach(([name, Panel, on, help, value]) => {
        if (on)
          rows.push(
            <KeySettingRow
              key={name}
              title={name}
              help={help}
              value={value}
              onEdit={() => {
                closeKeyEditors();
                setKeySetting([Panel, k]);
              }}
            />,
          );
      });
    if (live && managed && config?.key_policy_view)
      rows.push(
        <KeySettingRow
          key="tags"
          title="Metadata tags"
          help="Static name=value labels stored with the key. They are not request tags, routing conditions or grants."
          value={
            Object.entries(k.tags || {})
              .map(([n, v]) => `${n}=${v}`)
              .join(", ") || "None"
          }
          onEdit={() => {
            closeKeyEditors();
            setTagsTarget(k);
          }}
        />,
      );
    if (live && managed && canAssignOwner)
      rows.push(
        <KeySettingRow
          key="owner"
          title="Owner"
          value={ownerLabel(k.owner)}
          disabled={busy}
          onEdit={() => {
            closeKeyEditors();
            setOwnerTarget(k);
            setOwnerDraft(k.owner || null);
          }}
        />,
      );
    if (
      live &&
      managed &&
      attribution &&
      config?.can_manage_keys &&
      mayEditRequire(k.team)
    )
      rows.push(
        <KeySettingRow
          key="attribution"
          title="Attribution"
          help="What every request of this key must declare, on top of its team's requirement."
          value={
            requirementEmpty(k.require) ? "None" : requirementLabel(k.require)
          }
          disabled={busy}
          onEdit={() => {
            closeKeyEditors();
            setRequireTarget(k);
            setRequireDraft({
              end_user: !!k.require?.end_user,
              tags: [...(k.require?.tags || [])],
            });
          }}
        />,
      );
    if (live && managed && config?.features.key_rotation)
      rows.push(
        <KeySettingRow
          key="rotation"
          title="Credentials"
          help="Rotate the secret now or on a schedule. Rotation does not need an expiry date."
          value="Rotate or schedule rotation"
          disabled={busy}
          onEdit={() => {
            closeKeyEditors();
            setRotating(k);
          }}
        />,
      );
    return rows;
  };
  const limitError = failedLimits &&
    failedLimits.generation === authority.current.generation && (
      <div className="identity-message" role="alert">
        <strong>Key created. Some requested limits could not be saved.</strong>
        {failedLimits.items.map(({ limit, error }) => (
          <div key={limit.kind}>
            {limit.kind === "spending"
              ? "Spending limit"
              : "Requests per minute"}{" "}
            · {error}
          </div>
        ))}
        <button
          type="button"
          className="identity-button"
          disabled={
            busy || !failedLimits.items.some(({ limit }) => canSaveLimit(limit))
          }
          onClick={async () => {
            const { keyID, generation, items } = failedLimits;
            setBusy(true);
            try {
              await saveLimits(
                keyID,
                items.map(({ limit }) => limit),
                generation,
              );
            } finally {
              if (authority.current.generation === generation) setBusy(false);
            }
          }}
        >
          Retry limits
        </button>
      </div>
    );
  if (openRecord && config) {
    const rows = settingRows(openRecord);
    return (
      <>
        <Message value={message} />
        {limitError}
        <KeyDetail
          record={openRecord}
          config={config}
          team={teams.find((item) => item.id === openRecord.team)}
          limitsRevision={limitsRevision}
          teamName={teamName}
          tab={detailTab}
          onTab={(tab) => {
            if (keySetting) void refresh();
            openKey(openRecord.id, tab);
          }}
          onBack={() => {
            if (keySetting) void refresh();
            closeKey();
          }}
          actions={
            <>
              {config.features.identity_details &&
                config.features.identity_inventory &&
                openRecord.source === "console" && (
                  <button
                    className="identity-button"
                    onClick={() => setDetailID(openRecord.id)}
                  >
                    Reports
                  </button>
                )}
              {lifecycleActions(openRecord, true)}
            </>
          }
          settings={
            <>
              {rows.length ? (
                <section className="panel key-settings-list">{rows}</section>
              ) : (
                <p className="muted">No per-key settings apply to this key.</p>
              )}
              {editors}
            </>
          }
        />
      </>
    );
  }
  return (
    <>
      <div className="page-heading">
        <div>
          <div className="heading-with-help">
            <h1>Virtual keys</h1>
            <Help>
              The keys your apps use to call the gateway. Each key belongs to a
              team and may call only the models and routes it is given. A secret
              is shown once; the gateway keeps only its hash.
              {paginated
                ? " Model and YAML source filters use the bounded list, which includes up to 500 managed keys. Models filter the current page when viewing deleted keys. The paged search also matches principals."
                : " Filters cover the loaded keys; the API lists up to 500 managed keys."}
            </Help>
          </div>
        </div>
        <div className="keys-head-actions">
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
          {mayCreate && (
            <button
              className="identity-button primary"
              disabled={!canReadTeams || busy}
              aria-describedby={
                !canReadTeams ? "key-team-catalog-requirement" : undefined
              }
              onClick={() => {
                setEditingKey(null);
                setMessage("");
                setOwnerChoice(null);
                setOwnerID("");
                setOwnerSearch("");
                setWorkloadOffset(0);
                setReason("");
                setCreating(true);
                if (keysHashParams().get("new")) setKeysHash(filters, true);
              }}
            >
              <Plus size={16} /> Create key
            </button>
          )}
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
          canCreate={mayCreate && canReadTeams}
          onCreated={() => void refresh()}
          onNavigate={onNavigate}
          onClose={() => setConnecting(false)}
        />
      )}
      {config && invalidKeyWriteSnapshots.has(config) && (
        <p className="identity-message" role="status">
          Access changed. Reload the console to restore editing.
        </p>
      )}
      {mayCreate && !canReadTeams && (
        <p
          id="key-team-catalog-requirement"
          className="identity-message"
          role="note"
        >
          Creating a key here also needs the teams:read permission.
        </p>
      )}
      {!policyViewValid && (
        <p className="identity-message" role="status">
          Key policy is unavailable: reload the console to edit expiry, metadata
          and schedules.
        </p>
      )}
      {secret && (!paginated || !inventory.error) && (
        <div className="panel secret-once" role="alert">
          <div>
            <ShieldCheck size={20} />
            <strong>
              <span>Copy your new key now</span>
              <Help>
                This secret is shown once. Store it in a secret manager; the
                gateway keeps only its hash.
              </Help>
            </strong>
            <button
              className="icon-button"
              aria-label="Dismiss key"
              onClick={() => setSecret("")}
            >
              <X size={16} />
            </button>
          </div>
          <code>{secret}</code>
          {savingLimits && (
            <p role="status">Saving limits. Wait before using the key.</p>
          )}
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
      {limitError}
      {creating &&
        canReadTeams &&
        entitySchemaValid &&
        config?.can_manage_keys &&
        (!config.custom_role_id ||
          config.permissions.includes("keys:create")) && (
          <Modal
            title={editingKey ? "Edit virtual key" : "New virtual key"}
            onClose={closeOwnershipModal}
            busy={busy}
            className="key-ownership-dialog"
          >
            <div className="identity-form">
              {message && <p role="alert">{message}</p>}
              <div className="identity-grid">
                <label>
                  Name
                  <input
                    value={alias}
                    maxLength={128}
                    disabled={!!editingKey}
                    onChange={(e) => setAlias(e.target.value)}
                    placeholder="my-app"
                  />
                </label>
                {/* Only the select sits in a <label>: the read-only name is labelled
                    by "Organization" alone, so its text never joins another
                    field's accessible name. */}
                {organizations.length > 1 && !editingKey ? (
                  <label>
                    Organization
                    <select
                      value={selectedOrganization}
                      required
                      onChange={(e) => {
                        setOrganization(e.target.value);
                        setTeam("");
                        setProjectID("");
                        setOwnerID("");
                        setOwnerSearch("");
                        setWorkloadOffset(0);
                      }}
                    >
                      <option value="">Select an organization</option>
                      {organizations.map((item) => (
                        <option value={item.id} key={item.id} title={item.id}>
                          {item.name}
                        </option>
                      ))}
                    </select>
                  </label>
                ) : (
                  <div className="key-organization-field">
                    <span id="key-organization-label">Organization</span>
                    <output
                      aria-labelledby="key-organization-label"
                      title={selectedOrganization || undefined}
                    >
                      {organizationName ||
                        (team || selectedOrganization
                          ? "Organization name unavailable"
                          : "Choose a team first")}
                    </output>
                  </div>
                )}
                {editingKey ? (
                  <label>
                    Team
                    <input
                      readOnly
                      value={editingKey.team_name || teamName(team)}
                    />
                  </label>
                ) : paginated ? (
                  <div className="team-membership">
                    <h4>Team</h4>
                    <TeamInventoryPicker
                      key={selectedOrganization}
                      accessKey={inventoryAccessKey(config)}
                      allowedIDs={issuableTeams}
                      organizationID={selectedOrganization}
                      selected={team ? [team] : []}
                      onChange={(ids) => {
                        setTeam(ids[0] || "");
                        setProjectID("");
                        setOwnerID("");
                        setOwnerSearch("");
                        setWorkloadOffset(0);
                      }}
                      onTeam={(chosen) => {
                        setTeamSnapshot((previous) => ({
                          scope: sourceAuthority,
                          rows: [
                            ...(previous?.scope === sourceAuthority
                              ? previous.rows
                              : []
                            ).filter((item) => item.id !== chosen.id),
                            chosen,
                          ],
                          complete: false,
                        }));
                        if (!scopedIssuer && policyBound) {
                          setModels((current) =>
                            current.filter((m) =>
                              policyAllows(chosen.policy, m),
                            ),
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
                        setProjectID("");
                        setOwnerID("");
                        setOwnerSearch("");
                        setWorkloadOffset(0);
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
                      {creatableTeams.map((t) => (
                        <option value={t.id} key={t.id} title={t.id}>
                          {t.name}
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
                  Project (optional)
                  <select
                    value={projectID}
                    onChange={(e) => setProjectID(e.target.value)}
                    disabled={!team || !!projectLookup?.error}
                  >
                    <option value="">
                      {projectLookup?.error
                        ? "Projects unavailable"
                        : "No project"}
                    </option>
                    {editingKey?.project_id &&
                      !projects.some(
                        (item) => item.id === editingKey.project_id,
                      ) && (
                        <option value={editingKey.project_id}>
                          {editingKey.project_name || editingKey.project_id}
                        </option>
                      )}
                    {projects.map((item) => (
                      <option key={item.id} value={item.id}>
                        {item.name}
                      </option>
                    ))}
                  </select>
                </label>
                {ownerChoices.length > 1 && (
                  <div className="identity-wide key-owner-field">
                    <div className="identity-field-title">Owner</div>
                    <div
                      role="group"
                      aria-label="Owner"
                      className="client-connect-segment"
                    >
                      {ownerChoices.map(([choice, label]) => (
                        <button
                          key={choice}
                          type="button"
                          aria-pressed={selectedOwnerChoice === choice}
                          onClick={() => {
                            setOwnerChoice(choice);
                            setOwnerID("");
                            setOwnerSearch("");
                            setWorkloadOffset(0);
                            if (choice === "me" && !editingKey) setReason("");
                          }}
                        >
                          {label}
                        </button>
                      ))}
                    </div>
                  </div>
                )}
                {(pickingUser || pickingWorkload) && (
                  <label>
                    {ownerLabels.search}
                    <input
                      type="search"
                      value={ownerSearch}
                      maxLength={128}
                      disabled={!team}
                      aria-invalid={searchTooLong}
                      onChange={(e) => {
                        setOwnerSearch(e.target.value);
                        if (pickingWorkload) {
                          setOwnerID("");
                          setWorkloadOffset(0);
                        }
                      }}
                    />
                  </label>
                )}
                {(pickingUser || pickingWorkload) && (
                  <div>
                    <label>
                      <span>
                        {ownerLabels.select}
                        {!pickingUser && (
                          <Help>
                            A workload is any machine identity, such as an
                            agent, a job or a service.
                          </Help>
                        )}
                      </span>
                      <select
                        aria-label={ownerLabels.select}
                        value={chosenOwnerID}
                        disabled={!visibleOwners.length}
                        required
                        onChange={(e) => setOwnerID(e.target.value)}
                      >
                        <option value="">
                          {!team
                            ? "Choose a team first"
                            : searchTooLong
                              ? "Search is limited to 128 bytes"
                              : visibleOwners.length
                                ? "Select an owner"
                                : ownerLookup?.error
                                  ? "Owner directory unavailable"
                                  : ownerLookup?.data
                                    ? ownerSearch.trim()
                                      ? "No matching owners"
                                      : "No eligible owners on this team"
                                    : "Loading owners…"}
                        </option>
                        {visibleOwners.map((item) => (
                          <option key={item.id} value={item.id} title={item.id}>
                            {item.name}
                          </option>
                        ))}
                      </select>
                    </label>
                    {!pickingUser &&
                      (workloadOffset > 0 || hasMoreWorkloads) && (
                        <div role="group" aria-label="Workload pages">
                          <button
                            type="button"
                            className="identity-link"
                            disabled={workloadOffset === 0}
                            onClick={() => {
                              setOwnerID("");
                              setWorkloadOffset(workloadOffset - 100);
                            }}
                          >
                            Previous workloads
                          </button>{" "}
                          <button
                            type="button"
                            className="identity-link"
                            disabled={!hasMoreWorkloads}
                            onClick={() => {
                              setOwnerID("");
                              setWorkloadOffset(workloadOffset + 100);
                            }}
                          >
                            Next workloads
                          </button>
                        </div>
                      )}
                  </div>
                )}
                {selectedOwnerChoice !== "me" && (
                  <label className="identity-wide">
                    Reason (optional)
                    <textarea
                      value={reason}
                      rows={2}
                      maxLength={512}
                      onChange={(e) => setReason(e.target.value)}
                      aria-invalid={!reasonValid}
                    />
                  </label>
                )}
              </div>
              {editingKey &&
                config.features.key_metadata_tags &&
                config.key_metadata_access?.write && (
                  <label>
                    Tags
                    <textarea
                      rows={4}
                      value={tagsDraft}
                      onChange={(e) => setTagsDraft(e.target.value)}
                    />
                  </label>
                )}
              {!editingKey && (
                <>
                  <div className="key-create-models-head">
                    <div className="identity-field-title">Models</div>
                    {selectableModels.length > 1 && (
                      <button
                        type="button"
                        className="identity-link"
                        onClick={() =>
                          setModels((current) =>
                            allModelsChosen
                              ? current.filter(
                                  (m) => !selectableModels.includes(m),
                                )
                              : [
                                  ...current.filter(
                                    (m) => !selectableModels.includes(m),
                                  ),
                                  ...selectableModels,
                                ],
                          )
                        }
                      >
                        {allModelsChosen ? "Clear all" : "Select all"}
                      </button>
                    )}
                  </div>
                  {policyBound && !team && (
                    <p className="identity-hint" role="status">
                      Choose a team to see the models it allows.
                    </p>
                  )}
                  {policyBound && team && !selectedPolicy && (
                    <p className="identity-hint" role="status">
                      This team allows no model yet: set its access policy in
                      Teams.
                    </p>
                  )}
                  {!policyBound && !selectableModels.length && (
                    <p className="identity-hint" role="status">
                      No model yet.{" "}
                      <button
                        type="button"
                        className="identity-link"
                        onClick={() => onNavigate("models")}
                      >
                        Add one in Model catalog →
                      </button>
                    </p>
                  )}
                  <div className="identity-checks">
                    {selectableModels.map((id) => (
                      <label key={id}>
                        <input
                          type="checkbox"
                          checked={models.includes(id)}
                          onChange={(e) =>
                            setModels(
                              e.target.checked
                                ? [...models, id]
                                : models.filter((x) => x !== id),
                            )
                          }
                        />
                        {id}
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
                                    : models.filter(
                                        (x) => x !== "group:" + g.id,
                                      ),
                                )
                              }
                            />
                            <span>
                              group:{g.id}
                              <Help>{g.models.join(", ")}</Help>
                            </span>
                          </label>
                        ))}
                  </div>
                  <More
                    summary="Access"
                    hint={
                      profiles.find((p) => p.id === profile)?.label || profile
                    }
                  >
                    <div className="identity-grid">
                      <label>
                        <span>
                          Routes
                          <Help>
                            Which API routes the key may call. Presets control
                            inference routes, not console roles.
                          </Help>
                        </span>
                        <select
                          aria-label="Routes"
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
                    </div>
                    {profile === "all" && (
                      <p className="identity-hint" role="note">
                        route:* also covers inference routes added later.
                      </p>
                    )}
                    {profile === "custom" && (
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
                                <Help>
                                  <code>{route.scope}</code>{" "}
                                  {route.paths.join(" · ")}
                                </Help>
                              </span>
                            </label>
                          ))}
                      </div>
                    )}
                    {!scopedIssuer &&
                      (config?.features.mcp_registry ||
                        config?.features.metrics_auth ||
                        config?.features.management_mcp ||
                        config?.features.artifacts) && (
                        <div className="identity-checks">
                          {config?.features.mcp_registry && (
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
                          )}
                          {config?.features.mcp_registry &&
                            config.features.mcp_execution && (
                              <label>
                                <input
                                  type="checkbox"
                                  checked={mcpExecute}
                                  disabled={!mcp}
                                  onChange={(e) =>
                                    setMcpExecute(e.target.checked)
                                  }
                                />
                                MCP tool execution
                                <Help>
                                  Requires registry read and operator tool
                                  grants.
                                </Help>
                              </label>
                            )}
                          {config?.features.metrics_auth && (
                            <label>
                              <input
                                type="checkbox"
                                checked={metricsRead}
                                onChange={(e) =>
                                  setMetricsRead(e.target.checked)
                                }
                              />
                              Metrics scrape
                              <Help>
                                metrics:read — this key may read /metrics, every
                                series the gateway publishes.
                              </Help>
                            </label>
                          )}
                          {config?.features.management_mcp && (
                            <label>
                              <input
                                type="checkbox"
                                checked={managementKey}
                                onChange={(e) =>
                                  setManagementKey(e.target.checked)
                                }
                              />
                              Management MCP
                              <Help>
                                mcp:management — with an owner, this key acts as
                                that user on the gateway&apos;s own management
                                tools.
                              </Help>
                            </label>
                          )}
                          {config?.features.artifacts && (
                            <label>
                              <input
                                type="checkbox"
                                checked={artifactsKey}
                                onChange={(e) =>
                                  setArtifactsKey(e.target.checked)
                                }
                              />
                              Artifacts
                              <Help>
                                mcp:artifacts — with an owner, this key
                                publishes pages as that user.
                              </Help>
                            </label>
                          )}
                        </div>
                      )}
                  </More>
                  {(budgetOffered || rateOffered) && (
                    <More summary="Limits" hint="Optional">
                      <div className="identity-grid key-create-limits">
                        {budgetOffered && (
                          <>
                            <label>
                              <span>
                                Spending limit (USD)
                                <Help>
                                  Leave empty for no key budget. Enter a
                                  positive amount up to US$1,000,000 with at
                                  most six decimal places. Calls covered by the
                                  budget need approved prices.
                                </Help>
                              </span>
                              <input
                                aria-label="Spending limit (USD)"
                                inputMode="decimal"
                                value={budgetAmount}
                                onChange={(e) =>
                                  setBudgetAmount(e.target.value)
                                }
                                placeholder="No key budget"
                                maxLength={14}
                                aria-invalid={invalidBudget}
                                disabled={busy}
                              />
                            </label>
                            <label>
                              Budget period
                              <select
                                value={budgetPeriod}
                                onChange={(e) =>
                                  setBudgetPeriod(
                                    e.target.value as QuotaBudgetPeriod,
                                  )
                                }
                                disabled={busy}
                              >
                                {periods.map((period) => (
                                  <option key={period} value={period}>
                                    {budgetPeriodLabel(period)}
                                  </option>
                                ))}
                              </select>
                            </label>
                          </>
                        )}
                        {rateOffered && (
                          <label>
                            Requests per minute
                            <input
                              value={keyRPM}
                              onChange={(e) => setKeyRPM(e.target.value)}
                              inputMode="numeric"
                              placeholder="No key request limit"
                              maxLength={String(rpmMax).length}
                              aria-invalid={invalidRPM}
                              disabled={busy}
                            />
                          </label>
                        )}
                      </div>
                      {invalidBudget && (
                        <p role="status">
                          Enter a valid USD amount and budget period.
                        </p>
                      )}
                      {invalidRPM && (
                        <p role="status">
                          Enter a whole number from 1 to{" "}
                          {rpmMax.toLocaleString()}.
                        </p>
                      )}
                    </More>
                  )}
                  <More
                    summary="Expiry"
                    hint={expiry.mode === "never" ? "Never expires" : "Expires"}
                  >
                    <KeyExpiryFields
                      value={expiry}
                      onChange={setExpiry}
                      disabled={busy}
                      extendedAvailable={policyViewValid}
                      prefix="New key"
                    />
                  </More>
                  <More
                    summary="Restrictions"
                    hint="Networks, metadata, attribution"
                  >
                    <SourceCIDRField
                      id="create-key-source-cidrs"
                      value={sourceDraft}
                      onChange={setSourceDraft}
                      disabled={busy}
                    />
                    {!config?.features.source_ip_controls && (
                      <p className="identity-hint" role="note">
                        Source enforcement is off: a list is stored, not
                        applied.
                      </p>
                    )}
                    {config.features.key_metadata_tags && (
                      <fieldset
                        className="key-policy-fields"
                        disabled={busy || !policyViewValid}
                      >
                        <legend>
                          Metadata tags
                          <Help>
                            One name=value per line, up to 16 slug pairs. Stored
                            key metadata only; never request tags, routing
                            conditions or grants.
                          </Help>
                        </legend>
                        <textarea
                          aria-label="New key metadata tags"
                          rows={4}
                          value={tagsDraft}
                          onChange={(e) => setTagsDraft(e.target.value)}
                        />
                      </fieldset>
                    )}
                    {attribution && (
                      <RequireFields
                        label="Attribution every request must declare"
                        value={keyRequire}
                        onChange={setKeyRequire}
                        config={config}
                      />
                    )}
                  </More>
                  {!pickingService && (
                    <More
                      summary="Identity and owner"
                      hint={principal ? `Principal ${principal}` : undefined}
                    >
                      <label>
                        <span>
                          Principal
                          <Help>
                            The name recorded with every request of this key, in
                            logs and usage. Leave empty to use the key&apos;s
                            name.
                          </Help>
                        </span>
                        <input
                          aria-label="Principal"
                          value={principal}
                          maxLength={128}
                          onChange={(e) => setPrincipal(e.target.value)}
                          placeholder={alias || "app or owner name"}
                        />
                      </label>
                    </More>
                  )}
                </>
              )}
              {editingKey ? (
                <button
                  type="button"
                  className="identity-button primary"
                  disabled={
                    busy ||
                    !reasonValid ||
                    !projectReady ||
                    parseKeyTagsDraft(tagsDraft) === null ||
                    (selectedOwnerChoice !== "service" && !owner)
                  }
                  onClick={() => void saveOwnership()}
                >
                  Save changes
                </button>
              ) : (
                <div className="identity-form-foot">
                  <span className="identity-form-scopes">
                    <span>Scopes:</span>{" "}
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
                      !allowed ||
                      !mayKeyAction(team, "keys:create") ||
                      invalidBudget ||
                      invalidRPM ||
                      parseSourceCIDRDraft(sourceDraft) === null ||
                      keyExpiryInput(expiry) === null ||
                      (!policyViewValid && expiry.mode !== "never") ||
                      parseKeyTagsDraft(tagsDraft) === null ||
                      !team ||
                      (scopedIssuer &&
                        (!selectedPolicy ||
                          selectedPolicy.source === "default")) ||
                      !models.length ||
                      alias.trim().length < 2 ||
                      effectivePrincipal.length < 2 ||
                      missingOwner ||
                      !projectReady ||
                      !reasonValid ||
                      (organizations.length > 1 && !selectedOrganization) ||
                      (profile === "custom" && !customScopes.length && !mcp)
                    }
                    onClick={() => void create()}
                  >
                    <KeyRound size={15} /> Create key
                  </button>
                </div>
              )}
            </div>
          </Modal>
        )}
      {canReadKeys ? (
        <>
          <VirtualKeyList
            key={listScope}
            rows={filteredRows}
            config={config}
            csrf={csrf}
            scope={listScope}
            inventory={paginated && !boundedList ? inventory : undefined}
            teamName={teamName}
            openKey={openKey}
            rowActions={(key) => (
              <RowMenu label={`Manage ${key.alias || key.id}`}>
                <button
                  className="identity-link"
                  onClick={() => openKey(key.id)}
                >
                  Open
                </button>
                {allowed &&
                  config?.admin_role === "admin" &&
                  !config.custom_role_id &&
                  key.source === "console" &&
                  virtualKeyStatus(key) !== "Deleted" && (
                    <button
                      className="identity-link"
                      onClick={() => editOwnership(key)}
                    >
                      Edit
                    </button>
                  )}
                {settingRows(key).length > 0 && (
                  <button
                    className="identity-link"
                    onClick={() => openKey(key.id, "settings")}
                  >
                    Settings
                  </button>
                )}
                {lifecycleActions(key, false)}
              </RowMenu>
            )}
            mayRevoke={(key) =>
              allowed &&
              can(config, "keys:manage") &&
              mayKeyAction(key.team, "keys:revoke") &&
              key.source === "console" &&
              !key.revoked_at &&
              !key.deleted_at &&
              key.status !== "revoked" &&
              key.status !== "deleted"
            }
            mayTag={(key) =>
              allowed &&
              can(config, "keys:manage") &&
              policyViewValid &&
              !!config?.features.key_metadata_tags &&
              config.key_metadata_access?.write === true &&
              mayKeyAction(key.team, "keys:rotate") &&
              key.source === "console" &&
              virtualKeyStatus(key) === "Active"
            }
            onChanged={refresh}
            pending={
              (paginated && (inventory.loading || !!inventory.error)) ||
              ((!paginated || boundedList) && !keySnapshot && !message)
            }
            busy={busy}
            viewKey={JSON.stringify(filters)}
            filterBar={(tools) => (
              <ListToolbar
                label="Virtual keys"
                active={Object.values(filters).some(Boolean)}
                query={draftFilters.q}
                onQuery={(value) => filterBy("q", value)}
                count={filteredRows.length}
                total={
                  paginated && !boundedList ? inventory.total : allKeys.length
                }
                maxLength={128}
                onApply={
                  paginated ? () => applyFilters(draftFilters) : undefined
                }
                onReset={() =>
                  applyFilters({
                    q: "",
                    team: "",
                    organization: "",
                    project: "",
                    owner: "",
                    creator: "",
                    status: "",
                    kind: "",
                    source: "",
                    model: "",
                  })
                }
              >
                {paginated ? (
                  <>
                    <input
                      aria-label="Key team ID"
                      placeholder="Exact team ID"
                      list="key-team-filter-options"
                      maxLength={128}
                      value={draftFilters.team}
                      onChange={(e) => filterBy("team", e.target.value)}
                    />
                    <datalist id="key-team-filter-options">
                      {[...keyTeams].sort().map((id) => (
                        <option key={id} value={id}>
                          {teamName(id)}
                        </option>
                      ))}
                    </datalist>
                  </>
                ) : (
                  <select
                    aria-label="Key team"
                    value={draftFilters.team}
                    onChange={(e) => filterBy("team", e.target.value)}
                  >
                    <option value="">All teams</option>
                    {[...new Set([...keyTeams, draftFilters.team])]
                      .filter(Boolean)
                      .sort()
                      .map((id) => (
                        <option key={id} value={id}>
                          {teamName(id)}
                        </option>
                      ))}
                  </select>
                )}
                <select
                  aria-label="Key organization"
                  value={draftFilters.organization}
                  onChange={(e) => filterBy("organization", e.target.value)}
                >
                  <option value="">All organizations</option>
                  {[
                    ...new Map([
                      ...organizations.map(
                        (organization) =>
                          [organization.id, organization.name] as const,
                      ),
                      ...allKeys.flatMap((key) =>
                        key.organization_id
                          ? [
                              [
                                key.organization_id,
                                key.organization_name || "Unnamed organization",
                              ] as const,
                            ]
                          : [],
                      ),
                      ...(draftFilters.organization
                        ? [
                            [
                              draftFilters.organization,
                              organizations.find(
                                (item) => item.id === draftFilters.organization,
                              )?.name ||
                                allKeys.find(
                                  (key) =>
                                    key.organization_id ===
                                    draftFilters.organization,
                                )?.organization_name ||
                                "Selected organization",
                            ] as const,
                          ]
                        : []),
                    ]),
                  ].map(([id, name]) => (
                    <option key={id} value={id}>
                      {name}
                    </option>
                  ))}
                </select>
                <select
                  aria-label="Key status"
                  value={draftFilters.status}
                  onChange={(e) => filterBy("status", e.target.value)}
                >
                  <option value="">Any status</option>
                  <option value="active">Active</option>
                  <option value="expired">Expired</option>
                  <option value="revoked">Revoked</option>
                  {!paginated && config?.features.reversible_disable && (
                    <option value="disabled">Disabled</option>
                  )}
                  {paginated &&
                    !["user", "team_admin", "team_viewer"].includes(
                      config?.admin_role || "",
                    ) && <option value="deleted">Deleted</option>}
                </select>
                {/* Less used filters sit in one menu so the bar stays one line. */}
                <details className="list-view-columns key-more-filters">
                  <summary>
                    Filters
                    {[
                      draftFilters.source,
                      draftFilters.model,
                      draftFilters.kind,
                      draftFilters.project,
                      draftFilters.owner,
                      draftFilters.creator,
                    ].filter(Boolean).length
                      ? ` · ${[draftFilters.source, draftFilters.model, draftFilters.kind, draftFilters.project, draftFilters.owner, draftFilters.creator].filter(Boolean).length}`
                      : ""}
                  </summary>
                  <div
                    className="list-view-column-options key-filter-options"
                    role="group"
                    aria-label="More key filters"
                  >
                    {(
                      [
                        ["project", "Project"],
                        ["owner", "Owner"],
                        ["creator", "Created by"],
                      ] as const
                    ).map(([field, label]) => (
                      <label key={field}>
                        {label}
                        <input
                          list={`key-filter-${field}`}
                          value={draftFilters[field]}
                          maxLength={128}
                          onChange={(e) => filterBy(field, e.target.value)}
                          placeholder={`Exact ${label.toLowerCase()} ID`}
                        />
                        <datalist id={`key-filter-${field}`}>
                          {[
                            ...new Map(
                              allKeys.flatMap((key) => {
                                const id =
                                  field === "project"
                                    ? key.project_id
                                    : field === "owner"
                                      ? key.owner?.id
                                      : key.created_by;
                                const name =
                                  field === "project"
                                    ? key.project_name
                                    : field === "owner"
                                      ? key.owner_name
                                      : key.created_by_name;
                                return id ? [[id, name] as const] : [];
                              }),
                            ),
                          ].map(([id, name]) => (
                            <option key={id} value={id}>
                              {name}
                            </option>
                          ))}
                        </datalist>
                      </label>
                    ))}
                    <select
                      aria-label="Where the key is defined"
                      value={draftFilters.source}
                      title="Keys from the YAML file are edited in that file"
                      onChange={(e) => filterBy("source", e.target.value)}
                    >
                      <option value="">Defined: any</option>
                      <option value="console">
                        Defined: console &amp; API
                      </option>
                      <option value="yaml">Defined: YAML</option>
                    </select>
                    <select
                      aria-label="Key model"
                      value={draftFilters.model}
                      onChange={(e) => filterBy("model", e.target.value)}
                    >
                      <option value="">All models</option>
                      {[...new Set([...keyModels, draftFilters.model])]
                        .filter(Boolean)
                        .sort()
                        .map((model) => (
                          <option key={model} value={model}>
                            {model}
                          </option>
                        ))}
                    </select>
                    <select
                      aria-label="Key type"
                      value={draftFilters.kind}
                      onChange={(e) => filterBy("kind", e.target.value)}
                    >
                      <option value="">All types</option>
                      {entityEnum("keys[].kind").values.map((value) => (
                        <option key={value} value={value}>
                          {value === "virtual"
                            ? "Virtual key"
                            : "Service account"}
                        </option>
                      ))}
                    </select>
                  </div>
                </details>
                {tools}
              </ListToolbar>
            )}
            footer={
              paginated &&
              (!boundedList || inventory.error) && (
                <InventoryNotice inventory={inventory} label="Virtual keys" />
              )
            }
          />
          {paginated && bootstrapInvalidated && (
            <p className="identity-message" role="status">
              Declarative bootstrap inventory requires a fresh authorized
              configuration. Reload the console to refresh access.
            </p>
          )}
        </>
      ) : (
        <p className="identity-message" role="status">
          This role may create keys but not list them.
        </p>
      )}
      <div className="keys-settings">
        <More
          summary="Key settings"
          hint="Issuance policy, YAML keys and JWT bindings"
        >
          {applicablePolicy && (
            <p className="muted">
              {applicablePolicy.enabled
                ? `Policy: ${applicablePolicy.policy.require_owner ? "owner required" : "owner optional"}${applicablePolicy.policy.required_tags.length ? `; tags required: ${applicablePolicy.policy.required_tags.join(", ")}` : ""}; explicit-expiry maximum ${applicablePolicy.policy.max_expiring_lifetime} (0s: none).`
                : "Key policy is off; configured constraints are staged."}
            </p>
          )}
          {config?.admin_role === "admin" &&
            [24, 25, 26, 27].includes(
              configParameterCatalog(config)?.version ?? 0,
            ) && <KeyPolicyPanel config={config} csrf={csrf} />}
          {canReadKeys &&
            paginated &&
            !filters.source &&
            !boundedList &&
            !bootstrapInvalidated &&
            !inventory.error &&
            !inventory.loading &&
            config &&
            matchingYAML.length > 0 && (
              <section
                className="panel identity-form inventory-bootstrap"
                aria-label="Declarative bootstrap keys"
              >
                <div className="panel-head">
                  <h3>
                    YAML keys
                    <Help>
                      Operator-owned credentials declared in the gateway YAML.
                      The managed key count above excludes these declarations.
                    </Help>
                  </h3>
                </div>
                <div className="identity-list">
                  {matchingYAML.map((key) => (
                    <div className="identity-row key-row" key={key.id}>
                      <div className="key-row-name">
                        <button
                          type="button"
                          className="identity-link"
                          onClick={() => openKey(key.id)}
                        >
                          {key.id}
                        </button>
                        <small>{key.principal}</small>
                        {key.allowed_source_cidrs?.length ? (
                          <small>
                            {key.allowed_source_cidrs.length} source CIDR{" "}
                            {key.allowed_source_cidrs.length === 1
                              ? "restriction"
                              : "restrictions"}
                          </small>
                        ) : null}
                      </div>
                      <span>
                        {key.team_name ||
                          (key.team ? teamName(key.team) : "Unassigned")}
                      </span>
                      <span title={key.organization_id}>
                        {key.organization_name || "—"}
                      </span>
                      <span title={key.project_id}>
                        {key.project_name || "—"}
                      </span>
                      <span title={key.owner?.id}>{key.owner_name || "—"}</span>
                      <span title={key.created_by}>
                        {key.created_by_name || "YAML"}
                      </span>
                      <span className="identity-scopes">
                        {key.allowed_models.join(", ")}
                      </span>
                      <span>YAML</span>
                      <span />
                    </div>
                  ))}
                </div>
              </section>
            )}
          {canReadKeys && (
            <JWTBindingsPanel
              config={config}
              csrf={csrf}
              keys={allKeys.filter((key) => !key.deleted_at)}
            />
          )}
        </More>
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
  const params = new URLSearchParams(window.location.hash.split("?")[1]);
  const policyLink = params.get("policy") ?? "";
  const canCreate = canCreateTeam(config);
  const canEditPolicy = canEditTeamPolicy(config);
  const pendingPolicy = useRef(policyLink);
  const [detailID, setDetailID] = useState("");
  const [query, setQuery] = useState(policyLink);
  const [sourceFilter, setSourceFilter] = useState("");
  const [teamStatus, setTeamStatus] = useState("");
  const paginated =
    !!config?.features.identity_inventory && !!config?.features.team_management;
  const inventory = useIdentityInventory<Team & InventoryItem>({
    resource: "teams",
    enabled: paginated,
    accessKey: config ? inventoryAccessKey(config) : "",
    initialFilters: policyLink ? { team_id: policyLink } : {},
  });
  const [teams, setTeams] = useState<Team[]>([]);
  const [creating, setCreating] = useState(params.get("new") === "1");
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
      await api<Team>(
        "/teams",
        { method: "POST", body: JSON.stringify({ name }) },
        csrf,
      );
      setName("");
      setCreating(false);
      setMessage(`Team ${name.trim()} created`);
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function removeTeam(team: Team) {
    if (
      !window.confirm(
        `Delete ${team.name}? All active managed keys in this team will be revoked. Usage history remains.`,
      )
    )
      return;
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/teams/${encodeURIComponent(team.id)}`,
        { method: "DELETE" },
        csrf,
      );
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const writeDisabled = (team: Team, disabled: boolean, signal?: AbortSignal) =>
    api(
      `/teams/${encodeURIComponent(team.id)}/${disabled ? "disable" : "enable"}`,
      { method: "POST", signal },
      csrf,
    );
  async function setTeamDisabled(team: Team, disabled: boolean) {
    setBusy(true);
    setMessage("");
    try {
      await writeDisabled(team, disabled);
      batch.record(team, disabled ? "Disabled" : "Enabled");
      await refresh();
    } catch (e) {
      batch.record(team, (e as Error).message);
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
        `Revert policy for ${team.name}? YAML policy will apply, or access will be denied if none exists.`,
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
  useEffect(() => {
    if (!canEditPolicy || !pendingPolicy.current) return;
    const team = filteredTeams.find(
      (item) => item.id === pendingPolicy.current && !item.deleted_at,
    );
    if (team) {
      pendingPolicy.current = "";
      beginPolicy(team);
    }
  }, [canEditPolicy, filteredTeams]);
  const columns = useAccessColumns(config?.admin_user_id || "", "teams", [
    "Access policy",
    "Attribution",
  ]);
  const bulkEnabled =
    !!config?.can_manage && !!config.features.reversible_disable;
  const batch = useAccessSelection({
    rows: filteredTeams,
    authority: JSON.stringify([
      config && inventoryAccessKey(config),
      config?.admin_organization_id,
      config?.features.team_management,
      bulkEnabled,
      csrf,
    ]),
    disabling: "Keys in these teams will stop authenticating immediately.",
    eligible: (team) =>
      bulkEnabled && team.source === "console" && !team.deleted_at,
    busy,
    isDisabled: (team) => !!team.disabled_at,
    run: writeDisabled,
    refresh,
  });
  const locked = busy || batch.running;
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
    <div className="access-control-page">
      <div className="page-heading">
        <PageTitle title="Teams">
          Group API credentials and filter request activity by team. Team
          policies cap model and route access for every key. A team without a
          policy is denied while enforcement is enabled.
          {!paginated && " Filters cover up to 500 loaded teams."}
        </PageTitle>
        {canCreate && (
          <button
            className="identity-button primary"
            disabled={locked || creating}
            onClick={() => setCreating(true)}
          >
            <Plus size={15} /> Create team
          </button>
        )}
      </div>
      <Message value={message} />
      {!config?.features.team_management ? (
        <p className="identity-message">
          Team management is disabled by configuration.
        </p>
      ) : (
        <>
          {creating && canCreate && (
            <Modal
              title="Create team"
              onClose={() => setCreating(false)}
              busy={locked}
              help={
                <Help>
                  A unique team ID is generated by PostgreSQL and appears in
                  keys, logs and analytics.
                </Help>
              }
            >
              {message && (
                <p role="alert" className="identity-message">
                  {message}
                </p>
              )}
              <div className="identity-form">
                <div className="panel-head">
                  <button
                    className="identity-button primary"
                    disabled={locked || !name.trim()}
                    onClick={() => void create()}
                  >
                    Save team
                  </button>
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
              </div>
            </Modal>
          )}
          {filteredTeams
            .filter(
              (t) =>
                t.id === requireTeam?.id ||
                t.id === memberTeam ||
                t.id === policyID ||
                t.id === editID,
            )
            .map((t) => (
              <Fragment key={t.id}>
                {requireTeam?.id === t.id && (
                  <Modal
                    title={`Attribution form ${t.name}`}
                    onClose={() => setRequireTeam(null)}
                    busy={locked}
                    help={
                      <Help>
                        Binds every key of this team, keys issued before the
                        change included. A key&apos;s own requirement only adds
                        to it.
                      </Help>
                    }
                  >
                    {message && (
                      <p role="alert" className="identity-message">
                        {message}
                      </p>
                    )}
                    <div className="identity-form">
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
                          disabled={locked}
                          onClick={() => void saveTeamRequire()}
                        >
                          Save attribution
                        </button>
                      </div>
                    </div>
                  </Modal>
                )}
                {memberTeam === t.id && (
                  <Modal
                    title={`Member permissions form ${t.name}`}
                    onClose={() => setMemberTeam("")}
                    busy={locked}
                    help={
                      <Help>
                        Key actions plain members of this team may take on its
                        keys, with a team administrator's limits. Reading keys,
                        usage and logs is always allowed.
                      </Help>
                    }
                  >
                    {message && (
                      <p role="alert" className="identity-message">
                        {message}
                      </p>
                    )}
                    <div className="identity-form">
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
                          disabled={locked}
                          onClick={() => void saveMemberPermissions()}
                        >
                          Save member permissions
                        </button>
                      </div>
                    </div>
                  </Modal>
                )}
                {canEditPolicy && policyID === t.id && (
                  <Modal
                    title={`Edit access policy for ${t.name}`}
                    onClose={() => setPolicyID("")}
                    busy={locked}
                  >
                    {message && (
                      <p role="alert" className="identity-message">
                        {message}
                      </p>
                    )}
                    <div className="identity-form">
                      <div className="identity-field-title">
                        Allowed models
                        <Help>
                          Policy is a ceiling for every key in this team. Empty
                          lists deny access. Only the global administrator can
                          change it.
                        </Help>
                      </div>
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
                          disabled={locked}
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
                  </Modal>
                )}
                {editID === t.id && (
                  <Modal
                    title={`Edit ${t.name}`}
                    onClose={() => setEditID("")}
                    busy={locked}
                  >
                    {message && (
                      <p role="alert" className="identity-message">
                        {message}
                      </p>
                    )}
                    <div className="identity-form">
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
                            locked ||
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
                  </Modal>
                )}
              </Fragment>
            ))}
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
            {columns.menu}
            {bulkEnabled && batch.tools}
          </ListToolbar>
          {batch.progress && <p role="status">{batch.progress}</p>}
          {paginated && <InventoryNotice inventory={inventory} label="Teams" />}
          {!filteredTeams.length && !inventory.loading && !inventory.error && (
            <p className="access-empty" data-records>
              No teams match these filters.
            </p>
          )}
          {filteredTeams.length > 0 && (
            <div
              className="panel identity-list access-list"
              aria-label="Team results"
              data-records
            >
              <div className="identity-list-head">
                <span>Team</span>
                <span hidden={columns.hide(0)}>Access policy</span>
                <span hidden={columns.hide(1)}>Attribution</span>
                <span>Status</span>
                <span />
              </div>
              {filteredTeams.map((t) => (
                <div className="identity-row" key={t.id}>
                  <div title={t.id}>
                    {batch.checkbox(t)}
                    {config.features.identity_details && paginated ? (
                      <button
                        className="identity-link"
                        aria-label={`View team ${t.name}`}
                        onClick={() => setDetailID(t.id)}
                      >
                        {t.name}
                      </button>
                    ) : (
                      <strong>{t.name}</strong>
                    )}
                    <small>{t.source === "yaml" ? "YAML" : "Console"}</small>
                    {batch.result(t) && (
                      <small role="status">{batch.result(t)}</small>
                    )}
                  </div>
                  <span hidden={columns.hide(0)}>
                    {config.features.team_policy_enforcement && t.policy
                      ? `${t.policy.source} · ${t.policy.allowed_models.length} models · ${t.policy.scopes.length} scopes`
                      : "—"}
                  </span>
                  <span hidden={columns.hide(1)}>
                    {attribution && !requirementEmpty(t.require) && (
                      <span>{requirementLabel(t.require)} (console)</span>
                    )}
                    {attribution && !requirementEmpty(t.yaml_require) && (
                      <small>{requirementLabel(t.yaml_require)} (YAML)</small>
                    )}
                  </span>
                  <span
                    className={
                      t.deleted_at || t.disabled_at ? "status-off" : "status-on"
                    }
                  >
                    {t.deleted_at
                      ? "Deleted"
                      : t.disabled_at
                        ? "Disabled"
                        : "Active"}
                  </span>
                  <div className="access-row-actions">
                    <RowMenu label={`Manage ${t.name}`}>
                      {config?.can_manage &&
                        !t.deleted_at &&
                        t.source === "console" && (
                          <button
                            className="identity-link"
                            disabled={locked}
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
                            disabled={locked}
                            onClick={() =>
                              void setTeamDisabled(t, !t.disabled_at)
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
                            disabled={locked}
                            onClick={() => void removeTeam(t)}
                          >
                            Delete team
                          </button>
                        )}
                      {canEditPolicy && !t.deleted_at && (
                        <button
                          className="identity-link"
                          disabled={locked}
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
                      {canEditPolicy &&
                        !t.deleted_at &&
                        t.policy?.source === "console" && (
                          <button
                            className="identity-link"
                            disabled={locked}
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
                            disabled={locked}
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
                          disabled={locked}
                          onClick={() => void openMemberPermissions(t.id)}
                        >
                          Member permissions
                        </button>
                      )}
                    </RowMenu>
                  </div>
                </div>
              ))}
            </div>
          )}
        </>
      )}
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
    </div>
  );
}
