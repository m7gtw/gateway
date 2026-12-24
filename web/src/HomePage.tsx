import React, { useEffect, useMemo, useState } from "react";
import { ArrowRight, KeyRound, Send } from "lucide-react";
import {
  api,
  can,
  compact,
  number,
  type Config,
  type ManagedKey,
  type Page,
} from "./api";
import { featureAvailable } from "./featureAccess";
import { usageFilters, type AnalyticsFilters } from "./analyticsQuery";
import { useUsageReport } from "./useUsageReport";
import { useHomeQuery, type HomeQueryResult } from "./useHomeQuery";
import { dashboardUSD, smallUSD } from "./format";
import { Help, More } from "./Help";
import type { ValuationReport } from "./UsageValuationPanel";
import type { AlertPage } from "./alertRules";
import { HomeTrends } from "./HomeTrends";
import { HomeTryIt } from "./HomeTryIt";
import "./home.css";

const periods = ["1h", "24h", "7d", "30d"] as const;
type Period = (typeof periods)[number];

const unknown = "—";

// Spend comes from the same valuation read the Usage screen uses. It is the
// known amount only: unvalued requests are counted, never priced at zero.
function useSpend(
  config: Config,
  from?: string,
  to?: string,
  filters?: AnalyticsFilters,
) {
  const [data, setData] = useState<ValuationReport | null>(null);
  const on =
    featureAvailable(config, "usage_valuation") &&
    can(config, "analytics:read");
  const team = filters?.team ?? "";
  const organization = filters?.organization ?? "";
  useEffect(() => {
    setData(null);
    if (!on || !from || !to) return;
    const abort = new AbortController();
    const q = new URLSearchParams({ from, to, offset: "0" });
    if (team) q.set("team", team);
    else if (organization) q.set("organization", organization);
    api<ValuationReport>(`/valuation?${q}`, { signal: abort.signal })
      .then((v) => {
        if (
          !abort.signal.aborted &&
          v?.coverage &&
          (typeof v.known_amount_usd === "string" ||
            v.known_amount_usd === null)
        )
          setData(v);
      })
      .catch(() => undefined);
    return () => abort.abort();
  }, [on, from, to, team, organization]);
  return data;
}

function cell(r: HomeQueryResult | null, row: number, column: string) {
  if (!r) return null;
  const i = r.columns.indexOf(column);
  const v = i < 0 ? null : r.rows[row]?.[i];
  return v === null || v === undefined || v === "" ? null : Number(v);
}

function rangeQuery(from: string, to: string, rest: string) {
  return `/analytics/query?from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}&${rest}`;
}

// The change against the previous period of the same length; nothing when
// either side is unknown or the previous one is zero.
type Delta = { text: string; tone: "up" | "down" | "flat" } | null;
function delta(
  now: number | null | undefined,
  before: number | null | undefined,
): Delta {
  if (now === null || now === undefined) return null;
  if (before === null || before === undefined || before === 0) return null;
  const change = ((now - before) / before) * 100;
  if (Math.abs(change) < 0.5) return { text: "= vs previous", tone: "flat" };
  return {
    text: `${change > 0 ? "↑" : "↓"} ${Math.abs(change).toFixed(Math.abs(change) < 10 ? 1 : 0)}% vs previous`,
    tone: change > 0 ? "up" : "down",
  };
}

function Tile({
  label,
  value,
  detail,
  change,
  upIsBad,
  exact,
}: {
  label: string;
  value: string;
  exact?: string;
  detail?: string;
  change?: Delta;
  upIsBad?: boolean;
}) {
  // Colour only where a direction is clearly good or bad (latency, cost).
  const tone =
    !change || change.tone === "flat" || upIsBad === undefined
      ? ""
      : (change.tone === "up") === upIsBad
        ? " is-bad"
        : " is-good";
  return (
    <div className="home-tile">
      <span className="home-tile-label">{label}</span>
      <strong className="home-tile-value" title={exact}>
        {value}
      </strong>
      <span className="home-tile-detail">{detail ?? " "}</span>
      {change && (
        <span className={"home-tile-delta" + tone}>{change.text}</span>
      )}
    </div>
  );
}

type BarRow = {
  name: string;
  value: string;
  share: number;
  sub?: string;
  // The exact identifier behind a display name (a key's ID), for the tooltip.
  tip?: string;
  // A categorical colour that follows the entity (an error code), not its rank.
  color?: string;
};

const errorPalette = [
  "var(--color-chart-home-errors-1)",
  "var(--color-chart-home-errors-2)",
  "var(--color-chart-home-errors-3)",
  "var(--color-chart-home-errors-4)",
  "var(--color-chart-home-errors-5)",
];

// Each error code keeps one colour wherever it ranks: a stable hash picks a
// slot of the categorical palette, and a code whose slot is taken in the
// same list moves to the next free one.
function categoricalColors(names: string[]): Record<string, string> {
  const slots = errorPalette.length;
  const taken = new Set<number>();
  const out: Record<string, string> = {};
  for (const name of [...names].sort()) {
    let h = 0;
    for (const c of name) h = (h * 31 + c.charCodeAt(0)) >>> 0;
    let slot = h % slots;
    for (let i = 0; i < slots && taken.has(slot); i++)
      slot = (slot + 1) % slots;
    taken.add(slot);
    out[name] = errorPalette[slot];
  }
  return out;
}

function Bars({ rows, bad }: { rows: BarRow[]; bad?: boolean }) {
  return (
    <ol className="home-bars">
      {rows.map((r) => (
        <li key={r.name}>
          <span className="home-bar-name" title={r.tip ?? r.name}>
            {r.name || "(none)"}
            {r.sub && <small>{r.sub}</small>}
          </span>
          <span className="home-bar-track" aria-hidden="true">
            <span
              className={bad && !r.color ? "is-bad" : undefined}
              style={{
                width: `${Math.max(r.share, 2)}%`,
                ...(r.color ? { background: r.color, opacity: 1 } : {}),
              }}
            />
          </span>
          <span className="home-bar-value">{r.value}</span>
        </li>
      ))}
    </ol>
  );
}

function Board({
  title,
  help,
  aside,
  children,
}: {
  title: string;
  help?: string;
  aside?: React.ReactNode;
  children: React.ReactNode;
}) {
  return (
    <section className="panel home-board" aria-label={title}>
      <div className="panel-head">
        <div className="heading-with-help">
          <h3>{title}</h3>
          {help && <Help>{help}</Help>}
        </div>
        {aside}
      </div>
      <div className="home-board-body">{children}</div>
    </section>
  );
}

export function HomePage({
  config,
  csrf,
  onNavigate,
}: {
  config: Config;
  csrf: string;
  onNavigate: (page: Page) => void;
}) {
  const [period, setPeriod] = useState<Period>("7d");
  const filters = useMemo(
    () => ({ ...usageFilters(config), range: period }),
    [config, period],
  );
  const { report, loading, error } = useUsageReport(config, filters);
  const spend = useSpend(config, report?.from, report?.to, filters);
  const s = report?.summary;
  const readable =
    featureAvailable(config, "usage_analytics") &&
    can(config, "analytics:read");

  const tokens = s ? s.input_tokens + s.output_tokens : undefined;
  // The valuation report includes a known zero for an empty selection.
  const estimated = spend?.coverage.estimated ?? 0;
  const known = (spend?.coverage.known ?? 0) + estimated;
  const estimatedShare = spend?.coverage.estimated_share;
  const amount = spend?.known_amount_usd ?? null;
  const partial = spend
    ? spend.coverage.partial + spend.coverage.unknown + spend.coverage.unvalued
    : 0;
  const avgCost = amount !== null && known > 0 ? Number(amount) / known : null;
  // The effective rate in the providers' own unit: dollars per million
  // tokens. Only when every request of the period has a price: dividing the
  // known amount by every token would understate the rate.
  const allPriced = !!spend && known > 0 && partial === 0;
  const noTraffic = !!s && s.requests === 0;
  // Try it shows by itself before the first request; after that it opens
  // from the header, so Home keeps fitting the window.
  const [tryOpen, setTryOpen] = useState(false);

  // The previous period of the same length, for the change on each tile.
  const span = useMemo(() => {
    if (!report?.from || !report?.to) return null;
    const from = new Date(report.from).getTime();
    const to = new Date(report.to).getTime();
    if (!Number.isFinite(from) || !Number.isFinite(to) || to <= from)
      return null;
    return {
      from: report.from,
      to: report.to,
      prevFrom: new Date(from - (to - from)).toISOString(),
      prevTo: report.from,
    };
  }, [report?.from, report?.to]);
  const previous = useHomeQuery(
    readable && span
      ? rangeQuery(
          span.prevFrom,
          span.prevTo,
          "metrics=requests,errors,total_tokens,avg_latency_ms",
        )
      : null,
  ).data;
  const prevSpend = useSpend(config, span?.prevFrom, span?.prevTo, filters);
  const prevAmount =
    prevSpend && prevSpend.known_amount_usd !== null
      ? Number(prevSpend.known_amount_usd)
      : null;
  const prevKnown =
    (prevSpend?.coverage.known ?? 0) + (prevSpend?.coverage.estimated ?? 0);
  const prevAvgCost =
    prevAmount !== null && prevKnown > 0 ? prevAmount / prevKnown : null;

  // Errors: the rate and the main codes in the period.
  const errorRate = s && s.requests > 0 ? (s.errors / s.requests) * 100 : null;
  const codes = useHomeQuery(
    readable && span && s && s.errors > 0
      ? rangeQuery(
          span.from,
          span.to,
          "group_by=error_code&non_empty=error_code&metrics=requests&order_by=requests&limit=5",
        )
      : null,
  );
  const errorRowsRaw: BarRow[] | null = codes.data
    ? codes.data.rows.map((row, i) => {
        const n = cell(codes.data, i, "requests") ?? 0;
        return {
          name: String(row[codes.data!.columns.indexOf("error_code")] ?? ""),
          value: number(n),
          share: s && s.errors > 0 ? (n / s.errors) * 100 : 0,
        };
      })
    : null;

  const errorColors = categoricalColors(
    (errorRowsRaw || []).map((r) => r.name),
  );
  const errorRows = errorRowsRaw?.map((r) => ({
    ...r,
    color: errorColors[r.name],
  }));

  // Spend by provider: known cost only (usage valuation).
  const valuationOn = featureAvailable(config, "usage_valuation");
  const byProvider = useHomeQuery(
    readable && span && valuationOn && !noTraffic
      ? rangeQuery(
          span.from,
          span.to,
          "group_by=provider&metrics=cost_usd,requests&order_by=cost_usd&limit=5",
        )
      : null,
  );
  const providerRows: BarRow[] | null = byProvider.data
    ? (() => {
        const d = byProvider.data;
        const list = d.rows
          .map((row, i) => ({
            name: String(row[d.columns.indexOf("provider")] ?? ""),
            cost: cell(d, i, "cost_usd"),
          }))
          .filter((r) => r.cost !== null && r.cost > 0);
        const total = list.reduce((n, r) => n + (r.cost ?? 0), 0);
        return list.map((r) => ({
          name: r.name,
          value: dashboardUSD(r.cost ?? 0).text,
          share: total > 0 ? ((r.cost ?? 0) / total) * 100 : 0,
        }));
      })()
    : null;

  // Latency tail, time to first byte and cache answers for the period.
  const extra = useHomeQuery(
    readable && span && !noTraffic
      ? rangeQuery(span.from, span.to, "metrics=requests,p95_latency_ms")
      : null,
  ).data;
  // Cache hits need their own flag; off, the tile reads "not measured".
  const cached = useHomeQuery(
    readable &&
      span &&
      !noTraffic &&
      featureAvailable(config, "cache_hit_savings")
      ? rangeQuery(span.from, span.to, "metrics=cache_hits")
      : null,
  ).data;
  // The provider's own prompt cache: the share of prompt tokens it read from
  // its cache (measured without a flag, over the calls that reported it).
  const promptCache = useHomeQuery(
    readable && span && !noTraffic
      ? rangeQuery(
          span.from,
          span.to,
          "metrics=cache_read_tokens,prompt_tokens,prompt_token_reports",
        )
      : null,
  ).data;
  const cacheRead = cell(promptCache, 0, "cache_read_tokens");
  const promptTotal = cell(promptCache, 0, "prompt_tokens");
  const cacheShare =
    cacheRead !== null && promptTotal ? (cacheRead / promptTotal) * 100 : null;
  // The exact rate per million tokens: the cost and tokens of the requests
  // whose price is complete (pricing_coverage), so unpriced requests neither
  // hide the rate nor dilute it.
  const pricedOnly = useHomeQuery(
    readable &&
      span &&
      !noTraffic &&
      featureAvailable(config, "pricing_coverage")
      ? rangeQuery(
          span.from,
          span.to,
          "metrics=cost_usd,total_tokens,priced_requests",
        )
      : null,
  ).data;
  const pricedCost = cell(pricedOnly, 0, "cost_usd");
  const pricedTokens = cell(pricedOnly, 0, "total_tokens");
  const pricedCount = cell(pricedOnly, 0, "priced_requests");
  // The average known cost of one priced request.
  const perRequest =
    pricedCost !== null && pricedCount ? pricedCost / pricedCount : avgCost;
  const ratePerM =
    pricedCost !== null && pricedTokens
      ? (pricedCost / pricedTokens) * 1e6
      : allPriced && tokens && amount !== null
        ? (Number(amount) / tokens) * 1e6
        : null;
  const ttfb = useHomeQuery(
    readable && span && !noTraffic && featureAvailable(config, "request_timing")
      ? rangeQuery(span.from, span.to, "metrics=avg_ttfb_ms")
      : null,
  ).data;
  const p95 = cell(extra, 0, "p95_latency_ms");
  const cacheHits = cell(cached, 0, "cache_hits");
  const firstByte = cell(ttfb, 0, "avg_ttfb_ms");

  // Status classes of the period: 2xx, 4xx, 5xx.
  const classes = useHomeQuery(
    readable &&
      span &&
      s &&
      s.errors > 0 &&
      featureAvailable(config, "analytics_status_breakdown")
      ? rangeQuery(span.from, span.to, "group_by=status_class&metrics=requests")
      : null,
  ).data;
  const classRows = classes
    ? classes.rows
        .map((row, i) => ({
          name: String(row[classes.columns.indexOf("status_class")] ?? ""),
          n: cell(classes, i, "requests") ?? 0,
        }))
        .filter((r) => r.name)
        .sort((a, b) => a.name.localeCompare(b.name))
    : [];

  // Who uses the gateway: teams and keys by requests.
  const ranked = (dimension: string) =>
    readable && span && !noTraffic
      ? rangeQuery(
          span.from,
          span.to,
          `group_by=${dimension}&metrics=requests,total_tokens&order_by=requests&limit=5`,
        )
      : null;
  const byTeam = useHomeQuery(ranked("team")).data;
  const byKey = useHomeQuery(ranked("key_id")).data;
  // Display names, as the Virtual keys and Teams pages show them: a key by
  // its alias, a team by its name; the ID stays in the tooltip.
  const [names, setNames] = useState<{
    keys: Record<string, string>;
    teams: Record<string, string>;
  }>({ keys: {}, teams: {} });
  const [keyInventory, setKeyInventory] = useState<{
    config: Config;
    items: ManagedKey[] | null;
  }>();
  useEffect(() => {
    const abort = new AbortController();
    const keys: Record<string, string> = {};
    for (const k of config.keys || []) keys[k.id] = k.id;
    const teams: Record<string, string> = {};
    void Promise.all([
      can(config, "keys:read")
        ? api<{ data: ManagedKey[] | null }>("/keys", {
            signal: abort.signal,
          })
            .then((r) => {
              const items = r.data ?? [];
              for (const k of items) if (k.alias) keys[k.id] = k.alias;
              if (!abort.signal.aborted) setKeyInventory({ config, items });
            })
            .catch(() => {
              if (!abort.signal.aborted)
                setKeyInventory({ config, items: null });
            })
        : undefined,
      can(config, "teams:read")
        ? api<{ data: { id: string; name?: string }[] }>("/teams", {
            signal: abort.signal,
          })
            .then((r) => {
              for (const t of r.data) if (t.name) teams[t.id] = t.name;
            })
            .catch(() => undefined)
        : undefined,
    ]).then(() => {
      if (!abort.signal.aborted) setNames({ keys, teams });
    });
    return () => abort.abort();
  }, [config]);
  const rankedRows = (
    d: HomeQueryResult | null,
    dimension: string,
    label: (id: string) => string = (id) => id,
  ): BarRow[] => {
    if (!d) return [];
    const total = d.rows.reduce(
      (n, _, i) => n + (cell(d, i, "requests") ?? 0),
      0,
    );
    return d.rows.map((row, i) => {
      const n = cell(d, i, "requests") ?? 0;
      return {
        name: label(String(row[d.columns.indexOf(dimension)] ?? "")),
        tip: String(row[d.columns.indexOf(dimension)] ?? ""),
        value: `${number(n)} req · ${compact(cell(d, i, "total_tokens") ?? 0)} tok`,
        share: total > 0 ? (n / total) * 100 : 0,
      };
    });
  };
  const teamRows = rankedRows(byTeam, "team", (id) => names.teams[id] || id);
  // The real model behind an alias (its first target's upstream model), so
  // the rankings name what was called, not the gateway's alias.
  const realModel = (alias: string) => {
    const exact = config.models?.find((m) => m.id === alias)?.targets?.[0];
    if (exact) return exact.model;
    // A model called through a wildcard alias ("anthropic/*") is recorded as
    // "anthropic/claude-haiku-5-5": its real model is the part after it.
    const wildcard = config.models?.find(
      (m) => m.id.endsWith("/*") && alias.startsWith(m.id.slice(0, -1)),
    );
    return wildcard ? alias.slice(wildcard.id.length - 1) : alias;
  };
  // The slowest models: p95 latency per model in the period.
  const slow = useHomeQuery(
    readable && span && !noTraffic
      ? rangeQuery(
          span.from,
          span.to,
          // Successful requests only: a refusal answered in milliseconds
          // says nothing about how fast the model is.
          "group_by=model&metrics=requests,p95_latency_ms&order_by=p95_latency_ms&limit=5" +
            (featureAvailable(config, "analytics_status_breakdown")
              ? "&status_class=2xx"
              : ""),
        )
      : null,
  ).data;
  const slowRows: BarRow[] = slow
    ? (() => {
        const list = slow.rows
          .map((row, i) => ({
            name: String(row[slow.columns.indexOf("model")] ?? ""),
            p95: cell(slow, i, "p95_latency_ms"),
          }))
          // A request refused before any model (no name, no latency) is not ranked.
          .filter((r) => r.name && r.p95 !== null && r.p95 > 0) as {
          name: string;
          p95: number;
        }[];
        // Aliases that call the same model show once, at the slowest p95.
        const slowest = new Map<string, number>();
        for (const r of list) {
          const name = realModel(r.name);
          slowest.set(name, Math.max(slowest.get(name) ?? 0, r.p95));
        }
        const top = Math.max(1, ...slowest.values());
        return [...slowest]
          .sort((a, b) => b[1] - a[1])
          .map(([name, p95]) => ({
            name,
            value: `${number(Math.round(p95))} ms`,
            share: (p95 / top) * 100,
          }));
      })()
    : [];
  const keyRows = rankedRows(byKey, "key_id", (id) => names.keys[id] || id);

  // Open alerts, when alert rules are on and the role reads them.
  const alertsOn =
    featureAvailable(config, "alert_rules") && can(config, "alerts:read");
  const [openAlerts, setOpenAlerts] = useState<number | null>(null);
  useEffect(() => {
    setOpenAlerts(null);
    if (!alertsOn) return;
    const abort = new AbortController();
    api<AlertPage>("/alerts?state=open", { signal: abort.signal })
      .then((page) => {
        if (!abort.signal.aborted)
          setOpenAlerts(page.counts?.open ?? page.data.length);
      })
      .catch(() => undefined);
    return () => abort.abort();
  }, [alertsOn]);

  // Top models by share of tokens.
  const modelRows: BarRow[] = report
    ? (() => {
        // Aliases that call the same model add up under its name.
        const byReal = new Map<string, number>();
        for (const r of report.by_model) {
          const name = realModel(r.name);
          byReal.set(
            name,
            (byReal.get(name) ?? 0) + r.input_tokens + r.output_tokens,
          );
        }
        const all = [...byReal]
          .map(([name, tokens]) => ({ name, tokens }))
          .filter((r) => r.tokens > 0)
          .sort((a, b) => b.tokens - a.tokens);
        const total = all.reduce((n, r) => n + r.tokens, 0);
        return all.slice(0, 5).map((r) => {
          const share = total > 0 ? (r.tokens / total) * 100 : 0;
          return {
            name: r.name,
            value: `${compact(r.tokens)} · ${share.toFixed(share < 10 ? 1 : 0)}%`,
            share,
          };
        });
      })()
    : [];

  // Why a value reads "not measured": the flags that turn each one on, and
  // requests recorded before a price existed. Folded above the tiles.
  const on = (id: string) => featureAvailable(config, id);
  // Each item says the same three things: the card it affects, what turning
  // it on measures, and what the card shows while it is off.
  const gaps: {
    card: string;
    flag?: string;
    gives: string;
    without: string;
    prices?: boolean;
  }[] = [];
  if (!on("usage_valuation"))
    gaps.push({
      card: "Spend · Unit cost · Top 5 providers by spend",
      flag: "usage_valuation",
      gives: "Values each request at its model's price when it runs.",
      without:
        "These cards show —. No cost is recorded, and none is shown as zero.",
    });
  else if (!on("automatic_price_catalog"))
    gaps.push({
      card: "Spend · Unit cost",
      flag: "automatic_price_catalog",
      gives: "Prices every model from the public catalogs.",
      without: "Only models with a manual price in the price book get a cost.",
    });
  else if (!on("price_source_cost_map") && !on("price_source_modelsdev"))
    gaps.push({
      card: "Spend · Unit cost",
      flag: "price_source_cost_map · price_source_modelsdev",
      gives: "The public catalogs automatic pricing reads its prices from.",
      without: "No model gets an automatic price.",
    });
  if (!on("cache_hit_savings"))
    gaps.push({
      card: "Prompt cache",
      flag: "cache_hit_savings",
      gives:
        "Counts the answers the gateway's own cache serves and what each saved (the alias also needs a cache policy).",
      without: "Only the provider's prompt cache is shown.",
    });
  if (!on("request_timing"))
    gaps.push({
      card: "Avg latency",
      flag: "request_timing",
      gives: "Measures the time until the first byte of each answer.",
      without: "Only the average and p95 total latency are shown.",
    });
  if (partial > 0)
    gaps.push({
      card: "Spend · Unit cost",
      gives: `${number(partial)} requests in this period have no cost: a failed request has nothing to charge, and the others ran before their model had a price (a cost is fixed when the request runs).`,
      without:
        "Spend counts only priced requests; the unit cost leaves these out.",
      prices: true,
    });
  const flagsOff = gaps.filter((g) => g.flag).length;

  return (
    <div className="home-page">
      <div className="page-heading">
        <div>
          <div className="heading-with-help">
            <h1>Home</h1>
            <Help label="About Home">
              Totals for the selected period across your gateway. Open Usage for
              filters, timelines and exports.
            </Help>
          </div>
        </div>
        <div className="home-actions">
          {alertsOn && openAlerts !== null && openAlerts > 0 && (
            <button
              type="button"
              className="home-alert-pill"
              onClick={() => onNavigate("alert_inbox")}
            >
              {number(openAlerts)} open alert{openAlerts === 1 ? "" : "s"}
            </button>
          )}
          <div className="home-periods" role="group" aria-label="Period">
            {periods.map((p) => (
              <button
                key={p}
                type="button"
                aria-pressed={p === period}
                onClick={() => setPeriod(p)}
              >
                {p}
              </button>
            ))}
          </div>
          {!noTraffic && (
            <button
              type="button"
              className="identity-button"
              aria-expanded={tryOpen}
              title="Send a test chat request through the gateway"
              onClick={() => setTryOpen((open) => !open)}
            >
              <Send size={14} />
              Test request
            </button>
          )}
          <button
            type="button"
            className="identity-button primary"
            onClick={() => {
              // #/keys?new=1 opens the keys page with its create form open.
              window.location.hash = "#/keys?new=1";
            }}
          >
            <KeyRound size={14} />
            Create virtual key
          </button>
        </div>
      </div>

      {(noTraffic || tryOpen) && (
        <HomeTryIt
          key={JSON.stringify([
            csrf,
            config.version,
            config.admin_user_id,
            config.admin_role,
            config.admin_organization_id,
            config.viewer_team_ids,
            config.permissions,
            config.features.playground,
            config.features[config.inference_capability_flags?.chat],
          ])}
          config={config}
          csrf={csrf}
          keyInventory={
            !can(config, "keys:read") || !config.features.identity_management
              ? null
              : keyInventory?.config === config
                ? keyInventory.items
                : undefined
          }
        />
      )}

      {!readable ? (
        <p className="home-muted">
          Usage is not available for this role or gateway.
        </p>
      ) : error ? (
        <p role="alert" className="home-muted">
          {error}
        </p>
      ) : (
        <>
          {gaps.length > 0 && (
            <div className="home-gaps">
              <More
                summary="Why some values show —"
                hint={[
                  flagsOff > 0
                    ? `${flagsOff} feature flag${flagsOff === 1 ? "" : "s"} off`
                    : "",
                  partial > 0 ? `${number(partial)} requests without cost` : "",
                ]
                  .filter(Boolean)
                  .join(" · ")}
              >
                <ul className="home-gaps-list">
                  {gaps.map((g, i) => (
                    <li key={i}>
                      <div className="home-gaps-card">
                        <strong>{g.card}</strong>
                        {g.flag && <code>{g.flag}</code>}
                      </div>
                      <div className="home-gaps-text">
                        <span>
                          <em>{g.flag ? "Turn on to: " : "Why: "}</em>
                          {g.gives}
                        </span>
                        <span>
                          <em>{g.flag ? "While off: " : "Effect: "}</em>
                          {g.without}
                          {g.prices && (
                            <>
                              {" "}
                              <button
                                type="button"
                                className="home-link"
                                onClick={() => onNavigate("models")}
                              >
                                Set missing prices <ArrowRight size={12} />
                              </button>
                            </>
                          )}
                        </span>
                      </div>
                    </li>
                  ))}
                </ul>
                {flagsOff > 0 && (
                  <button
                    type="button"
                    className="identity-button"
                    onClick={() => onNavigate("configuration")}
                  >
                    Turn them on in Settings &amp; sources
                  </button>
                )}
              </More>
            </div>
          )}
          <div className="home-tiles" aria-busy={loading}>
            <Tile
              label="Spend"
              value={
                amount === null
                  ? "Unavailable"
                  : Number(amount) === 0
                    ? "US$0.00"
                    : dashboardUSD(Number(amount)).text
              }
              exact={
                amount !== null ? dashboardUSD(Number(amount)).exact : undefined
              }
              detail={
                spend?.coverage.events === 0
                  ? "No requests yet"
                  : amount === null
                    ? partial > 0
                      ? "Historical cost unavailable"
                      : "Valuation unavailable"
                    : estimated > 0
                      ? estimatedShare == null
                        ? `${number(estimated)} estimated requests`
                        : `${(Number(estimatedShare) * 100).toFixed(1)}% of spend estimated`
                      : partial > 0
                        ? `${number(known)} priced · ${number(partial)} without price`
                        : `${number(known)} priced`
              }
              change={delta(
                amount !== null ? Number(amount) : null,
                prevAmount,
              )}
            />
            <Tile
              label="Requests"
              value={s ? number(s.requests) : unknown}
              detail={
                s
                  ? `${number(s.success)} ok · ${number(s.errors)} failed`
                  : undefined
              }
              change={delta(s?.requests, cell(previous, 0, "requests"))}
            />
            <Tile
              label="Tokens"
              value={tokens !== undefined ? compact(tokens) : unknown}
              detail={
                s
                  ? `${compact(s.input_tokens)} in · ${compact(s.output_tokens)} out`
                  : undefined
              }
              change={delta(tokens, cell(previous, 0, "total_tokens"))}
            />
            <Tile
              label="Unit cost"
              value={
                ratePerM === null && noTraffic
                  ? "—"
                  : ratePerM !== null
                    ? dashboardUSD(ratePerM).text
                    : "Unavailable"
              }
              exact={
                avgCost !== null
                  ? `${dashboardUSD(avgCost).exact} per request on average`
                  : undefined
              }
              detail={
                ratePerM === null && noTraffic
                  ? "No requests yet"
                  : ratePerM === null
                    ? amount === null
                      ? "Not measured"
                      : `${number(partial)} requests without price`
                    : `per 1M tokens${perRequest !== null ? `\nper request = ${smallUSD(perRequest)}` : ""}`
              }
              change={
                ratePerM !== null && allPriced
                  ? delta(avgCost, prevAvgCost)
                  : null
              }
              upIsBad
            />
            <Tile
              label="Avg latency"
              value={
                s && s.requests > 0 && s.average_latency_ms > 0
                  ? `${number(Math.round(s.average_latency_ms))} ms`
                  : unknown
              }
              detail={
                s && s.requests > 0 && s.average_latency_ms > 0
                  ? [
                      p95 !== null ? `p95 ${number(Math.round(p95))} ms` : "",
                      firstByte !== null
                        ? `1st byte ${number(Math.round(firstByte))} ms`
                        : "",
                    ]
                      .filter(Boolean)
                      .join(" · ") || undefined
                  : "not measured"
              }
              change={delta(
                s && s.requests > 0 && s.average_latency_ms > 0
                  ? s.average_latency_ms
                  : null,
                cell(previous, 0, "avg_latency_ms"),
              )}
              upIsBad
            />
            <Tile
              label="Prompt cache"
              value={
                cacheShare !== null ? `${cacheShare.toFixed(1)}%` : unknown
              }
              exact={
                cacheRead !== null && promptTotal
                  ? `${number(cacheRead)} of ${number(promptTotal)} prompt tokens read from the provider's cache`
                  : undefined
              }
              detail={[
                cacheShare !== null ? "of prompt tokens" : "not reported",
                cacheHits !== null ? `${number(cacheHits)} gateway hits` : "",
              ]
                .filter(Boolean)
                .join(" · ")}
            />
          </div>

          {!noTraffic && span && (
            <HomeTrends
              from={span.from}
              to={span.to}
              period={period}
              cost={valuationOn}
            />
          )}

          {noTraffic ? (
            <section className="panel home-empty">
              <p>No requests in this period yet.</p>
            </section>
          ) : (
            report && (
              <div className="home-boards">
                <Board
                  title="Errors"
                  help="The error rate, the requests by status class and the 5 most frequent error codes in the period. Open Logs to see each request."
                  aside={
                    <strong
                      className={
                        "home-error-rate" +
                        (errorRate !== null && errorRate >= 5 ? " is-bad" : "")
                      }
                    >
                      {errorRate === null
                        ? unknown
                        : `${errorRate.toFixed(errorRate < 10 ? 1 : 0)}%`}
                    </strong>
                  }
                >
                  {classRows.length > 0 && (
                    <div className="home-chips">
                      {classRows.map((c) => (
                        <span
                          key={c.name}
                          className={
                            "home-chip" +
                            (/^[45]/.test(c.name) ? " is-bad" : "")
                          }
                        >
                          {c.name} · {number(c.n)}
                        </span>
                      ))}
                    </div>
                  )}
                  {!s || s.errors === 0 ? (
                    <p className="home-muted">No failed requests.</p>
                  ) : errorRows && errorRows.length > 0 ? (
                    <Bars rows={errorRows} bad />
                  ) : (
                    <p className="home-muted">
                      {number(s.errors)} failed requests
                      {codes.failed ? "; error codes not available." : "."}
                    </p>
                  )}
                </Board>
                <Board
                  title="Top 5 providers by spend"
                  help="Known cost only: requests without a price are not counted as zero."
                >
                  {!valuationOn || byProvider.failed ? (
                    <p className="home-muted">
                      Not measured: usage valuation is off.
                    </p>
                  ) : providerRows && providerRows.length > 0 ? (
                    <Bars rows={providerRows} />
                  ) : (
                    <p className="home-muted">No priced requests yet.</p>
                  )}
                </Board>
                <Board
                  title="Top 5 models"
                  help="The 5 models with the largest share of tokens in the period."
                >
                  {modelRows.length > 0 ? (
                    <Bars rows={modelRows} />
                  ) : (
                    <p className="home-muted">No token usage reported.</p>
                  )}
                </Board>
                <Board
                  title="Top 5 teams"
                  help="The 5 teams with the most requests in the period, with their tokens."
                >
                  {teamRows.length > 0 ? (
                    <Bars rows={teamRows} />
                  ) : (
                    <p className="home-muted">No team usage reported.</p>
                  )}
                </Board>
                <Board
                  title="Top 5 keys"
                  help="The 5 keys with the most requests in the period, by the name the Virtual keys page shows; the key ID is in the tooltip."
                >
                  {keyRows.length > 0 ? (
                    <Bars rows={keyRows} />
                  ) : (
                    <p className="home-muted">No key usage reported.</p>
                  )}
                </Board>
                <Board
                  title="5 slowest models"
                  help="The 5 models with the highest 95th percentile latency in the period, over successful requests only."
                >
                  {slowRows.length > 0 ? (
                    <Bars rows={slowRows} />
                  ) : (
                    <p className="home-muted">No latency reported.</p>
                  )}
                </Board>
              </div>
            )
          )}
        </>
      )}
    </div>
  );
}
