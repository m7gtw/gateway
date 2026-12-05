import { useEffect, useRef, useState } from "react";
import { CircleStop, ListChecks, Plus, Scale, X } from "lucide-react";
import type { Config } from "./api";
import { PlaygroundError, playgroundLimits } from "./playgroundProtocol";
import {
  decisionFormats,
  decisionLimits,
  mediaBytes,
  mediaProfile,
  sendPlaygroundDecision,
  type DecisionFormat,
  type DecisionMedia,
  type DecisionKind,
  type DecisionQuestion,
  type DecisionResult,
} from "./playgroundDecisionClient";
import { resolvePlaygroundCost, type PlaygroundCost } from "./playgroundCost";
import {
  costLookupContext,
  PlaygroundCostLabel,
  valuationModel,
} from "./PlaygroundCostLabel";
import { PlaygroundCode } from "./PlaygroundCode";

// Decisions tab (playground_decisions): pick an alias with a
// decision capability, write the shared input and named questions, and read
// each answer's probabilities and confidence. The request goes to the alias's
// own decision route with the session key; nothing is translated here.

type DecisionAlias = { id: string; format: DecisionFormat };

export function decisionAliases(config: Config): DecisionAlias[] {
  if (!config.features.playground || !config.features.playground_decisions)
    return [];
  const out: DecisionAlias[] = [];
  for (const m of config.models) {
    if (m.disabled || m.auto_route) continue;
    const format = decisionFormats.find(
      (f) =>
        m.capabilities?.includes(f.id) &&
        config.features[config.inference_capability_flags[f.id]],
    );
    if (format) out.push({ id: m.id, format: format.id });
  }
  return out;
}

export function decisionsAvailable(config: Config) {
  return Boolean(
    config.features.playground &&
      config.features.playground_decisions &&
      decisionFormats.some(
        (f) => config.features[config.inference_capability_flags[f.id]],
      ),
  );
}

const kinds: [DecisionKind, string][] = [
  ["yesno", "Yes / no"],
  ["choice", "Choice"],
  ["score", "Score"],
];
// TypeSafe box questions locate something in the image.
const boxKind: [DecisionKind, string] = ["box", "Box (TypeSafe)"];

const starter = (): DecisionQuestion[] => [
  { name: "q1", kind: "yesno", instructions: "", options: "" },
];

function percent(n?: number) {
  return n === undefined ? "not reported" : `${(n * 100).toFixed(1)}%`;
}

export function PlaygroundDecisions({
  config,
  gatewayKey,
  showCode,
  session,
  onBusy,
}: {
  config: Config;
  gatewayKey: string;
  showCode: boolean;
  // Incremented by every session clear of the Playground page.
  session: number;
  onBusy: (busy: boolean) => void;
}) {
  const aliases = decisionAliases(config);
  const [model, setModel] = useState(aliases[0]?.id ?? "");
  const aliasIDs = aliases.map((a) => a.id).join("\n");
  useEffect(() => {
    if (!aliases.some((a) => a.id === model)) {
      generation.current++;
      controller.current?.abort();
      costController.current?.abort();
      setModel(aliases[0]?.id ?? "");
      setResult(null);
      setCost(null);
      setMedia([]);
    }
    // aliasIDs is the inventory's identity; model is checked against it.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [aliasIDs]);
  const format = aliases.find((a) => a.id === model)?.format;
  const spec = decisionFormats.find((f) => f.id === format);
  // More media, more files and box.
  const extended = Boolean(
    config.features.playground && config.features.playground_decision_media,
  );
  const profile = format ? mediaProfile(format, extended) : null;
  const [input, setInput] = useState("");
  const [questions, setQuestions] = useState<DecisionQuestion[]>(starter);
  const [media, setMedia] = useState<DecisionMedia[]>([]);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<DecisionResult | null>(null);
  const [latency, setLatency] = useState<number | null>(null);
  const [cost, setCost] = useState<PlaygroundCost | null>(null);
  const controller = useRef<AbortController | null>(null);
  const costController = useRef<AbortController | null>(null);
  const generation = useRef(0);
  const costing = costLookupContext(config);
  useEffect(
    () => () => {
      generation.current++;
      controller.current?.abort();
      costController.current?.abort();
    },
    [],
  );
  // Clear session, sign-out and an identity or permission change bump the
  // session epoch: the form, answer and any lookup go with it.
  const firstSession = useRef(session);
  useEffect(() => {
    if (session !== firstSession.current) reset();
  }, [session]);

  function reset() {
    generation.current++;
    controller.current?.abort();
    costController.current?.abort();
    setPending(false);
    setResult(null);
    setCost(null);
    setLatency(null);
    setError("");
    setMedia([]);
    setInput("");
    setQuestions(starter());
  }
  function update(index: number, patch: Partial<DecisionQuestion>) {
    setQuestions((all) =>
      all.map((q, i) => (i === index ? { ...q, ...patch } : q)),
    );
  }
  async function attach(files?: FileList | null) {
    setError("");
    if (!files?.length || !spec || !profile) return;
    const added: DecisionMedia[] = [];
    for (const file of Array.from(files)) {
      if (!profile.types.includes(file.type)) {
        setError(
          extended
            ? `${spec.label} in this tab does not accept ${file.type || "this file"}.`
            : `${spec.label} in this tab accepts ${spec.images.map((t) => t.slice(6).toUpperCase()).join(", ")} images.`,
        );
        return;
      }
      if (file.size > profile.fileBytes) {
        setError(
          extended
            ? "Files are limited to 4 MiB each."
            : "Images are limited to 512 KiB.",
        );
        return;
      }
      const current = generation.current;
      const bytes = new Uint8Array(await file.arrayBuffer());
      if (generation.current !== current) return;
      let binary = "";
      for (let i = 0; i < bytes.length; i += 0x8000)
        binary += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
      added.push({
        mime: file.type,
        data: btoa(binary),
        name: file.name.slice(0, 128),
      });
    }
    setMedia((all) => {
      const next = [...all, ...added];
      if (next.length > profile.max) {
        setError(`${spec.label} in this tab takes up to ${profile.max} files.`);
        return all;
      }
      return next;
    });
  }
  function cancel() {
    generation.current++;
    controller.current?.abort();
    costController.current?.abort();
    setPending(false);
    onBusy(false);
    setError(
      "Request cancelled. The provider may already have processed tokens.",
    );
  }
  async function run(event: React.FormEvent) {
    event.preventDefault();
    if (pending || !format) return;
    const current = ++generation.current;
    controller.current?.abort();
    costController.current?.abort();
    const ctl = new AbortController();
    controller.current = ctl;
    const timer = window.setTimeout(
      () => ctl.abort(),
      playgroundLimits.timeoutMS,
    );
    setPending(true);
    onBusy(true);
    setError("");
    setResult(null);
    setCost(null);
    setLatency(null);
    const started = performance.now();
    const startedAt = Date.now();
    try {
      const out = await sendPlaygroundDecision({
        key: gatewayKey.trim(),
        format,
        model: model.trim(),
        text: input,
        questions,
        image: media,
        extended,
        requestID: `playground-${crypto.randomUUID()}`,
        signal: ctl.signal,
      });
      if (generation.current !== current) return;
      setResult(out);
      setLatency(Math.round(performance.now() - started));
      if (costing.enabled) {
        const lookup = new AbortController();
        costController.current = lookup;
        setCost({ state: "pending" });
        resolvePlaygroundCost({
          features: costing.features,
          canReadValuation: costing.canReadValuation,
          canReadRequests: costing.canReadRequests,
          details: costing.details,
          requestID: out.requestID,
          operation: format,
          model: valuationModel(config, model.trim()),
          startedAt,
          streamed: false,
          header: out.costHeader,
          signal: lookup.signal,
        })
          .then((c) => {
            if (generation.current === current) setCost(c);
          })
          .catch(() => {});
      }
    } catch (e) {
      if (generation.current !== current) return;
      setError(
        ctl.signal.aborted
          ? "The request was cancelled or timed out. The provider may already have processed tokens."
          : e instanceof PlaygroundError
            ? e.message
            : "The request could not be completed. Review the request ID in gateway logs.",
      );
    } finally {
      window.clearTimeout(timer);
      if (generation.current === current) {
        setPending(false);
        onBusy(false);
      }
    }
  }
  const ready =
    !!gatewayKey.trim() &&
    !!model.trim() &&
    !!input.trim() &&
    questions.every((q) => q.name && q.instructions.trim());
  return (
    <div
      className="panel playground-conversation"
      aria-label="Decisions playground"
    >
      <>
        <div className="playground-section-title">
          <Scale size={17} />
          <h2>Decisions</h2>
          {spec && <span className="muted">{spec.label} format</span>}
        </div>
        <form className="playground-decisions-form" onSubmit={run}>
          <label htmlFor="decision-model">Decision alias</label>
          <select
            id="decision-model"
            value={model}
            disabled={pending}
            onChange={(e) => {
              generation.current++;
              setModel(e.target.value);
              setMedia([]);
              setResult(null);
              setCost(null);
            }}
          >
            {!aliases.length && (
              <option value="">No alias with a decision capability</option>
            )}
            {aliases.map((a) => (
              <option key={a.id} value={a.id}>
                {a.id}
              </option>
            ))}
          </select>
          <label htmlFor="decision-input">Shared input</label>
          <textarea
            id="decision-input"
            rows={4}
            value={input}
            maxLength={decisionLimits.inputCharacters}
            disabled={pending}
            onChange={(e) => setInput(e.target.value)}
            placeholder="The text every question is about…"
          />
          {spec && profile && profile.max > 0 && (
            <div className="playground-attach">
              {media.map((m, i) => (
                <div key={i} className="playground-attachment">
                  {m.mime.startsWith("image/") ? (
                    <img
                      className="playground-image"
                      src={`data:${m.mime};base64,${m.data}`}
                      alt={
                        media.length === 1
                          ? "Image to decide about"
                          : `Attachment ${i + 1}`
                      }
                    />
                  ) : (
                    <span className="muted">
                      {m.name || "File"} ({m.mime},{" "}
                      {Math.ceil(mediaBytes(m) / 1024)} KiB)
                    </span>
                  )}
                  <button
                    type="button"
                    className="identity-link danger"
                    disabled={pending}
                    onClick={() =>
                      setMedia((all) => all.filter((_, n) => n !== i))
                    }
                  >
                    {media.length === 1 && !extended
                      ? "Remove image"
                      : `Remove attachment ${i + 1}`}
                  </button>
                </div>
              ))}
              {media.length < profile.max && (
                <label className="playground-attach-label">
                  {extended
                    ? `Attach files (${profile.types
                        .map((t) => t.split("/")[1].toUpperCase())
                        .join(
                          ", ",
                        )}; up to ${profile.max}, 4 MiB each, 5 MiB in all)`
                    : `Attach image (${spec.images
                        .map((t) => t.slice(6).toUpperCase())
                        .join(", ")}, up to 512 KiB)`}
                  <input
                    type="file"
                    multiple={extended}
                    accept={profile.types.join(",")}
                    disabled={pending}
                    onChange={(e) => {
                      void attach(e.target.files);
                      e.target.value = "";
                    }}
                  />
                </label>
              )}
              {format === "systemone" && (
                <p className="muted">
                  System One images reach only TypeSafe targets; other targets
                  refuse them with 422 before any call.
                </p>
              )}
            </div>
          )}
          <div className="playground-section-title">
            <ListChecks size={17} />
            <h3>Questions</h3>
            <span className="muted">
              {questions.length} / {decisionLimits.questions}
            </span>
          </div>
          {questions.map((q, index) => (
            <fieldset
              key={index}
              className="playground-decision-question"
              aria-label={`Question ${index + 1}`}
              disabled={pending}
            >
              <div className="playground-decision-row">
                <label>
                  Name
                  <input
                    aria-label={`Question ${index + 1} name`}
                    value={q.name}
                    maxLength={64}
                    onChange={(e) => update(index, { name: e.target.value })}
                  />
                </label>
                <label>
                  Type
                  <select
                    aria-label={`Question ${index + 1} type`}
                    value={q.kind}
                    onChange={(e) =>
                      update(index, { kind: e.target.value as DecisionKind })
                    }
                  >
                    {[
                      ...kinds,
                      ...(extended && format === "systemone" ? [boxKind] : []),
                    ].map(([id, label]) => (
                      <option key={id} value={id}>
                        {label}
                      </option>
                    ))}
                  </select>
                </label>
                {questions.length > 1 && (
                  <button
                    type="button"
                    className="icon-button"
                    aria-label={`Remove question ${index + 1}`}
                    onClick={() =>
                      setQuestions((all) => all.filter((_, i) => i !== index))
                    }
                  >
                    <X size={14} />
                  </button>
                )}
              </div>
              <label>
                Instructions
                <input
                  aria-label={`Question ${index + 1} instructions`}
                  value={q.instructions}
                  maxLength={decisionLimits.instructionCharacters}
                  onChange={(e) =>
                    update(index, { instructions: e.target.value })
                  }
                  placeholder="Is the customer asking for a refund?"
                />
              </label>
              {q.kind !== "yesno" && q.kind !== "box" && (
                <label>
                  {q.kind === "choice"
                    ? "Options, one per line"
                    : "Levels from lowest to highest, one per line"}
                  <textarea
                    aria-label={`Question ${index + 1} ${q.kind === "choice" ? "options" : "levels"}`}
                    rows={3}
                    value={q.options}
                    onChange={(e) => update(index, { options: e.target.value })}
                    placeholder={
                      q.kind === "choice" ? "calm\nangry" : "low\nmedium\nhigh"
                    }
                  />
                </label>
              )}
            </fieldset>
          ))}
          {error && (
            <div className="form-error playground-error" role="alert">
              {error}
            </div>
          )}
          <div className="playground-composer-actions">
            {questions.length < decisionLimits.questions && (
              <button
                type="button"
                className="identity-button"
                disabled={pending}
                onClick={() =>
                  setQuestions((all) => [
                    ...all,
                    {
                      name: `q${all.length + 1}`,
                      kind: "yesno",
                      instructions: "",
                      options: "",
                    },
                  ])
                }
              >
                <Plus size={14} /> Add question
              </button>
            )}
            {pending ? (
              <button
                type="button"
                className="identity-button"
                onClick={cancel}
              >
                <CircleStop size={15} /> Cancel request
              </button>
            ) : (
              <button className="primary" type="submit" disabled={!ready}>
                <Scale size={15} /> Decide
              </button>
            )}
          </div>
        </form>
        {pending && (
          <p className="playground-waiting" role="status">
            Waiting for the provider…
          </p>
        )}
        {result && (
          <>
            <div
              className="playground-decision-answers"
              role="list"
              aria-label="Decision answers"
            >
              {result.answers.map((a) => (
                <article
                  key={a.name}
                  role="listitem"
                  className="playground-decision-answer"
                  aria-label={`Answer ${a.name}`}
                >
                  <header>
                    <strong>{a.name}</strong>
                    <span>
                      {a.answer ?? "not reported"}
                      {a.kind === "score" && a.score !== undefined
                        ? ` (score ${a.score.toFixed(2)})`
                        : ""}
                    </span>
                  </header>
                  <p className="muted">Confidence {percent(a.confidence)}</p>
                  {a.box && media[0]?.mime.startsWith("image/") && (
                    <div
                      className="playground-box"
                      aria-label={`Box of ${a.name} on attachment 1`}
                    >
                      <img
                        src={`data:${media[0].mime};base64,${media[0].data}`}
                        alt=""
                      />
                      <span
                        className="playground-box-frame"
                        style={{
                          top: `${a.box.top * 100}%`,
                          left: `${a.box.left * 100}%`,
                          width: `${(a.box.right - a.box.left) * 100}%`,
                          height: `${(a.box.bottom - a.box.top) * 100}%`,
                        }}
                      />
                    </div>
                  )}
                  {a.probabilities.length > 0 && (
                    <ul className="playground-probabilities">
                      {a.probabilities.map((p, i) => (
                        <li key={`${i}:${p.label}`}>
                          <span>{p.label}</span>
                          <span
                            className="playground-probability-bar"
                            aria-hidden="true"
                          >
                            <span
                              style={{ width: `${p.probability * 100}%` }}
                            />
                          </span>
                          <span>{percent(p.probability)}</span>
                        </li>
                      ))}
                    </ul>
                  )}
                </article>
              ))}
            </div>
            <footer
              className="playground-metadata"
              aria-label="Last request metadata"
            >
              <div>
                <span>Request ID</span>
                <code>{result.requestID}</code>
              </div>
              {result.traceID && (
                <div>
                  <span>Trace ID</span>
                  <code>{result.traceID}</code>
                </div>
              )}
              <div>
                <span>Reported tokens</span>
                <strong>
                  Input {result.inputTokens ?? "unavailable"} · Output{" "}
                  {result.outputTokens ?? "unavailable"}
                </strong>
              </div>
              <div>
                <span>Elapsed in browser</span>
                <strong>{latency} ms</strong>
              </div>
              {costing.enabled && (
                <div>
                  <span>Cost</span>
                  <PlaygroundCostLabel cost={cost} bare />
                </div>
              )}
            </footer>
          </>
        )}
      </>
      {showCode && format && (
        <PlaygroundCode
          decision={{
            origin: window.location.origin,
            format,
            model,
            input,
            questions,
            image: media,
          }}
        />
      )}
    </div>
  );
}
