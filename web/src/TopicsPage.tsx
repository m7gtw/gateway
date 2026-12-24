import { useEffect, useState } from "react";
import { RefreshCw, TriangleAlert } from "lucide-react";
import { api, can, type Config } from "./api";
import { Empty } from "./components";
import {
  formatLedgerCost,
  ledgerCostTitle,
  localTime,
  utcTitle,
} from "./format";
import { TopicDetailView, type EvaluatorDraft } from "./TopicDetail";
import {
  TopicFacets,
  TopicFindings,
  TopicRunHistory,
  TopicSettings,
} from "./TopicsAdmin";
import { TopicsMapDialog } from "./TopicsMapDialog";
import { TopicsScatter, TopicsTable, TopicsTreemap } from "./TopicsViews";
import {
  count,
  mapActions,
  mapScope,
  mapStatus,
  money,
  parseTopicsHash,
  sampleRateText,
  topicsHref,
  unitCountsText,
  type TopicFacet,
  type TopicList,
  type TopicMap,
  type TopicMapList,
  type TopicPoints,
  type TopicsAddress,
  type TopicsTab,
  type TopicsView,
} from "./topicsModel.ts";
import { tabKeys } from "./tabKeys";
import "./traces.css";
import "./topics.css";

// The Topics screen (flag topics): what the traffic is about.
// A map reads the units (traces, sessions or agent runs) that match its
// filter; each unit is summarised per facet and the summaries are grouped
// into topics. The server scopes every map to the reader's teams and
// decides who reads summary text; this screen only asks and draws.

export const topicsOffText =
  "Topics are turned off. An administrator can turn on the topics feature (it needs evals and span_store) under Settings, Features.";

type ApiError = Error & {
  status?: number;
  body?: { error?: { code?: string } };
};

const tabLabels: Record<TopicsTab, string> = {
  explore: "Maps and topics",
  facets: "Facets",
  findings: "Findings",
  settings: "Settings",
};

const ranges: { id: string; label: string; days: number }[] = [
  { id: "1d", label: "Past 24 hours", days: 1 },
  { id: "7d", label: "Past 7 days", days: 7 },
  { id: "30d", label: "Past 30 days", days: 30 },
];

export function TopicsPage({
  config,
  csrf,
  onOpenTraces,
  onOpenAlerts,
  onEvaluatorDraft,
}: {
  config: Config;
  csrf: string;
  onOpenTraces?: (query: string) => void;
  onOpenAlerts?: () => void;
  onEvaluatorDraft?: (draft: EvaluatorDraft) => void;
}) {
  const [address, setAddress] = useState<TopicsAddress>(() =>
    parseTopicsHash(window.location.hash),
  );
  useEffect(() => {
    const onHash = () => setAddress(parseTopicsHash(window.location.hash));
    window.addEventListener("hashchange", onHash);
    window.addEventListener("popstate", onHash);
    return () => {
      window.removeEventListener("hashchange", onHash);
      window.removeEventListener("popstate", onHash);
    };
  }, []);
  // A choice inside the screen (a map, a facet, a view) replaces the entry;
  // opening a topic goes into history, so Back returns to the list.
  const go = (patch: Partial<TopicsAddress>, push = false) => {
    const next = { ...address, ...patch };
    setAddress(next);
    const hash = topicsHref(next);
    if (window.location.hash === hash) return;
    if (push) window.history.pushState(null, "", hash);
    else window.history.replaceState(null, "", hash);
  };

  if (address.topic)
    return (
      <TopicDetailView
        key={address.topic}
        topicID={address.topic}
        back={{ map: address.map, facet: address.facet, view: address.view }}
        config={config}
        csrf={csrf}
        onOpenTraces={onOpenTraces}
        onEvaluatorDraft={onEvaluatorDraft}
      />
    );

  return (
    <div className="topics-page">
      <div
        className="span-toggle topics-tabs"
        role="tablist"
        aria-label="Topics sections"
        onKeyDown={tabKeys}
      >
        {(Object.keys(tabLabels) as TopicsTab[]).map((t) => (
          <button
            key={t}
            type="button"
            role="tab"
            aria-selected={address.tab === t}
            onClick={() => go({ tab: t })}
          >
            {tabLabels[t]}
          </button>
        ))}
      </div>
      {address.tab === "explore" && (
        <TopicsExplore config={config} csrf={csrf} address={address} go={go} />
      )}
      {address.tab === "facets" && <TopicFacets config={config} csrf={csrf} />}
      {address.tab === "findings" && (
        <TopicFindings config={config} onOpenAlerts={onOpenAlerts} />
      )}
      {address.tab === "settings" && (
        <TopicSettings config={config} csrf={csrf} />
      )}
    </div>
  );
}

function TopicsExplore({
  config,
  csrf,
  address,
  go,
}: {
  config: Config;
  csrf: string;
  address: TopicsAddress;
  go: (patch: Partial<TopicsAddress>, push?: boolean) => void;
}) {
  const canManage = can(config, "topics:manage");
  const [maps, setMaps] = useState<TopicMapList | null>(null);
  const [error, setError] = useState("");
  const [disabled, setDisabled] = useState(false);
  const [loading, setLoading] = useState(false);
  const [tick, setTick] = useState(0);
  const [dialog, setDialog] = useState<"" | "live" | "snapshot" | "delete">("");
  const [notice, setNotice] = useState<{ text: string; ok: boolean } | null>(
    null,
  );
  const [busy, setBusy] = useState(false);
  const [detail, setDetail] = useState<TopicMap | null>(null);
  const [facetNames, setFacetNames] = useState<Record<string, string>>({});
  const [list, setList] = useState<TopicList | null>(null);
  const [listError, setListError] = useState("");
  const [points, setPoints] = useState<TopicPoints | null>(null);
  const [pointsError, setPointsError] = useState("");
  const [range, setRange] = useState("7d");
  const [showUnassigned, setShowUnassigned] = useState(false);

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    api<TopicMapList>("/topics/maps", { signal: controller.signal })
      .then((r) => {
        setMaps({ ...r, maps: r.maps ?? [] });
        setDisabled(false);
        setError("");
      })
      .catch((e: ApiError) => {
        if (controller.signal.aborted) return;
        setMaps(null);
        if (e.status === 404 && e.body?.error?.code === "feature_disabled")
          setDisabled(true);
        else setError(e.message);
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
  }, [tick]);
  useEffect(() => {
    const controller = new AbortController();
    api<{ facets: TopicFacet[] }>("/topics/facets", {
      signal: controller.signal,
    })
      .then((r) =>
        setFacetNames(
          Object.fromEntries((r.facets ?? []).map((f) => [f.key, f.name])),
        ),
      )
      .catch(() => undefined);
    return () => controller.abort();
  }, []);

  const selected =
    maps?.maps.find((m) => m.id === address.map) ?? maps?.maps[0] ?? null;
  const mapID = selected?.id ?? "";
  const facet =
    selected && selected.facets.includes(address.facet)
      ? address.facet
      : (selected?.facets[0] ?? "");
  const live = selected?.kind === "live";

  // The selected map's counts and spend come from its own read.
  useEffect(() => {
    setDetail(null);
    if (!mapID) return;
    const controller = new AbortController();
    api<TopicMap>(`/topics/maps/${encodeURIComponent(mapID)}`, {
      signal: controller.signal,
    })
      .then(setDetail)
      .catch(() => undefined);
    return () => controller.abort();
  }, [mapID, tick]);

  useEffect(() => {
    setList(null);
    setListError("");
    if (!mapID || !facet) return;
    const controller = new AbortController();
    const q = new URLSearchParams({ facet });
    // A snapshot is read over its own window; a live map over the range.
    const days = ranges.find((r) => r.id === range)?.days ?? 7;
    if (live && days !== 7) {
      const to = Date.now();
      q.set("from", new Date(to - days * 86400000).toISOString());
      q.set("to", new Date(to).toISOString());
    }
    api<TopicList>(`/topics/maps/${encodeURIComponent(mapID)}/topics?${q}`, {
      signal: controller.signal,
    })
      .then((r) => setList({ ...r, topics: r.topics ?? [] }))
      .catch((e: Error) => {
        if (!controller.signal.aborted) setListError(e.message);
      });
    return () => controller.abort();
  }, [mapID, facet, range, live, tick]);

  useEffect(() => {
    setPoints(null);
    setPointsError("");
    if (!mapID || !facet || address.view !== "scatter") return;
    const controller = new AbortController();
    api<TopicPoints>(
      `/topics/maps/${encodeURIComponent(mapID)}/points?facet=${encodeURIComponent(facet)}`,
      { signal: controller.signal },
    )
      .then((r) => setPoints({ ...r, points: r.points ?? [] }))
      .catch((e: Error) => {
        if (!controller.signal.aborted) setPointsError(e.message);
      });
    return () => controller.abort();
  }, [mapID, facet, address.view, tick]);

  if (disabled) return <Empty label={topicsOffText} />;

  const act = async (
    path: string,
    init: RequestInit,
    done: string,
  ): Promise<boolean> => {
    setBusy(true);
    setNotice(null);
    try {
      await api(path, init, csrf);
      setNotice({ text: done, ok: true });
      setTick((n) => n + 1);
      return true;
    } catch (e) {
      const err = e as ApiError;
      setNotice({
        text:
          err.status === 429
            ? "This map was refreshed a moment ago. Wait for the cooldown (refresh_cooldown in the settings) before asking again."
            : err.message,
        ok: false,
      });
      return false;
    } finally {
      setBusy(false);
    }
  };
  const topicHref = (id: string) =>
    topicsHref({ map: mapID, facet, view: address.view, topic: id });
  const openTopic = (id: string) => go({ map: mapID, facet, topic: id }, true);
  const shown = detail?.id === mapID ? detail : selected;
  const status = shown ? mapStatus(shown) : null;
  const actions = shown ? mapActions(shown) : null;
  const manages = canManage && !!shown?.can_manage;

  return (
    <>
      <div className="page-heading topics-head">
        <p className="drawer-intro">
          A map groups the traffic that matches its filter into topics, one set
          per facet. Pick a map, then a facet.
        </p>
        <div className="topics-head-actions">
          {canManage && (
            <>
              <button
                type="button"
                className="identity-button primary"
                onClick={() => setDialog("live")}
              >
                New live map
              </button>
              <button
                type="button"
                className="identity-button"
                onClick={() => setDialog("snapshot")}
              >
                New snapshot
              </button>
            </>
          )}
          <button
            type="button"
            className="icon-button"
            aria-label="Reload"
            title="Reload"
            onClick={() => setTick((n) => n + 1)}
          >
            <RefreshCw size={15} className={loading ? "spinning" : undefined} />
          </button>
        </div>
      </div>

      {error && (
        <div className="journey-error" role="alert">
          {error}
        </div>
      )}
      {notice && (
        <div
          className={
            notice.ok ? "success-banner topics-notice" : "journey-error"
          }
          role={notice.ok ? "status" : "alert"}
        >
          {notice.text}
        </div>
      )}
      {maps && !maps.models_configured && (
        <div className="topics-callout is-warning" role="note">
          <TriangleAlert size={15} aria-hidden="true" />
          <span>
            No summary and embedding model is named yet. Set{" "}
            <code>summary_model</code> and <code>embedding_model</code> under
            Settings before creating a map; only a map of the Signals facet
            alone works without a model.
          </span>
        </div>
      )}

      {maps && maps.maps.length === 0 && (
        <div className="empty small topics-empty" data-records>
          <strong>No topic map yet</strong>
          <p>
            {canManage
              ? "Create a live map to start grouping the traffic of a team, or a snapshot to look at one past window. The dialog estimates what it would read and cost before anything is created."
              : "A map is created by someone with topics:manage of a team you read; its topics are listed here once it exists."}
          </p>
        </div>
      )}

      {maps && maps.maps.length > 0 && (
        <ul className="topics-maps" aria-label="Topic maps" data-records>
          {maps.maps.map((m) => {
            const s = mapStatus(m);
            return (
              <li key={m.id}>
                <button
                  type="button"
                  className="topics-map"
                  aria-pressed={m.id === mapID}
                  onClick={() => go({ map: m.id, facet: "" })}
                >
                  <span className="topics-map-title">
                    <strong>{m.name}</strong>
                    <span
                      className={`trace-chip topics-kind-${m.kind}`}
                      title={
                        m.kind === "live"
                          ? "Keeps reading new traffic and is fitted again on a schedule"
                          : "One window, fitted once and frozen"
                      }
                    >
                      {m.kind === "live" ? "LIVE" : "SNAPSHOT"}
                    </span>
                    <span className={`trace-chip topics-tone-${s.tone}`}>
                      {s.label}
                    </span>
                  </span>
                  <span className="topics-map-facts">
                    <span>{mapScope(m)}</span>
                    <span>unit: {m.unit}</span>
                    <span>sample {sampleRateText(m.sample_rate)}</span>
                    <span>
                      {m.last_fit_at
                        ? `last fit ${localTime(m.last_fit_at)}`
                        : "not fitted yet"}
                    </span>
                  </span>
                  <span className="topics-map-filter">
                    {m.filter ? <code>{m.filter}</code> : "No filter"}
                  </span>
                  {s.detail && (
                    <span className="topics-map-reason">{s.detail}</span>
                  )}
                </button>
              </li>
            );
          })}
        </ul>
      )}

      {shown && status && actions && (
        <section
          className="topics-panel topics-selected"
          aria-label="Selected map"
        >
          <div className="topics-selected-head">
            <h3>{shown.name}</h3>
            {manages && (
              <div className="topics-selected-actions">
                {actions.refresh && (
                  <button
                    type="button"
                    className="identity-button"
                    disabled={busy}
                    title="Asks for a fit now instead of waiting for the schedule"
                    onClick={() =>
                      void act(
                        `/topics/maps/${encodeURIComponent(shown.id)}/refresh`,
                        { method: "POST", body: "{}" },
                        "A fit was requested; it runs at the next worker tick.",
                      )
                    }
                  >
                    Refresh
                  </button>
                )}
                {actions.pause && (
                  <button
                    type="button"
                    className="identity-button"
                    disabled={busy}
                    onClick={() =>
                      void act(
                        `/topics/maps/${encodeURIComponent(shown.id)}`,
                        {
                          method: "PATCH",
                          body: JSON.stringify({ status: "paused" }),
                        },
                        "The map is paused: nothing is summarised until it is resumed.",
                      )
                    }
                  >
                    Pause
                  </button>
                )}
                {actions.resume && (
                  <button
                    type="button"
                    className="identity-button"
                    disabled={busy}
                    onClick={() =>
                      void act(
                        `/topics/maps/${encodeURIComponent(shown.id)}`,
                        {
                          method: "PATCH",
                          body: JSON.stringify({ status: "active" }),
                        },
                        "The map is active again.",
                      )
                    }
                  >
                    Resume
                  </button>
                )}
                <button
                  type="button"
                  className="identity-button topics-danger"
                  disabled={busy}
                  onClick={() => setDialog("delete")}
                >
                  Delete
                </button>
              </div>
            )}
          </div>
          {status.detail && shown.status !== "active" && (
            <div
              className={`topics-callout is-${status.tone === "danger" ? "danger" : "warning"}`}
              role="note"
            >
              <TriangleAlert size={15} aria-hidden="true" />
              <span>
                {status.label}: {status.detail}
              </span>
            </div>
          )}
          <dl className="topic-facts" aria-label="Map facts">
            <div>
              <dt>Kind</dt>
              <dd>{shown.kind === "live" ? "Live" : "Snapshot"}</dd>
            </div>
            <div>
              <dt>Scope</dt>
              <dd>{mapScope(shown)}</dd>
            </div>
            <div>
              <dt>Unit</dt>
              <dd>{shown.unit}</dd>
            </div>
            <div>
              <dt>Sample rate</dt>
              <dd>{sampleRateText(shown.sample_rate)}</dd>
            </div>
            <div>
              <dt>Status</dt>
              <dd>{status.label}</dd>
            </div>
            <div className="topics-fact-wide">
              <dt>Filter</dt>
              <dd>{shown.filter ? <code>{shown.filter}</code> : "None"}</dd>
            </div>
            <div className="topics-fact-wide">
              <dt>Units</dt>
              <dd>
                {detail?.id === mapID ? unitCountsText(detail.units) : "…"}
              </dd>
            </div>
            {detail?.id === mapID && detail.spend && (
              <div>
                <dt>Spend so far</dt>
                <dd title={ledgerCostTitle(detail.spend)}>
                  {formatLedgerCost(detail.spend)}
                </dd>
              </div>
            )}
            {shown.budget_usd_per_day !== undefined && (
              <div>
                <dt>Map budget per day</dt>
                <dd>{money(shown.budget_usd_per_day)}</dd>
              </div>
            )}
            <div>
              <dt>Last fit</dt>
              <dd title={shown.last_fit_at ? utcTitle(shown.last_fit_at) : ""}>
                {shown.last_fit_at ? localTime(shown.last_fit_at) : "Never"}
              </dd>
            </div>
            {shown.next_refit_at && (
              <div>
                <dt>Next refit</dt>
                <dd title={utcTitle(shown.next_refit_at)}>
                  {localTime(shown.next_refit_at)}
                </dd>
              </div>
            )}
            {shown.window_from && shown.window_to && (
              <div className="topics-fact-wide">
                <dt>Window</dt>
                <dd>
                  {localTime(shown.window_from)} to {localTime(shown.window_to)}
                </dd>
              </div>
            )}
            {shown.small_sample && (
              <div>
                <dt>Small sample</dt>
                <dd>Yes: fits from ten summaries</dd>
              </div>
            )}
            {shown.fit_requested_at && (
              <div>
                <dt>Fit requested</dt>
                <dd>{localTime(shown.fit_requested_at)}</dd>
              </div>
            )}
          </dl>
          <TopicRunHistory key={`${shown.id}:${tick}`} mapID={shown.id} />
        </section>
      )}

      {shown && (
        <section className="topics-explorer" aria-label="Topics">
          <div className="topics-controls">
            <div
              className="span-toggle"
              role="tablist"
              aria-label="Facets"
              onKeyDown={tabKeys}
            >
              {shown.facets.map((f) => (
                <button
                  key={f}
                  type="button"
                  role="tab"
                  aria-selected={f === facet}
                  onClick={() => go({ map: mapID, facet: f })}
                >
                  {facetNames[f] ?? f}
                </button>
              ))}
            </div>
            <div
              className="span-toggle"
              role="tablist"
              aria-label="View"
              onKeyDown={tabKeys}
            >
              {(["table", "treemap", "scatter"] as TopicsView[]).map((v) => (
                <button
                  key={v}
                  type="button"
                  role="tab"
                  aria-selected={address.view === v}
                  onClick={() => go({ map: mapID, facet, view: v })}
                >
                  {v === "table"
                    ? "Table"
                    : v === "treemap"
                      ? "Treemap"
                      : "Scatter"}
                </button>
              ))}
            </div>
            {live && (
              <select
                aria-label="Time range"
                className="topics-range"
                value={range}
                onChange={(e) => setRange(e.target.value)}
              >
                {ranges.map((r) => (
                  <option key={r.id} value={r.id}>
                    {r.label}
                  </option>
                ))}
              </select>
            )}
            <label className="topics-check topics-unassigned-toggle">
              <input
                type="checkbox"
                checked={showUnassigned}
                onChange={(e) => setShowUnassigned(e.target.checked)}
              />
              <span>Unassigned</span>
            </label>
          </div>
          {listError && (
            <div className="journey-error" role="alert">
              {listError}
            </div>
          )}
          {!list && !listError && (
            <p className="drawer-intro">Loading topics…</p>
          )}
          {list && (
            <>
              <p className="topics-window" aria-live="polite">
                {count(list.topics.length)}{" "}
                {list.topics.length === 1 ? "topic" : "topics"} ·{" "}
                {localTime(list.from)} to {localTime(list.to)}
                {live ? " · change is against the same length before it" : ""}
                {list.cost_shown ? "" : " · costs are not shown to your role"}
              </p>
              {showUnassigned && (
                <p className="topics-unassigned-line" role="status">
                  {list.counts
                    ? `Since the map began: ${count(list.counts.assigned)} units in a topic, ${count(list.counts.outliers)} outside every topic, ${count(list.counts.mapped)} placed by the last fit, ${count(list.counts.online)} assigned live since.`
                    : "No unit of this facet has been assigned yet."}{" "}
                  {list.unassigned
                    ? `In this window ${count(list.unassigned.units)} units are outside every topic.`
                    : "In this window no unit is outside every topic."}
                </p>
              )}
              {address.view === "table" && (
                <TopicsTable
                  list={list}
                  showUnassigned={showUnassigned}
                  href={topicHref}
                />
              )}
              {address.view === "treemap" && (
                <TopicsTreemap
                  list={list}
                  href={topicHref}
                  onOpen={openTopic}
                />
              )}
              {address.view === "scatter" &&
                (pointsError ? (
                  <div className="journey-error" role="alert">
                    {pointsError}
                  </div>
                ) : (
                  <TopicsScatter
                    list={list}
                    points={points}
                    href={topicHref}
                    onOpen={openTopic}
                  />
                ))}
            </>
          )}
        </section>
      )}

      {(dialog === "live" || dialog === "snapshot") && maps && (
        <TopicsMapDialog
          kind={dialog}
          config={config}
          csrf={csrf}
          units={maps.units ?? ["trace"]}
          onClose={(created) => {
            setDialog("");
            if (created) {
              setNotice({
                text: `Map ${created.name} was created.`,
                ok: true,
              });
              go({ map: created.id, facet: "" });
              setTick((n) => n + 1);
            }
          }}
        />
      )}
      {dialog === "delete" && shown && (
        <div
          className="modal-backdrop topics-backdrop"
          onClick={() => setDialog("")}
        >
          <div
            className="traces-dialog topics-dialog"
            role="alertdialog"
            aria-label="Delete map"
            onClick={(e) => e.stopPropagation()}
          >
            <h3>Delete map</h3>
            <p className="drawer-intro">
              Deleting <strong>{shown.name}</strong> removes its topics and
              assignments. Summaries stay until their retention ends. This
              cannot be undone.
            </p>
            <div className="traces-dialog-foot">
              <button
                type="button"
                className="identity-button"
                onClick={() => setDialog("")}
              >
                Cancel
              </button>
              <button
                type="button"
                className="identity-button topics-danger"
                disabled={busy}
                onClick={async () => {
                  const ok = await act(
                    `/topics/maps/${encodeURIComponent(shown.id)}`,
                    { method: "DELETE" },
                    `Map ${shown.name} was deleted.`,
                  );
                  setDialog("");
                  if (ok) go({ map: "", facet: "" });
                }}
              >
                Delete map
              </button>
            </div>
          </div>
        </div>
      )}
    </>
  );
}
