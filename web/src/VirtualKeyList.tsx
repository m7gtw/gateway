import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { api, can, number, type Config, type ManagedKey } from "./api";
import { featureAvailable } from "./featureAccess";
import { dashboardUSD, formatUSD } from "./format";
import { Empty } from "./components";
import { Help } from "./Help";
import { RowMenu } from "./RowMenu";
import { credentialStatus } from "./listFilters";
import { keyTagsDraft, parseKeyTagsDraft, readKeyTags } from "./keyMetadata";
import type { InventoryControls, InventoryItem } from "./identityInventory";
import type { QuotaCatalog } from "./QuotaTypes";
import "./listView.css";
import "./keyList.css";

type KeyRow = ManagedKey & InventoryItem;
// The table order: who the key is, who it belongs to, what it reaches, what
// it spent, when it changed. The Columns menu and the table both follow it.
const columns = {
  id: "Key ID",
  name: "Key name",
  kind: "Type",
  status: "Status",
  organization: "Organization",
  team: "Team",
  project: "Project",
  owner: "Owner",
  created_by: "Created by",
  principal: "Principal",
  source: "Source",
  models: "Models",
  rates: "Rate limits",
  budget: "Budget",
  spend: "Spend",
  lifetime: "Lifetime spend",
  last: "Last used",
  created_at: "Created",
  updated_at: "Updated",
  expiry: "Expires",
  reason: "Reason",
  tags: "Tags",
} as const;
// What a less obvious column means, on its head's tooltip.
const columnHints: Partial<Record<keyof typeof columns, string>> = {
  principal:
    "The identity the key's requests are recorded under (logs, usage). Required; defaults to the key name.",
  owner:
    "Who answers for the key: a console user or a workload. Reporting only; it grants no access.",
  kind: "Virtual key (an app or person) or service account (a machine identity).",
};
type Column = keyof typeof columns;
type Sort = "name" | "created_at" | "updated_at" | "spend" | "last" | "id";
const sortable = new Set<Column>([
  "name",
  "created_at",
  "updated_at",
  "spend",
  "last",
]);
const defaultColumns: Column[] = [
  "id",
  "name",
  "kind",
  "status",
  "organization",
  "team",
  "project",
  "owner",
  "created_by",
  "models",
  "spend",
  "last",
  "created_at",
  "tags",
];
const storageKey = "m7gtw.virtual-key-columns.v3";
const dayMs = 86_400_000;
const historyDays = 90; // Maximum span supported by the structured usage API.

export function virtualKeyStatus(key: KeyRow) {
  if (key.deleted_at) return "Deleted";
  if (key.revoked_at) return "Revoked";
  if (key.disabled_at || key.status === "disabled") return "Disabled";
  if (key.status && key.status !== "active")
    return key.status.charAt(0).toUpperCase() + key.status.slice(1);
  return credentialStatus(key);
}

function loadColumns(): Column[] {
  try {
    const stored: unknown = JSON.parse(
      localStorage.getItem(storageKey) ?? "null",
    );
    if (Array.isArray(stored))
      return (Object.keys(columns) as Column[]).filter(
        (id) => id === "name" || stored.includes(id),
      );
  } catch {
    // Storage and old preferences are optional.
  }
  return defaultColumns;
}

type QueryResult = {
  columns: string[];
  rows: (string | number | null)[][];
  truncated: boolean;
};
type Usage = { cost: string | null; unpriced: number; last: string };
type CellValue = { text: string; title?: string };

function addCost(a: string, b: string): string {
  const [wholeA, fractionA = ""] = a.split(".");
  const [wholeB, fractionB = ""] = b.split(".");
  const scale = Math.max(fractionA.length, fractionB.length);
  const total =
    BigInt(wholeA + fractionA.padEnd(scale, "0")) +
    BigInt(wholeB + fractionB.padEnd(scale, "0"));
  if (!scale) return String(total);
  const digits = String(total).padStart(scale + 1, "0");
  return digits.slice(0, -scale) + "." + digits.slice(-scale);
}
function usagePath(end: number, days: number, costs: boolean, daily = false) {
  const query = new URLSearchParams({
    from: new Date(end - days * dayMs).toISOString(),
    to: new Date(end).toISOString(),
    group_by: "key_id",
    non_empty: "key_id",
    metrics: costs ? "requests,cost_usd,unpriced_requests" : "requests",
    limit: "500",
  });
  if (daily) {
    query.set("bucket", "day");
    query.set("order_by", "key_id");
    query.set("order", "asc");
  }
  return `/analytics/query?${query}`;
}

function usageByKey(result: QueryResult | undefined, daily = false) {
  const byKey = new Map<string, Usage>();
  if (!result || !Array.isArray(result.columns) || !Array.isArray(result.rows))
    return byKey;
  const fields = [
    "key_id",
    "bucket",
    "requests",
    "cost_usd",
    "unpriced_requests",
  ].map((column) => result.columns.indexOf(column));
  for (const row of result.rows) {
    if (!Array.isArray(row)) continue;
    const [key, bucket, requests, rawCost, unpriced] = fields.map(
      (i) => row[i],
    );
    if (typeof key !== "string" || !key) continue;
    const usage = byKey.get(key) ?? { cost: null, unpriced: 0, last: "" };
    const cost = String(rawCost);
    if (/^\d+(?:\.\d+)?$/.test(cost))
      usage.cost = usage.cost === null ? cost : addCost(usage.cost, cost);
    usage.unpriced += Number(unpriced ?? 0);
    if (
      typeof bucket === "string" &&
      Number(requests) > 0 &&
      bucket > usage.last
    )
      usage.last = bucket;
    byKey.set(key, usage);
  }
  // With key_id ordering, only the final returned key can straddle the
  // group limit. Its spend and latest day may both be incomplete.
  if (daily && result.truncated) {
    const boundary = result.rows.at(-1)?.[fields[0]];
    if (typeof boundary === "string") byKey.delete(boundary);
  }
  return byKey;
}

function useListData<T>(path: string, scope: string) {
  const [result, setResult] = useState<{
    key: string;
    data?: T;
    error?: string;
  }>();
  const key = JSON.stringify([path, scope]);
  useEffect(() => {
    if (!path) return;
    const abort = new AbortController();
    void api<T>(path, { signal: abort.signal }).then(
      (data) => {
        if (!abort.signal.aborted) setResult({ key, data });
      },
      (error: Error) => {
        if (!abort.signal.aborted) setResult({ key, error: error.message });
      },
    );
    return () => abort.abort();
  }, [key]);
  return path && result?.key === key ? result : undefined;
}

const dash = { text: "—" };
function cell(text?: string, title?: string): CellValue {
  return { text: text || dash.text, title };
}
function dateCell(value?: string | null, utc = false) {
  const date = value ? new Date(value) : null;
  return date && Number.isFinite(date.getTime()) && date.getUTCFullYear() > 1
    ? cell(
        date.toLocaleDateString(
          undefined,
          utc ? { timeZone: "UTC" } : undefined,
        ),
        utc ? `${date.toISOString().slice(0, 10)} UTC` : date.toLocaleString(),
      )
    : dash;
}
function spendCell(usage: Usage | undefined) {
  const cost =
    usage?.cost != null ? dashboardUSD(Number(usage.cost)) : undefined;
  const unknown = usage?.unpriced ? `${number(usage.unpriced)} unpriced` : "";
  return cell(
    [cost?.text ?? "—", unknown].filter(Boolean).join(" · "),
    [usage?.cost != null ? formatUSD(usage.cost) : "", unknown]
      .filter(Boolean)
      .join(" · "),
  );
}

type Action = "revoke" | "tags";

export function revokeManagedKey(
  id: string,
  csrf: string,
  signal?: AbortSignal,
) {
  return api<void>(
    `/keys/${encodeURIComponent(id)}/revoke`,
    { method: "POST", signal },
    csrf,
  );
}

export function VirtualKeyList({
  rows,
  config,
  csrf,
  scope,
  inventory,
  teamName,
  openKey,
  rowActions,
  mayRevoke,
  mayTag,
  onChanged,
  pending,
  busy,
  viewKey,
  filterBar,
  footer,
}: {
  rows: KeyRow[];
  config: Config | null;
  csrf: string;
  scope: string;
  inventory?: InventoryControls;
  teamName: (team: string) => string;
  openKey: (id: string) => void;
  rowActions: (key: KeyRow) => ReactNode;
  mayRevoke: (key: KeyRow) => boolean;
  mayTag: (key: KeyRow) => boolean;
  onChanged: () => Promise<void>;
  pending: boolean;
  busy: boolean;
  viewKey: string;
  filterBar: (tools: ReactNode) => ReactNode;
  footer?: ReactNode;
}) {
  const [shown, setShown] = useState(loadColumns);
  // Always in the table order, whatever order the choice was saved in.
  const visibleColumns = (Object.keys(columns) as Column[]).filter((id) =>
    shown.includes(id),
  );
  // The column menu closes on a click outside it or Esc, like any menu.
  const columnsMenu = useRef<HTMLDetailsElement>(null);
  useEffect(() => {
    // Every menu of the bar (Columns, Filters) closes on a click outside it or Esc.
    const close = (e: Event) => {
      for (const menu of document.querySelectorAll<HTMLDetailsElement>(
        ".list-view-columns[open]",
      ))
        if (
          e instanceof KeyboardEvent
            ? e.key === "Escape"
            : !menu.contains(e.target as Node)
        )
          menu.open = false;
    };
    document.addEventListener("pointerdown", close);
    document.addEventListener("keydown", close);
    return () => {
      document.removeEventListener("pointerdown", close);
      document.removeEventListener("keydown", close);
    };
  }, []);
  const [days, setDays] = useState(7);
  const [end] = useState(Date.now);
  const [metadataRevision, setMetadataRevision] = useState(0);
  const [localSort, setLocalSort] = useState<{ by: Sort; descending: boolean }>(
    { by: "created_at", descending: true },
  );
  const [selecting, setSelecting] = useState(false);
  const [selected, setSelected] = useState<string[]>([]);
  const [tagDraft, setTagDraft] = useState("");
  const [run, setRun] = useState<{
    done: number;
    total: number;
    failures: string[];
  }>();
  const [running, setRunning] = useState(false);
  const [tagging, setTagging] = useState(false);
  const operation = useRef<AbortController | null>(null);
  const refreshList = useRef(onChanged);
  refreshList.current = onChanged;
  useEffect(() => () => operation.current?.abort(), []);
  const checkAll = useRef<HTMLInputElement>(null);

  const analytics =
    featureAvailable(config, "usage_analytics") &&
    can(config, "analytics:read");
  const valuation = analytics && featureAvailable(config, "usage_valuation");
  const showSpend = shown.includes("spend");
  const showLast = shown.includes("last");
  const showLifetime = shown.includes("lifetime");
  const daily = analytics && showLast;
  const costs = valuation && showSpend;
  const spend = useListData<QueryResult>(
    daily || costs ? usagePath(end, days, costs, daily) : "",
    scope,
  );
  const history = useListData<QueryResult>(
    valuation && showLifetime ? usagePath(end, historyDays, true) : "",
    scope,
  );
  const byKey = useMemo(
    () => usageByKey(spend?.data, daily),
    [spend?.data, daily],
  );
  const wideByKey = useMemo(() => usageByKey(history?.data), [history?.data]);
  const quotas = useListData<QuotaCatalog>(
    shown.includes("budget") &&
      can(config, "quotas:read") &&
      config?.features.budget_limits
      ? "/quota-policies"
      : "",
    scope,
  );
  // The paged inventory does not carry tags. Join only records in the scoped
  // inventory with the same key and team from the bounded legacy response.
  const metadata = useListData<{ data: ManagedKey[] }>(
    inventory && config?.features.key_metadata_tags && shown.includes("tags")
      ? "/keys"
      : "",
    JSON.stringify([scope, metadataRevision]),
  );
  const tagsByKey = useMemo(
    () => new Map((metadata?.data?.data ?? []).map((key) => [key.id, key])),
    [metadata?.data],
  );
  const budgetBySubject = useMemo(() => {
    const values = new Map<string, CellValue[]>();
    for (const policy of quotas?.data?.policies ?? []) {
      const amount = Number(policy.budget_usd);
      if (policy.disabled || !Number.isFinite(amount) || amount <= 0) continue;
      const subjects =
        policy.subject === "subjects"
          ? (policy.subjects ?? [])
          : [{ subject: policy.subject, id: policy.subject_id }];
      const budget = dashboardUSD(amount);
      for (const { subject, id } of subjects) {
        if (subject !== "key" && subject !== "team") continue;
        const index = `${subject}:${id}`;
        const caps = values.get(index) ?? [];
        const label = subject === "team" ? "Team" : "Key";
        const period = policy.budget_period ?? "day";
        const clientScope = policy.clients?.length ? " (client-scoped)" : "";
        caps.push(
          cell(
            `${label} ${budget.text}/${period}${clientScope}`,
            `${label} ${formatUSD(policy.budget_usd!)} / ${period}${clientScope}`,
          ),
        );
        values.set(index, caps);
      }
    }
    return values;
  }, [quotas?.data]);
  const rateBySubject = useMemo(() => {
    const values = new Map<string, string[]>();
    if (!can(config, "rates:read") || !shown.includes("rates")) return values;
    for (const p of config?.rate_policies ?? []) {
      if (p.disabled || !["key", "team", "key_model"].includes(p.subject))
        continue;
      const window = p.window || "1m";
      const keyModelRate =
        config?.features.key_model_rate_limits &&
        (window === "1m" || config.features.long_window_rate_limits);
      const scope = p.subject === "team" ? "team" : "key";
      const limits = [
        config?.features.rate_limits && p.rpm ? `${number(p.rpm)} RPM` : "",
        config?.features.rate_limits && keyModelRate && p.requests_per_window
          ? `${number(p.requests_per_window)}/${window}`
          : "",
        config?.features.concurrency_limits && p.max_concurrent
          ? `${number(p.max_concurrent)} concurrent`
          : "",
      ].filter(Boolean);
      if (!limits.length) continue;
      const index = `${scope}:${p.subject_id}`;
      const caps = values.get(index) ?? [];
      caps.push(
        `${p.model_id || (scope === "team" ? "Team" : "Key")} ${limits.join(", ")}`,
      );
      values.set(index, caps);
    }
    return values;
  }, [config, shown]);

  const sort =
    inventory && localSort.by !== "spend" && localSort.by !== "last"
      ? { by: inventory.sort as Sort, descending: inventory.order === "desc" }
      : localSort;
  function orderBy(by: Sort) {
    const descending = sort.by === by ? !sort.descending : by !== "name";
    setLocalSort({ by, descending });
    if (
      inventory &&
      (by === "name" || by === "created_at" || by === "updated_at")
    ) {
      inventory.setSort(by);
      inventory.setOrder(descending ? "desc" : "asc");
    }
  }
  const ordered = useMemo(() => {
    if (inventory && !["spend", "last"].includes(sort.by)) return rows;
    const value = (key: KeyRow) => {
      switch (sort.by) {
        case "name":
          return key.alias || key.id;
        case "id":
          return key.id;
        case "created_at":
        case "updated_at": {
          const timestamp = Date.parse(key[sort.by] ?? "");
          return Number.isFinite(timestamp) &&
            new Date(timestamp).getUTCFullYear() > 1
            ? timestamp
            : null;
        }
        case "spend": {
          const cost = byKey.get(key.id)?.cost;
          return cost == null ? null : Number(cost);
        }
        case "last":
          return byKey.get(key.id)?.last || null;
      }
    };
    return [...rows].sort((a, b) => {
      const x = value(a),
        y = value(b);
      if (x == null) return y == null ? 0 : 1;
      if (y == null) return -1;
      const cmp =
        typeof x === "number" && typeof y === "number"
          ? x - y
          : String(x).localeCompare(String(y));
      return (sort.descending ? -cmp : cmp) || a.id.localeCompare(b.id);
    });
  }, [rows, !!inventory, sort.by, sort.descending, byKey]);
  const selectable = selecting
    ? ordered.filter((key) => mayRevoke(key) || mayTag(key))
    : [];
  // Why a listed key cannot be selected, shown on its locked checkbox.
  const lockedReason = (key: KeyRow) =>
    key.source !== "console"
      ? "Defined in the YAML file: change it there"
      : key.revoked_at || key.status === "revoked"
        ? "Already revoked"
        : key.deleted_at || key.status === "deleted"
          ? "Deleted"
          : "Your role cannot change this key";
  const selectedIDs = new Set(selected);
  const targets = selectable.filter((key) => selectedIDs.has(key.id));
  const allSelected =
    selectable.length > 0 && selectable.length === targets.length;
  const canRevokeSelection = targets.length > 0 && targets.every(mayRevoke);
  const canTagSelection = targets.length > 0 && targets.every(mayTag);
  useEffect(() => {
    if (checkAll.current)
      checkAll.current.indeterminate = !allSelected && targets.length > 0;
  }, [allSelected, targets.length, selecting]);
  useEffect(() => {
    setSelected([]);
    setTagging(false);
  }, [inventory?.offset, inventory?.limit, viewKey]);

  function closeSelection() {
    setSelecting(false);
    setSelected([]);
    setTagging(false);
    setTagDraft("");
    setRun(undefined);
  }

  async function act(action: Action) {
    if (
      busy ||
      operation.current ||
      !(action === "revoke" ? canRevokeSelection : canTagSelection)
    )
      return;
    const tags = action === "tags" ? parseKeyTagsDraft(tagDraft) : {};
    if (tags === null) return;
    const replacement = keyTagsDraft(tags);
    if (
      action === "revoke" &&
      !window.confirm(
        `Revoke ${targets.length} selected keys? Requests using these keys will be rejected.`,
      )
    )
      return;

    const abort = new AbortController();
    operation.current = abort;
    const { signal } = abort;
    const failures: string[] = [];
    const failedIDs: string[] = [];
    const total = targets.length;
    let done = 0;
    setRunning(true);
    setTagging(false);
    setRun({ done, total, failures: [] });
    try {
      for (const key of targets) {
        if (signal.aborted) return;
        const path = `/keys/${encodeURIComponent(key.id)}`;
        try {
          if (action === "revoke") await revokeManagedKey(key.id, csrf, signal);
          else {
            const current = readKeyTags(
              await api(`${path}/tags`, { signal }),
              key.id,
            );
            if (!current)
              throw new Error(
                "Key tag response is unavailable or inconsistent",
              );
            if (!current.access.write)
              throw new Error("Key tags are read only");
            if (keyTagsDraft(current.tags) !== replacement)
              await api(
                `${path}/tags`,
                {
                  method: "PUT",
                  signal,
                  body: JSON.stringify({ version: current.version, tags }),
                },
                csrf,
              );
          }
        } catch (error) {
          failedIDs.push(key.id);
          failures.push(
            `${key.alias || key.id} (${key.id}): ${(error as Error).message}`,
          );
        }
        if (signal.aborted) return;
        setRun({ done: ++done, total, failures: [...failures] });
      }
      setSelected(failedIDs);
      setTagDraft("");
      await refreshList.current();
      // Tag metadata is read separately from the paged result.
      if (!signal.aborted && action === "tags")
        setMetadataRevision((old) => old + 1);
    } finally {
      operation.current = null;
      if (!signal.aborted) setRunning(false);
    }
  }

  function valueFor(column: Column, key: KeyRow): CellValue {
    const index = `key:${key.id}`,
      teamIndex = `team:${key.team}`;
    switch (column) {
      case "organization":
        return cell(
          key.organization_name ||
            (key.organization_id ? "Unnamed organization" : undefined),
          key.organization_id,
        );
      case "team":
        return cell(
          key.team_name || (key.team ? teamName(key.team) : undefined),
          key.team,
        );
      case "project":
        return cell(
          key.project_name || (key.project_id ? "Unnamed project" : undefined),
          key.project_id,
        );
      case "created_by":
        return cell(
          key.created_by_name ||
            (key.created_by === "yaml"
              ? "YAML configuration"
              : key.created_by === "bootstrap_admin"
                ? "Bootstrap administrator"
                : key.created_by
                  ? "Administrator"
                  : undefined),
          key.created_by,
        );
      case "reason":
        return cell(key.reason);
      case "models": {
        // The real models the key reaches (never the alias names), each once;
        // the first two, then "+N more", the whole list in the tooltip.
        const real = [
          ...new Set(
            (key.allowed_models ?? []).map((alias) => {
              const target = config?.models?.find((m) => m.id === alias)
                ?.targets?.[0];
              if (alias.endsWith("/*")) {
                const provider = target?.provider ?? alias.slice(0, -2);
                return `all ${provider[0].toUpperCase()}${provider.slice(1)} models`;
              }
              return target?.model ?? `${alias} (removed)`;
            }),
          ),
        ];
        if (!real.length) return cell("None");
        const head = real.slice(0, 2).join(", ");
        return cell(
          real.length > 2 ? `${head} +${real.length - 2} more` : head,
          real.join("\n"),
        );
      }
      case "spend":
        return spendCell(byKey.get(key.id));
      case "last":
        return dateCell(byKey.get(key.id)?.last, true);
      case "created_at":
      case "updated_at":
        return dateCell(key[column]);
      case "id":
        return cell(key.id);
      case "principal":
        return cell(key.principal);
      case "owner":
        return cell(
          key.owner_name ||
            (key.owner
              ? key.owner.kind === "user"
                ? "User"
                : "Service account"
              : undefined),
          key.owner?.id,
        );
      case "expiry":
        return key.expires_at ? dateCell(key.expires_at) : cell("Never");
      case "budget": {
        const caps = [
          ...(budgetBySubject.get(index) ?? []),
          ...(budgetBySubject.get(teamIndex) ?? []),
        ];
        return cell(
          caps.map((cap) => cap.text).join(" · "),
          caps.map((cap) => cap.title).join(" · "),
        );
      }
      case "lifetime":
        return spendCell(wideByKey.get(key.id));
      case "rates":
        return cell(
          [
            ...(rateBySubject.get(index) ?? []),
            ...(rateBySubject.get(teamIndex) ?? []),
          ].join(" · "),
        );
      case "tags": {
        const details = tagsByKey.get(key.id);
        const tags =
          key.tags || (details?.team === key.team ? details?.tags : undefined);
        return cell(tags && keyTagsDraft(tags).replaceAll("\n", ", "));
      }
      case "kind":
        return cell(
          key.kind === "service_account" ? "Service account" : "Virtual key",
        );
      case "source":
        return cell(
          key.source === "yaml"
            ? "YAML"
            : key.source === "console"
              ? "Console"
              : key.source,
        );
      default:
        return dash;
    }
  }
  const locked = running || busy;
  const showHistory = showLast || showLifetime;
  const maySelect = rows.some((key) => mayRevoke(key) || mayTag(key));
  // The role can act on keys at all: the button stays whatever the filters show.
  const canAnySelect =
    can(config, "keys:manage") || can(config, "keys:write") || maySelect;
  return (
    <>
      {filterBar(
        <>
          <details className="list-view-columns" ref={columnsMenu}>
            <summary>Columns</summary>
            <div
              className="list-view-column-options"
              role="group"
              aria-label="Virtual key columns"
            >
              <label className="list-view-columns-all">
                <input
                  type="checkbox"
                  checked={shown.length === Object.keys(columns).length}
                  onChange={(e) => {
                    const next = e.target.checked
                      ? (Object.keys(columns) as Column[])
                      : defaultColumns;
                    setShown(next);
                    try {
                      localStorage.setItem(storageKey, JSON.stringify(next));
                    } catch {
                      // The preference still applies for this visit.
                    }
                  }}
                />
                All columns
              </label>
              {(Object.keys(columns) as Column[]).map((id) => (
                <label key={id}>
                  <input
                    type="checkbox"
                    checked={shown.includes(id)}
                    disabled={id === "name"}
                    onChange={(e) => {
                      const next = (Object.keys(columns) as Column[]).filter(
                        (column) =>
                          column === id
                            ? e.target.checked
                            : shown.includes(column),
                      );
                      setShown(next);
                      try {
                        localStorage.setItem(storageKey, JSON.stringify(next));
                      } catch {
                        // The preference still applies for this visit.
                      }
                    }}
                  />
                  {columns[id]}
                </label>
              ))}
              <button
                type="button"
                className="list-view-columns-reset"
                disabled={defaultColumns.join() === shown.join()}
                onClick={() => {
                  setShown(defaultColumns);
                  try {
                    localStorage.removeItem(storageKey);
                  } catch {
                    // Nothing stored to clear.
                  }
                }}
              >
                Reset to default columns
              </button>
            </div>
          </details>
          <Help label="About column values">
            {(!analytics || !valuation) &&
              (showSpend || showHistory) &&
              (!can(config, "analytics:read")
                ? "This role needs analytics:read to see usage. "
                : !analytics
                  ? "Usage needs usage_analytics. "
                  : "Spend needs usage_valuation. ")}
            Spend: recorded cost; "—" means nothing measured. Last used: latest
            UTC day with requests in the period. Lifetime spend: up to 90 days
            of retained data.
            {inventory && " Spend and Last used sort the current page."}
            {shown.includes("budget") &&
              " Budget: key and team caps (budget_limits, quotas:read)."}
            {shown.includes("rates") &&
              " Rate limits: key, key-model and team policies."}{" "}
            YAML keys may have no creation date.
          </Help>
          {(showSpend || showLast) && (
            <select
              aria-label="Usage period"
              value={days}
              onChange={(e) => setDays(Number(e.target.value))}
            >
              <option value={1}>24 hours</option>
              <option value={7}>7 days</option>
              <option value={30}>30 days</option>
            </select>
          )}
          {/* Always present, so the bar never shifts; off when nothing listed can be acted on. */}
          {(canAnySelect || selecting) && (
            <button
              className="identity-button"
              aria-pressed={selecting}
              disabled={locked || (!maySelect && !selecting)}
              title={
                !maySelect && !selecting
                  ? "No listed key can be revoked or tagged"
                  : undefined
              }
              onClick={() =>
                selecting ? closeSelection() : setSelecting(true)
              }
            >
              Select
            </button>
          )}
        </>,
      )}
      {(showSpend || showHistory) &&
        (spend?.data?.truncated ||
          history?.data?.truncated ||
          spend?.error ||
          history?.error ||
          quotas?.error ||
          metadata?.error) && (
          <p className="key-list-note" role="status">
            {(spend?.data?.truncated || history?.data?.truncated) &&
              "Results reached the 500-group limit: some keys have no complete value. "}
            {spend?.error || history?.error || quotas?.error || metadata?.error}
          </p>
        )}
      {selecting && (
        <div className="panel key-list-selection" data-records-filter>
          <span role="status">
            {running && run
              ? `${run.done}/${run.total} completed`
              : `${targets.length} selected`}
          </span>
          {!running && selectable.length < ordered.length && (
            <span className="key-list-note">
              {selectable.length} of {ordered.length} listed can be selected:
              YAML-defined and revoked keys cannot.
            </span>
          )}
          {!locked && (canRevokeSelection || canTagSelection) ? (
            <RowMenu label="Actions" buttonText="Actions">
              {canRevokeSelection && (
                <button
                  className="identity-link danger"
                  onClick={() => void act("revoke")}
                >
                  Revoke
                </button>
              )}
              {canTagSelection && (
                <button
                  className="identity-link"
                  onClick={() => setTagging(true)}
                >
                  Set tags
                </button>
              )}
            </RowMenu>
          ) : (
            <button className="identity-button" disabled>
              Actions ▾
            </button>
          )}
          {!locked &&
            targets.length > 0 &&
            !canRevokeSelection &&
            !canTagSelection && (
              <span>No common action for this selection.</span>
            )}
          <button
            className="identity-button"
            disabled={locked}
            onClick={closeSelection}
          >
            Cancel
          </button>
        </div>
      )}
      {tagging && targets.length > 0 && (
        <div className="panel identity-form" data-records-filter>
          <label>
            Replacement tags
            <Help>
              Replaces the selected keys&apos; tags. Enter up to 16 name=value
              pairs, one per line. Empty clears tags.
            </Help>
            <textarea
              rows={4}
              value={tagDraft}
              onChange={(e) => setTagDraft(e.target.value)}
            />
          </label>
          <div className="identity-actions">
            <button
              className="identity-button primary"
              disabled={
                locked ||
                !canTagSelection ||
                parseKeyTagsDraft(tagDraft) === null
              }
              onClick={() => void act("tags")}
            >
              Save tags
            </button>
            <button
              className="identity-button"
              disabled={locked}
              onClick={() => setTagging(false)}
            >
              Cancel tag edit
            </button>
          </div>
        </div>
      )}
      {!running && run && (
        <div
          className="identity-message key-list-result"
          role={run.failures.length ? "alert" : "status"}
        >
          {run.done - run.failures.length} of {run.total} keys processed
          successfully.
          {run.failures.length > 0 && (
            <ul>
              {run.failures.map((failure) => (
                <li key={failure}>{failure}</li>
              ))}
            </ul>
          )}
        </div>
      )}
      {!ordered.length ? (
        !pending && (
          <Empty records label="No virtual keys match these filters" />
        )
      ) : (
        <div
          className="panel identity-list key-list-table"
          data-records
          tabIndex={0}
          aria-label="Managed API key results"
        >
          <table>
            <thead>
              <tr className="identity-list-head">
                {selecting && (
                  <th className="key-list-check" scope="col">
                    <label>
                      <input
                        ref={checkAll}
                        type="checkbox"
                        aria-label="Select all visible keys"
                        checked={allSelected}
                        disabled={locked || !selectable.length}
                        onChange={() =>
                          setSelected(
                            allSelected ? [] : selectable.map((key) => key.id),
                          )
                        }
                      />
                    </label>
                  </th>
                )}
                {visibleColumns.map((column) => (
                  <th
                    key={column}
                    scope="col"
                    title={columnHints[column]}
                    className={`key-list-${column}`}
                    aria-sort={
                      sort.by === column
                        ? sort.descending
                          ? "descending"
                          : "ascending"
                        : undefined
                    }
                  >
                    {sortable.has(column) ? (
                      <button onClick={() => orderBy(column as Sort)}>
                        {columns[column]}{" "}
                        <span aria-hidden="true">
                          {sort.by === column
                            ? sort.descending
                              ? "↓"
                              : "↑"
                            : "↕"}
                        </span>
                      </button>
                    ) : (
                      columns[column]
                    )}
                  </th>
                ))}
                <th scope="col" className="key-list-row-actions">
                  Actions
                </th>
              </tr>
            </thead>
            <tbody>
              {ordered.map((key) => {
                const name = key.alias || key.id;
                const status = virtualKeyStatus(key);
                return (
                  <tr
                    key={key.id}
                    className="identity-row key-row"
                    onClick={() => !running && openKey(key.id)}
                  >
                    {selecting && (
                      <td
                        className="key-list-check"
                        onClick={(e) => e.stopPropagation()}
                      >
                        <label>
                          <input
                            type="checkbox"
                            aria-label={`Select ${name} (${key.id})`}
                            checked={
                              selectedIDs.has(key.id) &&
                              (mayRevoke(key) || mayTag(key))
                            }
                            disabled={
                              locked || !(mayRevoke(key) || mayTag(key))
                            }
                            title={
                              mayRevoke(key) || mayTag(key)
                                ? undefined
                                : lockedReason(key)
                            }
                            onChange={(e) =>
                              setSelected((old) =>
                                e.target.checked
                                  ? [...old, key.id]
                                  : old.filter((id) => id !== key.id),
                              )
                            }
                          />
                        </label>
                      </td>
                    )}
                    {visibleColumns.map((column) => {
                      if (column === "name")
                        return (
                          <td key={column}>
                            <div className="key-row-name">
                              <button
                                className="identity-link"
                                aria-label={`Open key ${name}`}
                                title={name}
                                disabled={running}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  openKey(key.id);
                                }}
                              >
                                <strong>{name}</strong>
                              </button>
                            </div>
                          </td>
                        );
                      if (column === "status")
                        return (
                          <td key={column} className="key-list-status">
                            <span
                              className={
                                status === "Active" ? "status-on" : "status-off"
                              }
                            >
                              {status}
                            </span>
                          </td>
                        );
                      const value = valueFor(column, key);
                      return (
                        <td
                          key={column}
                          className={`key-list-${column}`}
                          title={value.title || value.text}
                        >
                          {value.text}
                        </td>
                      );
                    })}
                    <td
                      className="key-list-row-actions"
                      onClick={(e) => e.stopPropagation()}
                    >
                      {!running && rowActions(key)}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      {footer}
    </>
  );
}
