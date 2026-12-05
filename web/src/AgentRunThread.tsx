import { useEffect, useMemo, useState } from "react";
import {
  ArrowLeft,
  GitBranch,
  Link2,
  RefreshCw,
  Scissors,
  Wrench,
} from "lucide-react";
import { api, number } from "./api";
import { formatTokens, formatUSD, localTime, utcTitle } from "./format";
import { Identifier } from "./Identifier";
import { BasisChip, TaskText } from "./AgentRunParts";
import {
  basisExplanation,
  buildThread,
  classLabel,
  formatDurationMS,
  openableTrace,
  quietClass,
  runHref,
  sourceLabel,
  stepFailed,
  type AgentRun,
  type AgentRunStep,
  type AgentRunThread,
  type BranchEntry,
  type FlatEntry,
  type RunAddress,
  type TurnEntry,
} from "./agentRunModel.ts";
import { detailHref } from "./traceModel.ts";
import "./agentSessionGraph.css";

// One run as a thread: its turns, each model call with the tool
// steps the client reported after it, a divider where the client compacted
// its context, and each subagent as an indented branch at the moment it
// began. Every string here comes from the API and is drawn as text.

type Shown = { names: boolean; costs: boolean; traces: boolean };

function clock(iso: string) {
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleTimeString();
}

function SourceBadge({ source }: { source: string }) {
  const label = sourceLabel(source);
  return (
    <span
      className={`agent-step-source is-${label}`}
      title={
        label === "transcript"
          ? "From a transcript a client plugin uploaded"
          : "Seen by the gateway in the traffic"
      }
    >
      {label}
    </span>
  );
}

function StepTime({ at }: { at: string }) {
  return (
    <time className="agent-step-time" dateTime={at} title={utcTitle(at)}>
      {clock(at)}
    </time>
  );
}

function ToolLine({
  step,
  shown,
  basis,
}: {
  step: AgentRunStep;
  shown: Shown;
  basis: Record<string, string>;
}) {
  // The name is structure the server sends only to a reader allowed it.
  const name = shown.names && step.tool ? step.tool : "tool";
  return (
    <li
      className={`agent-tool${step.tool_failed ? " is-error" : ""}`}
      data-kind="tool"
    >
      <Wrench size={12} aria-hidden="true" />
      <span className="agent-tool-name">{name}</span>
      {step.tool_failed && (
        <span className="trace-chip agent-run-chip-error">failed</span>
      )}
      {step.basis === "reported" ? (
        <span className="agent-step-hint" title={basis.reported}>
          reported by the client
        </span>
      ) : (
        step.duration_ms > 0 && (
          <span className="agent-step-facts">
            {formatDurationMS(step.duration_ms)}
          </span>
        )
      )}
      <SourceBadge source={step.source} />
      <StepTime at={step.at} />
    </li>
  );
}

function CallLine({
  step,
  tools,
  shown,
  basis,
}: {
  step: AgentRunStep;
  tools: AgentRunStep[];
  shown: Shown;
  basis: Record<string, string>;
}) {
  const label = classLabel(step.class);
  const failed = stepFailed(step);
  const tokens =
    step.input_tokens !== undefined || step.output_tokens !== undefined;
  return (
    <li
      className={`agent-step agent-call${quietClass(step.class) ? " is-quiet" : ""}${failed ? " is-error" : ""}`}
      data-kind={step.kind}
    >
      <div className="agent-step-line">
        <span className="agent-step-kind">
          {step.kind === "transcript_call"
            ? "Model call (transcript)"
            : "Model call"}
        </span>
        {label && <span className="trace-chip agent-step-class">{label}</span>}
        {step.model && (
          <span className="trace-chip trace-chip-model">{step.model}</span>
        )}
        <span
          className={`agent-step-status${failed ? " is-error" : ""}`}
          title={basis[step.basis]}
        >
          {step.http_status !== undefined
            ? `HTTP ${step.http_status}`
            : step.status || "unknown"}
        </span>
        <span className="agent-step-facts">
          {tokens && (
            <span>
              {formatTokens(step.input_tokens)} in ·{" "}
              {formatTokens(step.output_tokens)} out
            </span>
          )}
          <span>{formatDurationMS(step.duration_ms)}</span>
          {shown.costs && step.cost_usd !== undefined && (
            <span>{formatUSD(step.cost_usd)}</span>
          )}
        </span>
        <SourceBadge source={step.source} />
        {shown.traces && openableTrace(step.trace_id) && (
          <a
            className="link-button"
            href={detailHref({ traceID: step.trace_id, span: step.span_id })}
          >
            Open trace
          </a>
        )}
        <StepTime at={step.at} />
      </div>
      {tools.length > 0 && (
        <ul className="agent-tools" aria-label="Tool steps">
          {tools.map((t) => (
            <ToolLine key={t.span_id} step={t} shown={shown} basis={basis} />
          ))}
        </ul>
      )}
    </li>
  );
}

function Compaction({ step }: { step: AgentRunStep }) {
  return (
    <li className="agent-compaction" data-kind="compaction">
      <span className="agent-compaction-label">
        <Scissors size={12} aria-hidden="true" /> Context compacted here
      </span>
      <SourceBadge source={step.source} />
      <StepTime at={step.at} />
    </li>
  );
}

function Flat({
  entry,
  shown,
  basis,
}: {
  entry: FlatEntry;
  shown: Shown;
  basis: Record<string, string>;
}) {
  if (entry.type === "compaction") return <Compaction step={entry.step} />;
  if (entry.type === "call")
    return (
      <CallLine
        step={entry.step}
        tools={entry.tools}
        shown={shown}
        basis={basis}
      />
    );
  return (
    <li className="agent-step agent-tool-alone">
      <ul className="agent-tools" aria-label="Tool steps">
        <ToolLine step={entry.step} shown={shown} basis={basis} />
      </ul>
    </li>
  );
}

function Branch({
  entry,
  shown,
  basis,
}: {
  entry: BranchEntry;
  shown: Shown;
  basis: Record<string, string>;
}) {
  const run = entry.run;
  return (
    <li className="agent-branch" data-kind="branch">
      <div className="agent-branch-head">
        <span className="agent-branch-title">
          <GitBranch size={13} aria-hidden="true" /> Subagent
          {run?.agent_type ? `: ${run.agent_type}` : ""}
        </span>
        {run?.parent_basis && (
          <BasisChip basis={run.parent_basis} server={basis} prefix="link: " />
        )}
        <a
          className="link-button"
          href={runHref({ run_id: entry.runID, team_id: run?.team_id })}
          aria-label={`Open branch ${entry.runID}`}
        >
          Open branch
        </a>
        <StepTime at={entry.at} />
      </div>
      {run && (
        <p className="agent-branch-task">
          <span className="agent-run-label">Task</span>{" "}
          <TaskText task={run.task} />
        </p>
      )}
      <ol
        className="agent-entries"
        aria-label={`Steps of branch ${entry.runID}`}
      >
        {entry.entries.map((e) => (
          <Flat
            key={e.step.span_id + e.type}
            entry={e}
            shown={shown}
            basis={basis}
          />
        ))}
      </ol>
    </li>
  );
}

function RunLink({ run, label }: { run: AgentRun; label: string }) {
  return (
    <a className="link-button" href={runHref(run)} title={run.run_id}>
      {label}
    </a>
  );
}

export function AgentRunThreadView({
  address,
  tracesOn,
  onClose,
}: {
  address: RunAddress;
  tracesOn: boolean;
  onClose: () => void;
}) {
  const [thread, setThread] = useState<AgentRunThread | null>(null);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  const [reload, setReload] = useState(0);
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setError("");
    const team = address.team
      ? `?team=${encodeURIComponent(address.team)}`
      : "";
    api<AgentRunThread>(
      `/agent-runs/${encodeURIComponent(address.runID)}${team}`,
      { signal: controller.signal },
    )
      .then(setThread)
      .catch(
        (
          e: Error & { status?: number; body?: { error?: { code?: string } } },
        ) => {
          if (controller.signal.aborted) return;
          setThread(null);
          setError(
            e.status === 404 && e.body?.error?.code === "feature_disabled"
              ? "A run's thread is read from the span store. An administrator can turn on agent_recognition and span_store under Settings, Features."
              : e.status === 404
                ? "No agent run with this ID is visible to you."
                : e.message,
          );
        },
      )
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
  }, [address.runID, address.team, reload]);

  const model = useMemo(() => (thread ? buildThread(thread) : null), [thread]);
  const run = thread?.run;
  const basis = thread?.basis ?? {};
  const shown: Shown = {
    names: thread?.tool_names_shown === true,
    costs: thread?.valuation_shown === true,
    traces: tracesOn,
  };

  return (
    <div
      className="traces-page agent-run-thread"
      role="region"
      aria-label="Agent run"
    >
      <header className="agent-run-head">
        <div className="agent-run-title">
          <button
            type="button"
            className="link-button agent-run-back"
            onClick={onClose}
          >
            <ArrowLeft size={13} aria-hidden="true" /> All agent runs
          </button>
          <div className="eyebrow violet">AGENT RUN</div>
          <h2>
            {run ? run.agent : "Agent run"}
            {run?.agent_type && (
              <span className="agent-runs-type">{run.agent_type}</span>
            )}
          </h2>
          <div className="trace-id-line">
            <span>Run ID</span> <Identifier value={address.runID} max={40} />
          </div>
        </div>
        <div className="trace-detail-actions">
          <button
            type="button"
            className="icon-button"
            aria-label="Refresh run"
            title="Refresh run"
            onClick={() => setReload((n) => n + 1)}
          >
            <RefreshCw size={15} className={loading ? "spinning" : undefined} />
          </button>
          <button
            type="button"
            className="identity-button"
            title="Copies a link to this run"
            onClick={() => {
              void navigator.clipboard
                ?.writeText(window.location.href)
                .then(() => {
                  setCopied(true);
                  window.setTimeout(() => setCopied(false), 1200);
                });
            }}
          >
            <Link2 size={14} /> {copied ? "Copied" : "Copy link"}
          </button>
        </div>
      </header>

      {error && (
        <div className="journey-error" role="alert">
          {error}
        </div>
      )}
      {loading && !thread && <p className="drawer-intro">Loading run…</p>}

      {thread && run && model && (
        <>
          <p className="agent-run-basis-line">
            <BasisChip basis={run.run_basis} server={basis} prefix="run ID: " />
            <span>{basisExplanation(run.run_basis, basis)}</span>
          </p>
          <dl className="agent-run-facts" aria-label="Run summary">
            <div>
              <dt>Key</dt>
              <dd>
                <Identifier value={run.key_id} max={26} />
              </dd>
            </div>
            <div>
              <dt>Principal</dt>
              <dd>{run.principal || "—"}</dd>
            </div>
            <div>
              <dt>Team</dt>
              <dd>
                <Identifier value={run.team_id} max={26} />
              </dd>
            </div>
            <div>
              <dt>Started</dt>
              <dd title={utcTitle(run.first_at)}>{localTime(run.first_at)}</dd>
            </div>
            <div>
              <dt>Last activity</dt>
              <dd title={utcTitle(run.last_at)}>{localTime(run.last_at)}</dd>
            </div>
            <div>
              <dt>Model calls</dt>
              <dd>{number(run.model_calls)}</dd>
            </div>
            <div>
              <dt>Tool steps</dt>
              <dd>{number(run.tool_steps)}</dd>
            </div>
            <div>
              <dt>Turns</dt>
              <dd>{number(run.turns)}</dd>
            </div>
            <div>
              <dt>Compactions</dt>
              <dd>{number(run.compactions)}</dd>
            </div>
            <div>
              <dt>Errors</dt>
              <dd className={run.errors > 0 ? "is-error" : undefined}>
                {number(run.errors)}
              </dd>
            </div>
          </dl>
          <p className="agent-run-task-block">
            <span className="agent-run-label">Task</span>{" "}
            <TaskText task={run.task} />
          </p>

          {(thread.parent ||
            run.continues_run_id ||
            thread.continuations.length > 0) && (
            <ul className="agent-run-links" aria-label="Related runs">
              {thread.parent && (
                <li>
                  <span className="agent-run-label">Started by</span>{" "}
                  <RunLink
                    run={thread.parent}
                    label={`${thread.parent.agent} run ${thread.parent.run_id}`}
                  />{" "}
                  <BasisChip
                    basis={run.parent_basis}
                    server={basis}
                    prefix="link: "
                  />
                </li>
              )}
              {run.continues_run_id && (
                <li>
                  <span className="agent-run-label">Continues</span>{" "}
                  <RunLink
                    run={{ ...run, run_id: run.continues_run_id }}
                    label={`run ${run.continues_run_id}`}
                  />
                </li>
              )}
              {thread.continuations.map((c) => (
                <li key={c.run_id}>
                  <span className="agent-run-label">Continued by</span>{" "}
                  <RunLink run={c} label={`run ${c.run_id}`} />{" "}
                  <span className="agent-step-facts">
                    {localTime(c.first_at)}
                  </span>
                </li>
              ))}
            </ul>
          )}

          {thread.steps_truncated && (
            <p className="span-content-note" role="status">
              Only the latest steps of this run are listed.
            </p>
          )}
          {thread.branches_truncated && (
            <p className="span-content-note" role="status">
              This run started more subagents than are listed here.
            </p>
          )}

          <section className="agent-thread-section" aria-label="Thread">
            <div className="agent-thread-head">
              <h3>Thread</h3>
              <span className="agent-step-facts">
                {number(model.counts.turns)}{" "}
                {model.counts.turns === 1 ? "turn" : "turns"} ·{" "}
                {number(model.counts.calls)} model{" "}
                {model.counts.calls === 1 ? "call" : "calls"} ·{" "}
                {number(model.counts.tools)} tool{" "}
                {model.counts.tools === 1 ? "step" : "steps"} listed · read from
                the{" "}
                {thread.source === "analytics_store"
                  ? "analytics store"
                  : "database"}
              </span>
            </div>
            {!thread.tool_names_shown && (
              <p className="drawer-intro" role="note">
                Tool names are withheld: they need content_structure:read of the
                run&apos;s team.
              </p>
            )}
            {model.blocks.length === 0 ? (
              <div className="empty small">
                <strong>No step of this run is stored</strong>
                <p>
                  The span store was off or sampled these requests out, or they
                  are past its retention.
                </p>
              </div>
            ) : (
              <ol className="agent-thread">
                {model.blocks.map((block, i) =>
                  block.type === "compaction" ? (
                    <Compaction
                      key={`c${block.step.span_id}${i}`}
                      step={block.step}
                    />
                  ) : (
                    <li
                      key={`t${i}`}
                      className="agent-turn"
                      data-kind="turn"
                      aria-label={
                        block.number > 0
                          ? `Turn ${block.number}`
                          : "Earlier steps"
                      }
                    >
                      <div className="agent-turn-head">
                        <h4>
                          {block.number > 0
                            ? `Turn ${block.number}`
                            : "Earlier steps"}
                        </h4>
                        {block.number === 0 && (
                          <span className="agent-step-hint">
                            the start of this turn is not listed
                          </span>
                        )}
                        {block.step && (
                          <>
                            {block.step.duration_ms > 0 && (
                              <span className="agent-step-facts">
                                {formatDurationMS(block.step.duration_ms)}
                              </span>
                            )}
                            <SourceBadge source={block.step.source} />
                          </>
                        )}
                        <StepTime at={block.at} />
                      </div>
                      <ol className="agent-entries">
                        {block.entries.map((e: TurnEntry, j) =>
                          e.type === "branch" ? (
                            <Branch
                              key={`b${e.runID}`}
                              entry={e}
                              shown={shown}
                              basis={basis}
                            />
                          ) : (
                            <Flat
                              key={`${e.type}${e.step.span_id}${j}`}
                              entry={e}
                              shown={shown}
                              basis={basis}
                            />
                          ),
                        )}
                      </ol>
                    </li>
                  ),
                )}
              </ol>
            )}
            {model.idleBranches.length > 0 && (
              <div className="agent-idle-branches">
                <h4>Subagents with no step listed here</h4>
                <ul>
                  {model.idleBranches.map((b) => (
                    <li key={b.run_id}>
                      <GitBranch size={12} aria-hidden="true" />{" "}
                      <RunLink
                        run={b}
                        label={`${b.agent_type || b.agent} run ${b.run_id}`}
                      />{" "}
                      <BasisChip
                        basis={b.parent_basis}
                        server={basis}
                        prefix="link: "
                      />{" "}
                      <TaskText task={b.task} />
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </section>

          {thread.gaps.length > 0 && (
            <details className="agent-gaps">
              <summary>What this thread does not show</summary>
              <ul>
                {thread.gaps.map((g) => (
                  <li key={g.code}>{g.message}</li>
                ))}
              </ul>
            </details>
          )}
        </>
      )}
    </div>
  );
}
