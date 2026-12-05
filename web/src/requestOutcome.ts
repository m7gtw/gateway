// How a request log row ended, beyond its HTTP status. An answer that had
// already started and did not reach its end keeps the status the client
// received (usually 200) and carries a cut code: the row is a failure, and
// the log's error filter and every error count include it.
export type RequestOutcome = { status: number; error_code?: string };

const cutAnswers: Record<string, { note: string; title: string }> = {
  stream_interrupted: {
    note: "interrupted",
    title:
      "The provider cut the answer after it started. The client received this status and a stream_interrupted error event.",
  },
  stream_aborted: {
    note: "aborted",
    title:
      "The gateway ended the answer after it started: an administrative stop, an output guardrail or an internal failure.",
  },
  client_closed_stream: {
    note: "client closed",
    title: "The client stopped reading the answer before its end.",
  },
};

function cutAnswer(e: RequestOutcome) {
  return e.status < 400 && e.error_code ? cutAnswers[e.error_code] : undefined;
}

export function requestFailed(e: RequestOutcome): boolean {
  return e.status >= 400 || cutAnswer(e) !== undefined;
}

// The words shown beside the status, or "" when the status says it all.
export function requestOutcomeNote(e: RequestOutcome): string {
  return cutAnswer(e)?.note ?? "";
}

// The explanation of that note, for a tooltip.
export function requestOutcomeTitle(e: RequestOutcome): string | undefined {
  return cutAnswer(e)?.title;
}

// How routing status describes one target of an alias, by the strategy the
// router applies to it.
// selected is the requests whose first provider send went to the target,
// whatever the strategy.
export function routingTargetNote(
  strategy: string,
  target: { index: number; selected: number; in_flight?: number },
): string {
  const first = `first choice of ${target.selected}`;
  switch (strategy) {
    case "smooth_weighted":
      return first;
    case "least_busy":
      return `in flight ${target.in_flight ?? 0} · ${first}`;
    case "cost":
      return `cheapest first, then position ${target.index + 1} · ${first}`;
    case "latency":
    case "adaptive":
      return `declared position ${target.index + 1} · ${first}`;
    default:
      return `ordered priority ${target.index + 1} · ${first}`;
  }
}
