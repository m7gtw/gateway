import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { ArrowLeft, BellOff, Copy, EyeOff, Pin } from "lucide-react";
import { api, can, type Config } from "./api";
import { featureAvailable } from "./featureAccess";
import { localTime, utcTitle } from "./format";
import { Identifier } from "./Identifier";
import {
  changeText,
  count,
  duration,
  money,
  percent,
  summaryText,
  topicCells,
  topicChange,
  topicsHref,
  type TopicDetail,
  type TopicList,
  type TopicRow,
  type TopicSummary,
} from "./topicsModel.ts";

// One topic: what it is, how it moved, the units that represent
// it and the units in it, the models that serve it, and what a person can
// do with it. Summary text is content: the server sends it only to a
// reader with content_sent:read of the unit's team, and says so otherwise.

export type EvaluatorDraft = {
  evaluator: {
    team_id?: string;
    name: string;
    prompt: string;
    output: { data_type: string };
  };
  rule_filter: { query: string };
  note: string;
};

type Back = {
  map: string;
  facet: string;
  view?: "table" | "treemap" | "scatter";
};

function Summary({ s }: { s: TopicSummary }) {
  const t = summaryText(s);
  return (
    <span
      className={
        t.hidden
          ? "topics-summary is-hidden"
          : t.content
            ? "topics-summary is-content"
            : "topics-summary is-state"
      }
    >
      {t.hidden && <EyeOff size={12} aria-hidden="true" />}
      {t.text}
    </span>
  );
}

function CopyButton({ text, label }: { text: string; label: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <button
      type="button"
      className="identity-button"
      onClick={() => {
        void navigator.clipboard?.writeText(text).then(() => {
          setCopied(true);
          window.setTimeout(() => setCopied(false), 1500);
        });
      }}
    >
      <Copy size={13} aria-hidden="true" /> {copied ? "Copied" : label}
    </button>
  );
}

export function TopicDetailView({
  topicID,
  back,
  config,
  csrf,
  onOpenTraces,
  onEvaluatorDraft,
}: {
  topicID: string;
  back: Back;
  config: Config;
  csrf: string;
  // Opens the Traces screen with a query; absent when it is not available.
  onOpenTraces?: (query: string) => void;
  // Hands a draft to the evaluator form; absent when Evals is not available.
  onEvaluatorDraft?: (draft: EvaluatorDraft) => void;
}) {
  const [detail, setDetail] = useState<TopicDetail | null>(null);
  const [error, setError] = useState("");
  const [missing, setMissing] = useState(false);
  const [tick, setTick] = useState(0);
  const [members, setMembers] = useState<TopicSummary[]>([]);
  const [cursor, setCursor] = useState("");
  const [membersError, setMembersError] = useState("");
  const [loadingMembers, setLoadingMembers] = useState(false);
  const [dialog, setDialog] = useState<
    "" | "rename" | "merge" | "dataset" | "evaluator"
  >("");
  const [notice, setNotice] = useState("");
  const [actionError, setActionError] = useState("");
  const generation = useRef(0);

  useEffect(() => {
    const controller = new AbortController();
    generation.current++;
    setError("");
    setMissing(false);
    api<TopicDetail>(`/topics/${encodeURIComponent(topicID)}`, {
      signal: controller.signal,
    })
      .then((d) => {
        setDetail(d);
        return api<{ summaries: TopicSummary[]; next_cursor: string }>(
          `/topics/summaries?${new URLSearchParams({ map: d.map.id, facet: d.topic.facet, topic: d.topic.id, limit: "20" })}`,
          { signal: controller.signal },
        )
          .then((r) => {
            setMembers(r.summaries ?? []);
            setCursor(r.next_cursor ?? "");
            setMembersError("");
          })
          .catch((e: Error) => {
            if (!controller.signal.aborted) setMembersError(e.message);
          });
      })
      .catch((e: Error & { status?: number }) => {
        if (controller.signal.aborted) return;
        setDetail(null);
        if (e.status === 404) setMissing(true);
        else setError(e.message);
      });
    return () => controller.abort();
  }, [topicID, tick]);

  const loadMore = async () => {
    if (!detail || !cursor || loadingMembers) return;
    const asked = generation.current;
    setLoadingMembers(true);
    try {
      const r = await api<{ summaries: TopicSummary[]; next_cursor: string }>(
        `/topics/summaries?${new URLSearchParams({ map: detail.map.id, facet: detail.topic.facet, topic: detail.topic.id, limit: "20", cursor })}`,
      );
      if (asked !== generation.current) return;
      setMembers((prev) => [...prev, ...(r.summaries ?? [])]);
      setCursor(r.next_cursor ?? "");
    } catch (e) {
      if (asked === generation.current) setMembersError((e as Error).message);
    } finally {
      if (asked === generation.current) setLoadingMembers(false);
    }
  };

  const backHref = topicsHref({
    map: detail?.map.id ?? back.map,
    facet: detail?.topic.facet ?? back.facet,
    view: back.view,
  });
  const backLink = (
    <a className="identity-button topics-back" href={backHref}>
      <ArrowLeft size={14} aria-hidden="true" /> All topics
    </a>
  );

  if (missing)
    return (
      <div className="topics-page topic-detail">
        {backLink}
        <div className="empty small topics-empty">
          <strong>No topic with this ID is visible to you</strong>
          <p>
            It may have been retired by a refit, merged into another topic, or
            belong to a team you do not read.
          </p>
        </div>
      </div>
    );
  if (error)
    return (
      <div className="topics-page topic-detail">
        {backLink}
        <div className="journey-error" role="alert">
          {error}
        </div>
      </div>
    );
  if (!detail)
    return (
      <div className="topics-page topic-detail" aria-busy="true">
        {backLink}
        <p className="drawer-intro">Loading topic…</p>
      </div>
    );

  const t = detail.topic;
  const m = t.metrics;
  const cells = topicCells(t);
  // Without a known amount (or for a reader the server shows no cost to)
  // the cost facts are left out: unknown is never drawn as zero.
  const cost = m?.cost_usd !== undefined;
  const canManage = can(config, "topics:manage") && detail.map.can_manage;
  const canEval =
    featureAvailable(config, "evals") && can(config, "evals:manage");
  const patch = async (body: Record<string, unknown>, done: string) => {
    setActionError("");
    try {
      await api(
        `/topics/${encodeURIComponent(t.id)}`,
        { method: "PATCH", body: JSON.stringify(body) },
        csrf,
      );
      setNotice(done);
      setDialog("");
      setTick((n) => n + 1);
    } catch (e) {
      setActionError((e as Error).message);
    }
  };
  const trend = detail.trend ?? [];
  const peak = Math.max(1, ...trend.map((p) => p.units));
  const deployments = detail.deployments ?? [];
  const deploymentCost = deployments.some((d) => d.avg_cost_usd !== undefined);

  return (
    <div className="topics-page topic-detail">
      {backLink}
      <header className="topic-head">
        <div className="eyebrow violet">
          TOPIC · {t.facet} · {detail.map.name}
        </div>
        <h2>{t.name}</h2>
        <div className="topics-badges">
          {t.new && <span className="trace-chip topics-chip-new">NEW</span>}
          {t.name_pinned && (
            <span className="trace-chip">
              <Pin size={10} aria-hidden="true" /> name pinned
            </span>
          )}
          {t.findings_muted && (
            <span className="trace-chip">
              <BellOff size={10} aria-hidden="true" /> findings muted
            </span>
          )}
          {t.label && <span className="trace-chip">label: {t.label}</span>}
          {t.retired_at && <span className="trace-chip">retired</span>}
        </div>
        <p className="topic-description">
          {t.description || "No description yet: the next fit writes one."}
        </p>
        <div className="topic-id-line">
          <span>Topic ID</span> <Identifier value={t.id} max={26} />
        </div>
      </header>

      {notice && (
        <div className="success-banner topics-notice" role="status">
          {notice}
        </div>
      )}
      {actionError && !dialog && (
        <div className="journey-error" role="alert">
          {actionError}
        </div>
      )}

      <div className="topic-actions" role="group" aria-label="Topic actions">
        {onOpenTraces && (
          <button
            type="button"
            className="identity-button primary"
            title={detail.query}
            onClick={() => onOpenTraces(detail.query)}
          >
            Open in Traces
          </button>
        )}
        {canEval && (
          <>
            <button
              type="button"
              className="identity-button"
              onClick={() => setDialog("dataset")}
            >
              Add to dataset
            </button>
            <button
              type="button"
              className="identity-button"
              onClick={() => setDialog("evaluator")}
            >
              Create evaluator
            </button>
          </>
        )}
        {canManage && (
          <>
            <button
              type="button"
              className="identity-button"
              onClick={() => {
                setActionError("");
                setDialog("rename");
              }}
            >
              Rename or pin
            </button>
            <button
              type="button"
              className="identity-button"
              onClick={() => {
                setActionError("");
                setDialog("merge");
              }}
            >
              Merge into…
            </button>
            <button
              type="button"
              className="identity-button"
              aria-pressed={t.findings_muted}
              onClick={() =>
                void patch(
                  { findings_muted: !t.findings_muted },
                  t.findings_muted
                    ? "Findings of this topic are raised again."
                    : "Findings of this topic are muted.",
                )
              }
            >
              {t.findings_muted ? "Unmute findings" : "Mute findings"}
            </button>
          </>
        )}
      </div>

      <dl className="topic-facts">
        <div>
          <dt>Units</dt>
          <dd>{cells.units}</dd>
        </div>
        <div>
          <dt>Share of the facet</dt>
          <dd>{cells.share}</dd>
        </div>
        <div>
          <dt>Change</dt>
          <dd>{changeText(topicChange(t))}</dd>
        </div>
        {cost && (
          <>
            <div>
              <dt>Spend</dt>
              <dd>{cells.spend}</dd>
            </div>
            <div>
              <dt>Avg cost</dt>
              <dd>{cells.avg_cost}</dd>
            </div>
          </>
        )}
        <div>
          <dt>p50 / p95</dt>
          <dd>
            {cells.p50} / {cells.p95}
          </dd>
        </div>
        <div>
          <dt>Error rate</dt>
          <dd>{cells.error_rate}</dd>
        </div>
        <div>
          <dt>Pass rate</dt>
          <dd>{cells.pass_rate}</dd>
        </div>
        <div>
          <dt>Tokens</dt>
          <dd>{cells.tokens}</dd>
        </div>
        <div>
          <dt>Units at the last fit</dt>
          <dd>{count(t.member_count)}</dd>
        </div>
        <div>
          <dt>First seen</dt>
          <dd title={utcTitle(t.first_seen_at)}>
            {localTime(t.first_seen_at)}
          </dd>
        </div>
      </dl>

      {(detail.parent || (detail.children?.length ?? 0) > 0) && (
        <section className="topic-section" aria-label="Related topics">
          <h3>Related topics</h3>
          {detail.parent && (
            <p className="topic-related">
              Part of{" "}
              <a href={topicsHref({ ...back, topic: detail.parent.id })}>
                {detail.parent.name}
              </a>
            </p>
          )}
          {(detail.children?.length ?? 0) > 0 && (
            <ul className="topic-children" aria-label="Child topics">
              {detail.children?.map((c) => (
                <li key={c.id}>
                  <a href={topicsHref({ ...back, topic: c.id })}>{c.name}</a>
                  <span>{count(c.member_count)} units</span>
                </li>
              ))}
            </ul>
          )}
        </section>
      )}

      <section className="topic-section" aria-label="Trend">
        <h3>Units per day</h3>
        {trend.length === 0 ? (
          <p className="drawer-intro">No unit of this topic in the window.</p>
        ) : (
          <ol className="topic-trend" aria-label="Units per day">
            {trend.map((p) => (
              <li
                key={p.day}
                title={`${p.day.slice(0, 10)}: ${count(p.units)} units`}
              >
                <span className="topic-trend-value">{count(p.units)}</span>
                <i
                  className="topic-trend-bar"
                  style={{ height: `${Math.max(3, (p.units / peak) * 100)}%` }}
                  aria-hidden="true"
                />
                <span className="topic-trend-day">{p.day.slice(5, 10)}</span>
              </li>
            ))}
          </ol>
        )}
      </section>

      <section className="topic-section" aria-label="Representative summaries">
        <h3>Representative summaries</h3>
        {(detail.representatives?.length ?? 0) === 0 ? (
          <p className="drawer-intro">
            No representative unit is kept for this topic.
          </p>
        ) : (
          <ul className="topic-summaries">
            {detail.representatives?.map((s) => (
              <li key={`${s.team_id}:${s.unit_id}`}>
                <Summary s={s} />
                <span className="topic-summary-meta">
                  <Identifier value={s.unit_id} max={20} /> ·{" "}
                  {localTime(s.unit_start)}
                </span>
              </li>
            ))}
          </ul>
        )}
      </section>

      <section className="topic-section" aria-label="Model deployments">
        <h3>Models serving this topic</h3>
        {deployments.length === 0 ? (
          <p className="drawer-intro">
            No model call of this topic's units in the window.
          </p>
        ) : (
          <div className="topics-table-wrap">
            <div
              className="topics-table topic-deployments"
              role="table"
              aria-label="Topic by deployment"
            >
              <div className="topics-tr topics-th" role="row">
                <span role="columnheader" className="topics-td-name">
                  Model
                </span>
                <span role="columnheader">Provider</span>
                <span role="columnheader" className="topics-td-num">
                  Requests
                </span>
                {deploymentCost && (
                  <span role="columnheader" className="topics-td-num">
                    Avg cost
                  </span>
                )}
                <span role="columnheader" className="topics-td-num">
                  p95
                </span>
                <span role="columnheader" className="topics-td-num">
                  Errors
                </span>
              </div>
              {deployments.map((d) => (
                <div
                  key={`${d.provider}:${d.model}`}
                  className="topics-tr topics-row"
                  role="row"
                >
                  <span role="cell" className="topics-td-name">
                    <code>{d.model}</code>
                  </span>
                  <span role="cell" data-label="Provider">
                    {d.provider}
                  </span>
                  <span
                    role="cell"
                    className="topics-td-num"
                    data-label="Requests"
                  >
                    {count(d.requests)}
                  </span>
                  {deploymentCost && (
                    <span
                      role="cell"
                      className="topics-td-num"
                      data-label="Avg cost"
                    >
                      {money(d.avg_cost_usd)}
                    </span>
                  )}
                  <span role="cell" className="topics-td-num" data-label="p95">
                    {duration(d.duration_p95_us)}
                  </span>
                  <span
                    role="cell"
                    className="topics-td-num"
                    data-label="Errors"
                  >
                    {count(d.errors)}
                    {d.requests > 0
                      ? ` (${percent(d.errors / d.requests)})`
                      : ""}
                  </span>
                </div>
              ))}
            </div>
          </div>
        )}
      </section>

      <section className="topic-section" aria-label="Units in this topic">
        <h3>Units in this topic</h3>
        {membersError && (
          <div className="journey-error" role="alert">
            {membersError}
          </div>
        )}
        {members.length === 0 && !membersError ? (
          <p className="drawer-intro">No unit is assigned to this topic.</p>
        ) : (
          <ul className="topic-summaries topic-members">
            {members.map((s) => (
              <li key={`${s.team_id}:${s.unit_id}`}>
                <Summary s={s} />
                <span className="topic-summary-meta">
                  {s.unit_type} <Identifier value={s.unit_id} max={20} /> ·{" "}
                  {localTime(s.unit_start)}
                  {s.origin === "online" ? " · assigned live" : ""}
                </span>
              </li>
            ))}
          </ul>
        )}
        {cursor && (
          <button
            type="button"
            className="identity-button traces-more"
            disabled={loadingMembers}
            onClick={() => void loadMore()}
          >
            {loadingMembers ? "Loading…" : "Load more"}
          </button>
        )}
      </section>

      {dialog === "rename" && (
        <RenameDialog
          topic={t}
          error={actionError}
          onClose={() => setDialog("")}
          onSave={(body) => void patch(body, "The topic was updated.")}
        />
      )}
      {dialog === "merge" && (
        <MergeDialog
          topic={t}
          csrf={csrf}
          onClose={(done) => {
            setDialog("");
            if (done) {
              // The merged topic is gone: go back to the list.
              window.location.hash = backHref;
            }
          }}
        />
      )}
      {dialog === "dataset" && (
        <DatasetDialog
          topic={t}
          team={detail.map.team_id ?? ""}
          csrf={csrf}
          onClose={(message) => {
            setDialog("");
            if (message) setNotice(message);
          }}
        />
      )}
      {dialog === "evaluator" && (
        <EvaluatorDialog
          topic={t}
          csrf={csrf}
          onClose={() => setDialog("")}
          onEvaluatorDraft={onEvaluatorDraft}
        />
      )}
    </div>
  );
}

function RenameDialog({
  topic,
  error,
  onClose,
  onSave,
}: {
  topic: TopicRow;
  error: string;
  onClose: () => void;
  onSave: (body: Record<string, unknown>) => void;
}) {
  const [name, setName] = useState(topic.name);
  const [description, setDescription] = useState(topic.description);
  const [pinned, setPinned] = useState(topic.name_pinned);
  return (
    <div className="modal-backdrop topics-backdrop" onClick={onClose}>
      <form
        className="traces-dialog topics-dialog"
        role="dialog"
        aria-label="Rename or pin topic"
        onClick={(e) => e.stopPropagation()}
        onSubmit={(e) => {
          e.preventDefault();
          onSave({ name, description, name_pinned: pinned });
        }}
      >
        <h3>Rename or pin topic</h3>
        {error && (
          <p className="journey-error" role="alert">
            {error}
          </p>
        )}
        <div className="topics-form-grid">
          <label className="topics-form-wide">
            <span>Name (at most 80 characters)</span>
            <input
              name="name"
              type="text"
              maxLength={80}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </label>
          <label className="topics-form-wide">
            <span>Description (at most 400 characters)</span>
            <textarea
              name="description"
              maxLength={400}
              rows={3}
              value={description}
              onChange={(e) => setDescription(e.target.value)}
            />
          </label>
        </div>
        <label className="topics-check">
          <input
            type="checkbox"
            name="name_pinned"
            checked={pinned}
            onChange={(e) => setPinned(e.target.checked)}
          />
          <span>Pin the name: a refit keeps it instead of naming again</span>
        </label>
        <div className="traces-dialog-foot">
          <button type="button" className="identity-button" onClick={onClose}>
            Cancel
          </button>
          <button
            type="submit"
            className="identity-button primary"
            disabled={name.trim() === ""}
          >
            Save
          </button>
        </div>
      </form>
    </div>
  );
}

function MergeDialog({
  topic,
  csrf,
  onClose,
}: {
  topic: TopicRow;
  csrf: string;
  onClose: (done?: boolean) => void;
}) {
  const [others, setOthers] = useState<TopicRow[] | null>(null);
  const [into, setInto] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    api<TopicList>(
      `/topics/maps/${encodeURIComponent(topic.map_id)}/topics?facet=${encodeURIComponent(topic.facet)}`,
    )
      .then((r) => {
        const list = (r.topics ?? []).filter(
          (o) => o.id !== topic.id && o.kind !== "group",
        );
        setOthers(list);
        setInto(list[0]?.id ?? "");
      })
      .catch((e: Error) => setError(e.message));
  }, [topic.id, topic.map_id, topic.facet]);
  return (
    <div className="modal-backdrop topics-backdrop" onClick={() => onClose()}>
      <div
        className="traces-dialog topics-dialog"
        role="dialog"
        aria-label="Merge topic"
        onClick={(e) => e.stopPropagation()}
      >
        <h3>Merge topic</h3>
        <p className="drawer-intro">
          Every unit of <strong>{topic.name}</strong> moves to the topic you
          choose, and this topic is retired. A merge is not undone by a refit.
        </p>
        {error && (
          <p className="journey-error" role="alert">
            {error}
          </p>
        )}
        {others && others.length === 0 && (
          <p className="drawer-intro">
            This facet has no other topic to merge into.
          </p>
        )}
        {others && others.length > 0 && (
          <label>
            Merge into
            <select
              name="into"
              value={into}
              onChange={(e) => setInto(e.target.value)}
            >
              {others.map((o) => (
                <option key={o.id} value={o.id}>
                  {o.name}
                </option>
              ))}
            </select>
          </label>
        )}
        <div className="traces-dialog-foot">
          <button
            type="button"
            className="identity-button"
            onClick={() => onClose()}
          >
            Cancel
          </button>
          <button
            type="button"
            className="identity-button primary"
            disabled={busy || !into}
            onClick={async () => {
              setBusy(true);
              setError("");
              try {
                await api(
                  `/topics/${encodeURIComponent(topic.id)}/merge`,
                  { method: "POST", body: JSON.stringify({ into }) },
                  csrf,
                );
                onClose(true);
              } catch (e) {
                setError((e as Error).message);
              } finally {
                setBusy(false);
              }
            }}
          >
            Merge
          </button>
        </div>
      </div>
    </div>
  );
}

function DatasetDialog({
  topic,
  team,
  csrf,
  onClose,
}: {
  topic: TopicRow;
  team: string;
  csrf: string;
  onClose: (message?: string) => void;
}) {
  const [targets, setTargets] = useState<
    { id: string; name: string; team_id: string }[] | null
  >(null);
  const [choice, setChoice] = useState("");
  const [limit, setLimit] = useState("25");
  const [output, setOutput] = useState(true);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    api<{ data: { id: string; name: string; team_id: string }[] }>(
      "/evals/datasets",
    )
      .then((r) => {
        // A dataset takes captures of its own team.
        const list = (r.data ?? []).filter((d) => !team || d.team_id === team);
        setTargets(list);
        setChoice(list[0]?.id ?? "");
      })
      .catch((e: Error) => setError(e.message));
  }, [team]);
  const n = Number(limit);
  const valid = Number.isInteger(n) && n >= 1 && n <= 100;
  return (
    <div className="modal-backdrop topics-backdrop" onClick={() => onClose()}>
      <div
        className="traces-dialog topics-dialog"
        role="dialog"
        aria-label="Add topic to dataset"
        onClick={(e) => e.stopPropagation()}
      >
        <h3>Add to dataset</h3>
        <p className="drawer-intro">
          The newest units of <strong>{topic.name}</strong> become dataset
          items, made from their captured requests. A unit with no capture you
          can read is skipped and counted.
        </p>
        {error && (
          <p className="journey-error" role="alert">
            {error}
          </p>
        )}
        {targets && targets.length === 0 && (
          <p className="drawer-intro">
            There is no dataset of this map's team yet; create one under Evals,
            Datasets.
          </p>
        )}
        {targets && targets.length > 0 && (
          <div className="topics-form-grid">
            <label>
              <span>Dataset</span>
              <select
                name="dataset_id"
                value={choice}
                onChange={(e) => setChoice(e.target.value)}
              >
                {targets.map((d) => (
                  <option key={d.id} value={d.id}>
                    {d.name}
                  </option>
                ))}
              </select>
            </label>
            <label>
              <span>Units (1 to 100)</span>
              <input
                name="limit"
                type="number"
                min="1"
                max="100"
                step="1"
                value={limit}
                onChange={(e) => setLimit(e.target.value)}
              />
            </label>
          </div>
        )}
        <label className="topics-check">
          <input
            type="checkbox"
            name="include_output"
            checked={output}
            onChange={(e) => setOutput(e.target.checked)}
          />
          <span>Keep the captured answer as the expected output</span>
        </label>
        <div className="traces-dialog-foot">
          <button
            type="button"
            className="identity-button"
            onClick={() => onClose()}
          >
            Cancel
          </button>
          <button
            type="button"
            className="identity-button primary"
            disabled={busy || !choice || !valid}
            onClick={async () => {
              setBusy(true);
              setError("");
              try {
                // The count of skipped units travels in a header, so this
                // call reads the response itself.
                const res = await fetch(
                  `/api/v1/admin/topics/${encodeURIComponent(topic.id)}/dataset`,
                  {
                    method: "POST",
                    credentials: "same-origin",
                    headers: {
                      "Content-Type": "application/json",
                      "X-CSRF-Token": csrf,
                    },
                    body: JSON.stringify({
                      dataset_id: choice,
                      limit: n,
                      include_output: output,
                    }),
                  },
                );
                const data = await res.json().catch(() => null);
                if (!res.ok)
                  throw new Error(
                    data?.error?.message || `Request failed (${res.status})`,
                  );
                const skipped = Number(
                  res.headers.get("X-Topic-Units-Skipped") ?? "0",
                );
                const added = Number(data?.added ?? 0);
                onClose(
                  `${count(added)} ${added === 1 ? "item" : "items"} added to the dataset` +
                    (skipped > 0
                      ? `; ${count(skipped)} ${skipped === 1 ? "unit was" : "units were"} skipped (no captured content you can import).`
                      : "; no unit was skipped."),
                );
              } catch (e) {
                setError((e as Error).message);
              } finally {
                setBusy(false);
              }
            }}
          >
            Add
          </button>
        </div>
      </div>
    </div>
  );
}

function EvaluatorDialog({
  topic,
  csrf,
  onClose,
  onEvaluatorDraft,
}: {
  topic: TopicRow;
  csrf: string;
  onClose: () => void;
  onEvaluatorDraft?: (draft: EvaluatorDraft) => void;
}) {
  const [draft, setDraft] = useState<EvaluatorDraft | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    api<EvaluatorDraft>(
      `/topics/${encodeURIComponent(topic.id)}/evaluator`,
      { method: "POST", body: "{}" },
      csrf,
    )
      .then(setDraft)
      .catch((e: Error) => setError(e.message));
  }, [topic.id, csrf]);
  return (
    <div className="modal-backdrop topics-backdrop" onClick={onClose}>
      <div
        className="traces-dialog topics-dialog"
        role="dialog"
        aria-label="Evaluator draft"
        onClick={(e) => e.stopPropagation()}
      >
        <h3 aria-label="Evaluator draft">
          Evaluator draft
          <Help>
            A judge written from <strong>{topic.name}</strong>. Nothing is saved
            yet: the evaluator form saves it, and a rule with the filter below
            applies it to this topic's requests.
          </Help>
        </h3>

        {error && (
          <p className="journey-error" role="alert">
            {error}
          </p>
        )}
        {!draft && !error && <p className="drawer-intro">Writing the draft…</p>}
        {draft && (
          <>
            <div className="topics-draft-block">
              <div className="topics-draft-head">
                <strong>Judge prompt</strong>
                <CopyButton text={draft.evaluator.prompt} label="Copy prompt" />
              </div>
              <pre aria-label="Judge prompt">{draft.evaluator.prompt}</pre>
            </div>
            <div className="topics-draft-block">
              <div className="topics-draft-head">
                <strong>Rule filter</strong>
                <CopyButton
                  text={draft.rule_filter.query}
                  label="Copy filter"
                />
              </div>
              <pre aria-label="Rule filter">{draft.rule_filter.query}</pre>
            </div>
            <p className="drawer-intro">{draft.note}</p>
          </>
        )}
        <div className="traces-dialog-foot">
          <button type="button" className="identity-button" onClick={onClose}>
            Close
          </button>
          {draft && onEvaluatorDraft && (
            <button
              type="button"
              className="identity-button primary"
              onClick={() => onEvaluatorDraft(draft)}
            >
              Open in evaluator form
            </button>
          )}
        </div>
      </div>
    </div>
  );
}
