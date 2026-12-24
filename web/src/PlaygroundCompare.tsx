import { createPortal } from "react-dom";
import { PlaygroundCode } from "./PlaygroundCode";
import type { PlaygroundToolbar } from "./Playground";
import type { TraceSelection } from "./PlaygroundTrace";
import { useEffect, useRef, useState } from "react";
import { ArrowUp, Plus, X } from "lucide-react";
import {
  PlaygroundError,
  playgroundLimits,
  sendPlaygroundChat,
  type PlaygroundMessage,
  type PlaygroundReply,
} from "./playgroundClient";
import type { ParameterResult } from "./playgroundParameters";
import { resolvePlaygroundCost, type PlaygroundCost } from "./playgroundCost";
import { PlaygroundCostLabel } from "./PlaygroundCostLabel";

type Column = {
  model: string;
  reply: PlaygroundReply | null;
  error: string;
  latency: number | null;
  pending: boolean;
  cost: PlaygroundCost | null;
  // This column's own conversation
  // and the cost of each of its earlier answers, by message index.
  history: PlaygroundMessage[];
  costs: Record<number, PlaygroundCost>;
  // kept: the last reply is the last turn of history.
  kept: boolean;
};

const empty = (model: string): Column => ({
  model,
  reply: null,
  error: "",
  latency: null,
  pending: false,
  cost: null,
  history: [],
  costs: {},
  kept: false,
});

// Playground Compare: the same question to up to three models at once. Each
// column sends its own request and retains its own history in multi-turn mode.
export function PlaygroundCompare({
  enabled,
  gatewayKey,
  aliases,
  maxTokens,
  system,
  temperature,
  parameters = { ok: true, body: {} },
  cost,
  costModel = (alias) => alias,
  multiTurn = false,
  session = 0,
  onTrace,
  onInspect,
  onBusy,
  codeHost,
  toolbar,
}: {
  enabled: boolean;
  gatewayKey: string;
  aliases: string[];
  maxTokens: number;
  system: string;
  temperature: number | null;
  // Validated optional parameters (playground_parameters).
  parameters?: ParameterResult;
  // Cost per answer (playground_message_cost).
  cost?: {
    enabled: boolean;
    features: Record<string, boolean>;
    canReadValuation: boolean;
    canReadRequests?: boolean;
    details?: boolean;
  };
  costModel?: (alias: string) => string;
  // Answers become each column's history for the next message.
  multiTurn?: boolean;
  session?: number;
  onTrace: (trace: TraceSelection | null) => void;
  onInspect: () => void;
  onBusy: (busy: boolean) => void;
  codeHost: HTMLElement | null;
  toolbar: PlaygroundToolbar;
}) {
  const [columns, setColumns] = useState<Column[]>(() =>
    [aliases[0] ?? "", aliases[1] ?? aliases[0] ?? ""].map(empty),
  );
  const [prompt, setPrompt] = useState("");
  const controllers = useRef<AbortController[]>([]);
  const [error, setError] = useState("");
  const [inspectedID, setInspectedID] = useState("");
  const firstAlias = aliases[0] ?? "";
  const secondAlias = aliases[1] ?? firstAlias;
  useEffect(() => {
    if (!firstAlias) return;
    setColumns((all) =>
      all.some((column) => !column.model)
        ? all.map((column, index) =>
            column.model
              ? column
              : { ...column, model: index === 1 ? secondAlias : firstAlias },
          )
        : all,
    );
  }, [firstAlias, secondAlias]);
  const inspected = columns.find(
    (column) => column.reply?.requestID === inspectedID,
  );
  useEffect(() => {
    if (!inspected?.reply) {
      onTrace(null);
      return;
    }
    const { requestID, traceID, model, inputTokens, outputTokens } =
      inspected.reply;
    onTrace({
      requestID,
      traceID,
      model,
      inputTokens,
      outputTokens,
      elapsed: inspected.latency,
      cost: inspected.cost,
    });
  }, [inspected?.reply, inspected?.latency, inspected?.cost, onTrace]);
  useEffect(() => () => controllers.current.forEach((c) => c.abort()), []);
  // Clear session empties the key: drop the answers and any cost lookup.
  useEffect(() => {
    if (gatewayKey !== "") return;
    controllers.current.forEach((c) => c.abort());
    setColumns((all) => all.map((c) => empty(c.model)));
  }, [gatewayKey]);
  // Clear session drops every column's conversation too.
  useEffect(() => {
    controllers.current.forEach((c) => c.abort());
    setColumns((all) => all.map((c) => empty(c.model)));
    setPrompt("");
  }, [session]);
  const busy = columns.some((c) => c.pending);
  useEffect(() => onBusy(busy), [busy, onBusy]);
  const codeColumn = inspected ?? columns[0];
  const turns = Math.max(0, ...columns.map((c) => c.history.length));
  function update(index: number, patch: Partial<Column>) {
    setColumns((all) =>
      all.map((column, i) => (i === index ? { ...column, ...patch } : column)),
    );
  }
  async function run(
    index: number,
    model: string,
    history: PlaygroundMessage[],
    signal: AbortSignal,
  ) {
    const started = performance.now();
    const startedAt = Date.now();
    const question: PlaygroundMessage = {
      role: "user",
      content: prompt.trim(),
    };
    try {
      const reply = await sendPlaygroundChat({
        key: gatewayKey.trim(),
        model: model.trim(),
        system,
        temperature,
        messages: [...history, question],
        maxTokens,
        parameters: parameters.ok ? parameters.body : {},
        requestID: `playground-${crypto.randomUUID()}`,
        signal,
      });
      if (signal.aborted) return;
      setInspectedID(reply.requestID);
      // Only a completed text answer enters the column's conversation.
      const answered =
        multiTurn && !reply.toolsRequested && reply.completed !== false;
      const answerIndex = history.length + 1;
      update(index, {
        reply,
        pending: false,
        latency: Math.round(performance.now() - started),
        cost: cost?.enabled ? { state: "pending" } : null,
        kept: answered,
        ...(answered
          ? {
              history: [
                ...history,
                question,
                { role: "assistant", content: reply.content },
              ],
            }
          : {}),
      });
      if (cost?.enabled) {
        const valued = await resolvePlaygroundCost({
          features: cost.features,
          canReadValuation: cost.canReadValuation,
          canReadRequests: cost.canReadRequests,
          details: cost.details,
          requestID: reply.requestID,
          operation: "chat",
          model: costModel(model.trim()),
          startedAt,
          streamed: false,
          header: reply.costHeader,
          costState: reply.costState,
          signal,
        }).catch(() => null);
        if (valued && !signal.aborted)
          setColumns((all) =>
            all.map((column, i) =>
              i === index && column.reply?.requestID === reply.requestID
                ? {
                    ...column,
                    cost: valued,
                    ...(answered
                      ? { costs: { ...column.costs, [answerIndex]: valued } }
                      : {}),
                  }
                : column,
            ),
          );
      }
    } catch (failure) {
      update(index, {
        pending: false,
        error: signal.aborted
          ? "Cancelled."
          : failure instanceof PlaygroundError
            ? failure.message
            : "The request could not be completed.",
      });
    }
  }
  function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!enabled || busy || !prompt.trim()) return;
    if (!parameters.ok) {
      setError(parameters.error);
      return;
    }
    if (turns + 2 > playgroundLimits.messages) {
      setError(
        "These conversations reached the message limit. Start a new comparison.",
      );
      return;
    }
    setError("");
    controllers.current.forEach((c) => c.abort());
    controllers.current = columns.map(() => new AbortController());
    const histories = columns.map((c) => (multiTurn ? c.history : []));
    setColumns((all) =>
      all.map((c) => ({
        ...empty(c.model),
        pending: true,
        history: multiTurn ? c.history : [],
        costs: multiTurn ? c.costs : {},
      })),
    );
    columns.forEach(
      (column, index) =>
        void run(
          index,
          column.model,
          histories[index],
          controllers.current[index].signal,
        ),
    );
    if (multiTurn) setPrompt("");
  }
  function restart() {
    controllers.current.forEach((c) => c.abort());
    setColumns((all) => all.map((c) => empty(c.model)));
    setError("");
  }
  return (
    <div className="playground-compare playground-compare-turns">
      <div className="compare-columns">
        {columns.map((column, index) => (
          <section
            key={index}
            className="panel compare-column"
            aria-label={`Comparison ${index + 1}`}
          >
            <div className="compare-column-head">
              <input
                aria-label={`Model alias ${index + 1}`}
                list="playground-aliases"
                maxLength={256}
                value={column.model}
                disabled={busy}
                onChange={(e) =>
                  // Another model starts that column's conversation over.
                  update(index, {
                    ...empty(e.target.value),
                  })
                }
              />
              {columns.length > 2 && (
                <button
                  type="button"
                  className="icon-button"
                  aria-label={`Remove comparison ${index + 1}`}
                  disabled={busy}
                  onClick={() =>
                    setColumns((all) => all.filter((_, i) => i !== index))
                  }
                >
                  <X size={14} />
                </button>
              )}
            </div>
            <div className="compare-answer" role="log" aria-live="polite">
              {multiTurn &&
                column.history.map((m, i) => (
                  <article
                    key={i}
                    className={`playground-message ${m.role} compare-turn`}
                  >
                    <strong>{m.role === "user" ? "You" : "Assistant"}</strong>
                    <div>{m.content}</div>
                    {m.role === "assistant" && column.costs[i] && (
                      <PlaygroundCostLabel cost={column.costs[i]} />
                    )}
                  </article>
                ))}
              {column.pending && (
                <p className="muted">Waiting for the provider…</p>
              )}
              {column.error && (
                <p
                  className="form-error playground-error"
                  role="alert"
                  title={column.error}
                >
                  {column.error}
                </p>
              )}
              {column.reply && !column.kept && (
                <div>{column.reply.content}</div>
              )}
              {!column.pending &&
                !column.error &&
                !column.reply &&
                !column.history.length && (
                  <p className="muted">The answer appears here.</p>
                )}
            </div>
            {column.reply && (
              <dl className="compare-metrics">
                <div>
                  <dt>Trace</dt>
                  <dd>
                    <button
                      type="button"
                      className="identity-button"
                      onClick={() => {
                        setInspectedID(column.reply!.requestID);
                        onInspect();
                      }}
                    >
                      Inspect reply
                    </button>
                  </dd>
                </div>
                <div>
                  <dt>Latency</dt>
                  <dd>{column.latency} ms</dd>
                </div>
                <div>
                  <dt>Tokens</dt>
                  <dd>
                    {column.reply.inputTokens ?? "?"} in ·{" "}
                    {column.reply.outputTokens ?? "?"} out
                  </dd>
                </div>
                <div>
                  <dt>Request ID</dt>
                  <dd>
                    <code>{column.reply.requestID}</code>
                  </dd>
                </div>
                {column.cost && (
                  <div>
                    <dt>Cost</dt>
                    <dd>
                      <PlaygroundCostLabel cost={column.cost} bare />
                    </dd>
                  </div>
                )}
              </dl>
            )}
          </section>
        ))}
      </div>
      <form className="panel playground-composer" onSubmit={submit}>
        <label htmlFor="compare-prompt">Message for every model</label>
        <textarea
          id="compare-prompt"
          rows={3}
          value={prompt}
          maxLength={playgroundLimits.promptCharacters}
          disabled={!enabled || busy}
          onChange={(e) => setPrompt(e.target.value)}
          placeholder="Ask the same question to each model…"
        />
        {error && (
          <div className="form-error playground-error" role="alert">
            {error}
          </div>
        )}
        {toolbar({
          routing: false,
          actions: (
            <>
              {multiTurn && turns > 0 && (
                <span className="muted">
                  {turns / 2} {turns === 2 ? "turn" : "turns"} per model
                </span>
              )}
              {multiTurn && turns > 0 && (
                <button
                  type="button"
                  className="identity-button"
                  disabled={busy}
                  onClick={restart}
                >
                  New comparison
                </button>
              )}
              {columns.length < 3 && (
                <button
                  type="button"
                  className="identity-button"
                  disabled={busy}
                  onClick={() =>
                    setColumns((all) => [...all, empty(aliases[0] ?? "")])
                  }
                >
                  <Plus size={14} /> Add model
                </button>
              )}
              <button
                className="primary"
                type="submit"
                disabled={
                  !enabled ||
                  busy ||
                  !gatewayKey.trim() ||
                  !prompt.trim() ||
                  columns.some((c) => !c.model.trim())
                }
              >
                <ArrowUp size={15} /> Compare
              </button>
            </>
          ),
        })}
      </form>
      {codeHost &&
        createPortal(
          codeColumn?.model ? (
            <PlaygroundCode
              baseURL={window.location.origin + "/v1"}
              model={codeColumn.model}
              prompt={prompt || codeColumn.history.at(-2)?.content || ""}
            />
          ) : (
            <p className="playground-status muted">
              Choose a model to generate request code.
            </p>
          ),
          codeHost,
        )}
    </div>
  );
}
