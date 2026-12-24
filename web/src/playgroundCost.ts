// Cost per message of the Playground (playground_message_cost).
// The number is always the gateway's own valuation of that request, never
// an estimate in the browser:
//   1. the X-Gateway-Cost-USD header of the answer (server.response_headers.cost),
//      which the gateway sends only when the cost is known;
//   2. otherwise, for a role with analytics:read and usage_valuation on, the
//      valuation record of that request ID from GET /api/v1/admin/valuation,
//      which also names the reason when the cost is unknown;
//   3. otherwise "unknown", with the reason the console can prove.
// A stream's in-band cost (server.response_headers.stream_cost)
// counts as the header, and the record is read directly by its request ID
// (GET /api/v1/admin/requests/{id}) instead of scanning a time window.

export type ChargeLine = {
  attempt: number;
  provider: string;
  model: string;
  outcome: string;
  status?: number;
  final: boolean;
  state: string;
  reason?: string;
  amountUSD?: string;
};

export type PlaygroundCost =
  | {
      state: "known";
      amountUSD: string;
      source: "header" | "stream" | "valuation";
      estimated?: boolean;
      basis?: string;
      lines?: ChargeLine[];
    }
  | { state: "unknown"; reason: string; lines?: ChargeLine[] }
  | { state: "pending" };

// Valuations carry USD with up to 24 decimals ("0.000004700000000000000000").
const decimal = /^\d{1,18}(\.\d{1,24})?$/;

// costFromHeader keeps the header only when it is a plain non-negative
// decimal; anything else is treated as absent.
export function costFromHeader(value: string | null | undefined) {
  return value && decimal.test(value) ? value : undefined;
}

export function formatUSD(amount: string) {
  return `US$ ${amount}`;
}

type ValuationItem = {
  request_id?: unknown;
  state?: unknown;
  reason?: unknown;
  basis?: unknown;
  amount_usd?: unknown;
};

export function valuationBasis(value: unknown) {
  return Array.isArray(value)
    ? value
        .filter((entry): entry is string => typeof entry === "string")
        .join("\n")
    : undefined;
}

const reasonText = /^[a-z0-9_]{1,64}$/;

export type CostLookup = {
  features: Record<string, boolean>;
  canReadValuation: boolean;
  requestID: string;
  operation: string;
  model: string;
  startedAt: number;
  streamed: boolean;
  header?: string;
  costState?: string;
  // The stream's in-band cost, and whether this role may read
  // request records (logs:read) for the direct lookup.
  inBand?: string;
  canReadRequests?: boolean;
  // With playground_cost_details: read the charge lines even when the
  // amount is already known.
  details?: boolean;
  signal: AbortSignal;
  // Overridable for unit tests.
  fetcher?: typeof fetch;
  delays?: number[];
};

function sleep(ms: number, signal: AbortSignal) {
  return new Promise<void>((resolve, reject) => {
    if (signal.aborted) return reject(signal.reason);
    const timer = setTimeout(resolve, ms);
    signal.addEventListener(
      "abort",
      () => {
        clearTimeout(timer);
        reject(signal.reason);
      },
      { once: true },
    );
  });
}

function chargeLines(value: unknown): ChargeLine[] | undefined {
  if (!Array.isArray(value)) return undefined;
  const lines = value
    .slice(0, 100)
    .filter((l: any) => l && Number.isInteger(l.attempt))
    .map((l: any) => ({
      attempt: l.attempt,
      provider: typeof l.provider === "string" ? l.provider.slice(0, 64) : "",
      model: typeof l.model === "string" ? l.model.slice(0, 128) : "",
      outcome:
        typeof l.outcome === "string" && reasonText.test(l.outcome)
          ? l.outcome
          : "unknown",
      ...(Number.isInteger(l.status) ? { status: l.status } : {}),
      final: l.final === true,
      state:
        typeof l.state === "string" && reasonText.test(l.state)
          ? l.state
          : "unknown",
      ...(typeof l.reason === "string" && reasonText.test(l.reason)
        ? { reason: l.reason }
        : {}),
      ...(typeof l.amount_usd === "string" && decimal.test(l.amount_usd)
        ? { amountUSD: trimDecimal(l.amount_usd) }
        : {}),
    }));
  return lines.length ? lines : undefined;
}

function trimDecimal(amount: string) {
  return amount.includes(".")
    ? amount.replace(/0+$/, "").replace(/\.$/, "")
    : amount;
}

// requestLookup reads the request's own record: one GET by
// request ID, retried while the record is not written yet.
async function requestLookup(input: CostLookup): Promise<PlaygroundCost> {
  const fetcher = input.fetcher ?? fetch;
  let last: PlaygroundCost = {
    state: "unknown",
    reason:
      "no record of this request ID is visible yet (it may be recorded later, or belong to a team outside your console scope)",
  };
  for (const delay of input.delays ?? [400, 1200, 2500]) {
    try {
      await sleep(delay, input.signal);
      const response = await fetcher(
        `/api/v1/admin/requests/${encodeURIComponent(input.requestID)}`,
        {
          credentials: "same-origin",
          cache: "no-store",
          redirect: "error",
          signal: input.signal,
          headers: { Accept: "application/json" },
        },
      );
      if (response.status === 404) {
        await response.body?.cancel();
        continue;
      }
      if (!response.ok) {
        await response.body?.cancel();
        return {
          state: "unknown",
          reason: `the request lookup failed (HTTP ${response.status})`,
        };
      }
      const record = (await response.json()) as {
        valuation?: {
          state?: unknown;
          reason?: unknown;
          basis?: unknown;
          amount_usd?: unknown;
          charge_lines?: unknown;
        };
      };
      const v = record?.valuation;
      if (!v)
        return {
          state: "unknown",
          reason: "the request record carries no valuation for your role",
        };
      // Lines are shown only with playground_cost_details.
      const lines = input.details ? chargeLines(v.charge_lines) : undefined;
      if (v.state === "unvalued") {
        last = {
          state: "unknown",
          reason:
            "the gateway valued this request as unvalued (valuation_not_recorded)",
        };
        continue;
      }
      if (
        (v.state === "known" || v.state === "estimated") &&
        typeof v.amount_usd === "string" &&
        decimal.test(v.amount_usd)
      )
        return {
          state: "known",
          amountUSD: trimDecimal(v.amount_usd),
          source: "valuation",
          ...(v.state === "estimated"
            ? { estimated: true, basis: valuationBasis(v.basis) }
            : {}),
          ...(lines ? { lines } : {}),
        };
      const state =
        typeof v.state === "string" && reasonText.test(v.state)
          ? v.state
          : "unknown";
      const reason =
        typeof v.reason === "string" && reasonText.test(v.reason)
          ? v.reason
          : "not stated";
      return {
        state: "unknown",
        reason: `the gateway valued this request as ${state} (${reason})`,
        ...(lines ? { lines } : {}),
      };
    } catch (failure) {
      if (input.signal.aborted) throw failure;
      return { state: "unknown", reason: "the request lookup failed" };
    }
  }
  return last;
}

// resolvePlaygroundCost returns the request's valued cost or why it is
// unknown. The usage record is written after the answer reaches the client,
// so the valuation lookup retries a few times before it gives up.
export async function resolvePlaygroundCost(
  input: CostLookup,
): Promise<PlaygroundCost> {
  const header = costFromHeader(input.header);
  const inBand = costFromHeader(input.inBand);
  const quick: PlaygroundCost | null = header
    ? {
        state: "known",
        amountUSD: header,
        source: "header",
        ...(input.costState === "estimated" ? { estimated: true } : {}),
      }
    : inBand
      ? { state: "known", amountUSD: inBand, source: "stream" }
      : null;
  const direct =
    input.features.usage_valuation &&
    input.features.usage_analytics &&
    input.canReadValuation &&
    input.canReadRequests;
  if (quick && !((input.details || quick.estimated) && direct)) return quick;
  if (direct) {
    const found = await requestLookup(input);
    if (!quick) return found;
    // The amount the answer carried stands; the record adds its lines.
    return {
      ...quick,
      ...(found.state === "known" && found.estimated
        ? { estimated: true, basis: found.basis }
        : {}),
      ...(found.state !== "pending" && found.lines?.length
        ? { lines: found.lines }
        : {}),
    };
  }
  if (quick) return quick;
  if (!input.features.usage_valuation)
    return {
      state: "unknown",
      reason: "usage valuation is off (usage_valuation)",
    };
  if (!input.canReadValuation)
    return {
      state: "unknown",
      reason: input.streamed
        ? "a streamed answer's cost arrives as an HTTP trailer, which the browser cannot read (server.response_headers.stream_cost adds it to the stream), and your role cannot read valuation records"
        : "the answer carried no X-Gateway-Cost-USD header (server.response_headers.cost off, or the gateway could not value it) and your role cannot read valuation records",
    };
  const fetcher = input.fetcher ?? fetch;
  // Two minutes either side absorb browser/server clock skew.
  const from = new Date(input.startedAt - 2 * 60 * 1000).toISOString();
  const to = new Date(Date.now() + 50 * 1000).toISOString();
  const query = new URLSearchParams({
    from,
    to,
    operation: input.operation,
    model: input.model,
    offset: "0",
  });
  for (const delay of input.delays ?? [400, 1200, 2500]) {
    try {
      await sleep(delay, input.signal);
      let item: ValuationItem | undefined;
      for (let page = 0, offset = 0; page < 3 && !item; page++) {
        query.set("offset", String(offset));
        const response = await fetcher(`/api/v1/admin/valuation?${query}`, {
          credentials: "same-origin",
          cache: "no-store",
          redirect: "error",
          signal: input.signal,
          headers: { Accept: "application/json" },
        });
        if (!response.ok) {
          await response.body?.cancel();
          return {
            state: "unknown",
            reason: `the valuation lookup failed (HTTP ${response.status})`,
          };
        }
        const report = (await response.json()) as {
          items?: ValuationItem[];
          has_more?: unknown;
          next_offset?: unknown;
        };
        item = Array.isArray(report?.items)
          ? report.items.find((i) => i?.request_id === input.requestID)
          : undefined;
        if (
          item ||
          report?.has_more !== true ||
          typeof report.next_offset !== "number"
        )
          break;
        offset = report.next_offset;
      }
      if (!item) continue;
      if (
        (item.state === "known" || item.state === "estimated") &&
        typeof item.amount_usd === "string" &&
        decimal.test(item.amount_usd)
      )
        return {
          state: "known",
          amountUSD: item.amount_usd.includes(".")
            ? item.amount_usd.replace(/0+$/, "").replace(/\.$/, "")
            : item.amount_usd,
          source: "valuation",
          ...(item.state === "estimated"
            ? { estimated: true, basis: valuationBasis(item.basis) }
            : {}),
        };
      if (item.state === "known")
        return {
          state: "unknown",
          reason:
            "the gateway valued this request, but its amount cannot be displayed here; see Request logs",
        };
      const state =
        typeof item.state === "string" && reasonText.test(item.state)
          ? item.state
          : "unknown";
      const reason =
        typeof item.reason === "string" && reasonText.test(item.reason)
          ? item.reason
          : "not stated";
      return {
        state: "unknown",
        reason: `the gateway valued this request as ${state} (${reason})`,
      };
    } catch (failure) {
      if (input.signal.aborted) throw failure;
      return { state: "unknown", reason: "the valuation lookup failed" };
    }
  }
  return {
    state: "unknown",
    reason:
      "no valuation record of this request ID is visible yet (it may be recorded later, or belong to a team outside your console scope)",
  };
}
