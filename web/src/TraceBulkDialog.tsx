import { useEffect, useState } from "react";
import { api } from "./api";
import { targetsOf, type BulkRow, type QueueKind } from "./reviewModel";

export type { BulkRow } from "./reviewModel";

// BulkDialog adds the selected rows' requests to a review queue or, from
// their captured content, to a dataset. Both go through the Evaluations
// APIs, which check the team of every target.
export function BulkDialog({
  kind,
  csrf,
  rows,
  reviewV2,
  spanItems,
  onClose,
}: {
  kind: "queue" | "dataset";
  csrf: string;
  rows: BulkRow[];
  // review_multi_annotator: a queue also takes the trace, the span or
  // the session of a row.
  reviewV2?: boolean;
  // experiment_traces: a dataset item made from a span keeps
  // the span as its source, with a field mapping and a preview.
  spanItems?: boolean;
  onClose: (message?: string) => void;
}) {
  const [targets, setTargets] = useState<
    { id: string; name: string; team_id: string; scope?: string }[] | null
  >(null);
  const [as, setAs] = useState<QueueKind>("request");
  const [choice, setChoice] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [inputMap, setInputMap] = useState<"messages" | "last_user">(
    "messages",
  );
  const [withOutput, setWithOutput] = useState(true);
  const [preview, setPreview] = useState<{
    input: unknown;
    expected_output?: unknown;
  } | null>(null);
  useEffect(() => {
    api<{ data: { id: string; name: string; team_id: string }[] }>(
      kind === "queue" ? "/evals/queues" : "/evals/datasets",
    )
      .then((r) => {
        setTargets(r.data ?? []);
        setChoice(r.data?.[0]?.id ?? "");
      })
      .catch((e: Error) => setError(e.message));
  }, [kind]);
  const target = targets?.find((t) => t.id === choice);
  const ownRows = rows.filter((r) => !target || r.team_id === target.team_id);
  // The kinds the rows can be added as, narrowed by the queue's scope.
  const kinds: QueueKind[] =
    kind === "dataset" && spanItems
      ? (["span", "request"] as QueueKind[]).filter(
          (k) => targetsOf(ownRows, k).length > 0,
        )
      : kind === "queue" && reviewV2
        ? (["request", "trace", "span", "session"] as QueueKind[]).filter(
            (k) =>
              targetsOf(ownRows, k).length > 0 &&
              (!target?.scope ||
                target.scope === "any" ||
                target.scope === k ||
                (k === "request" && target.scope !== "session")),
          )
        : ["request"];
  // A span row goes as a span, a trace as a trace, when the queue takes it.
  const preferred: QueueKind = kinds.includes("span")
    ? "span"
    : target?.scope &&
        target.scope !== "any" &&
        kinds.includes(target.scope as QueueKind)
      ? (target.scope as QueueKind)
      : (kinds[0] ?? "request");
  const chosenKind = kinds.includes(as) ? as : preferred;
  useEffect(() => {
    setAs(preferred);
  }, [choice, kinds.join(",")]);
  const requests = targetsOf(ownRows, chosenKind);
  // From spans: the body of from-spans for the chosen rows.
  const spanBody = (dryRun: boolean) => ({
    spans: requests.slice(0, 100).map((ref) => {
      const [trace_id, span_id] = ref.split("/");
      return { trace_id, span_id };
    }),
    input: inputMap,
    include_output: withOutput,
    dry_run: dryRun,
  });
  const fromSpans = kind === "dataset" && chosenKind === "span";
  return (
    <div className="modal-backdrop" onClick={() => onClose()}>
      <div
        className="traces-dialog"
        role="dialog"
        aria-label={kind === "queue" ? "Add to review queue" : "Add to dataset"}
        onClick={(e) => e.stopPropagation()}
      >
        <h3>{kind === "queue" ? "Add to review queue" : "Add to dataset"}</h3>
        {error && (
          <p className="journey-error" role="alert">
            {error}
          </p>
        )}
        {targets && !targets.length && (
          <p className="drawer-intro">
            There is no {kind === "queue" ? "review queue" : "dataset"} yet;
            create one under Evaluations.
          </p>
        )}
        {targets && targets.length > 0 && (
          <>
            <label>
              {kind === "queue" ? "Queue" : "Dataset"}
              <select
                value={choice}
                onChange={(e) => setChoice(e.target.value)}
              >
                {targets.map((t) => (
                  <option key={t.id} value={t.id}>
                    {t.name}
                  </option>
                ))}
              </select>
            </label>
            {kinds.length > 1 && (
              <label>
                Add as
                <select
                  aria-label="Add as"
                  value={chosenKind}
                  onChange={(e) => setAs(e.target.value as QueueKind)}
                >
                  {kinds.map((k) => (
                    <option key={k} value={k}>
                      {k === "request"
                        ? "Request (the captured request)"
                        : k === "trace"
                          ? "Trace (the whole trace)"
                          : k === "span"
                            ? "Span (this span)"
                            : "Session (the conversation)"}
                    </option>
                  ))}
                </select>
              </label>
            )}
            <p className="drawer-intro">
              {requests.length} of {rows.length} selected rows have a{" "}
              {chosenKind} of this {kind === "queue" ? "queue" : "dataset"}'s
              team.
              {kind === "dataset"
                ? " A dataset item is made from the request's captured content."
                : ""}
              {fromSpans ? " The item keeps the span as its source." : ""}
            </p>
            {fromSpans && (
              <fieldset className="span-dataset-mapping">
                <legend>Field mapping</legend>
                <label>
                  Input
                  <select
                    aria-label="Input mapping"
                    value={inputMap}
                    onChange={(e) => {
                      setInputMap(e.target.value as "messages" | "last_user");
                      setPreview(null);
                    }}
                  >
                    <option value="messages">
                      The conversation (input messages)
                    </option>
                    <option value="last_user">
                      The last user message (text)
                    </option>
                  </select>
                </label>
                <label className="identity-check">
                  <input
                    type="checkbox"
                    checked={withOutput}
                    onChange={(e) => {
                      setWithOutput(e.target.checked);
                      setPreview(null);
                    }}
                  />{" "}
                  Expected output is the captured answer
                </label>
                <button
                  type="button"
                  className="identity-button"
                  disabled={busy || !requests.length}
                  onClick={async () => {
                    setError("");
                    try {
                      const r = await api<{
                        items: { input: unknown; expected_output?: unknown }[];
                      }>(
                        `/evals/datasets/${encodeURIComponent(choice)}/items/from-spans`,
                        {
                          method: "POST",
                          body: JSON.stringify(spanBody(true)),
                        },
                        csrf,
                      );
                      setPreview(r.items[0] ?? null);
                    } catch (e) {
                      setError((e as Error).message);
                    }
                  }}
                >
                  Preview the first item
                </button>
                {preview && (
                  <dl
                    className="span-dataset-preview"
                    aria-label="Item preview"
                  >
                    <dt>Input</dt>
                    <dd>{JSON.stringify(preview.input)}</dd>
                    <dt>Expected output</dt>
                    <dd>
                      {preview.expected_output === undefined
                        ? "none"
                        : JSON.stringify(preview.expected_output)}
                    </dd>
                  </dl>
                )}
              </fieldset>
            )}
          </>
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
            disabled={busy || !target || !requests.length}
            onClick={async () => {
              setBusy(true);
              setError("");
              try {
                if (kind === "queue")
                  await api(
                    `/evals/queues/${encodeURIComponent(choice)}/items`,
                    {
                      method: "POST",
                      body: JSON.stringify({
                        targets: requests
                          .slice(0, 500)
                          .map((id) => ({ type: chosenKind, id })),
                      }),
                    },
                    csrf,
                  );
                else if (fromSpans)
                  await api(
                    `/evals/datasets/${encodeURIComponent(choice)}/items/from-spans`,
                    { method: "POST", body: JSON.stringify(spanBody(false)) },
                    csrf,
                  );
                else
                  await api(
                    `/evals/datasets/${encodeURIComponent(choice)}/items/from-captures`,
                    {
                      method: "POST",
                      body: JSON.stringify({
                        request_ids: requests.slice(0, 100),
                      }),
                    },
                    csrf,
                  );
                onClose(
                  `${Math.min(requests.length, kind === "queue" ? 500 : 100)} ${chosenKind}${requests.length === 1 ? "" : "s"} sent to ${target!.name}.`,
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
