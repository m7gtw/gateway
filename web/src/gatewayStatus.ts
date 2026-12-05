import { useEffect, useState } from "react";

// What the console can truthfully say about the gateway: the readiness of the
// instance serving this page (GET /health/ready). It is not provider health
// and not a claim that the open page refreshes itself.
export type GatewayState = "checking" | "ready" | "draining" | "unavailable";
export type GatewayStatus = { state: GatewayState; checkedAt: number | null };
export type GatewayView = {
  state: GatewayState | "stale" | "stopped";
  label: string;
  short: string;
  title: string;
};

export const GATEWAY_STATUS_INTERVAL_MS = 30_000;

// Exported for tests: a timeout reports "unavailable", a caller abort rethrows.
export class TimeoutReason extends Error {}
const CHECK_TIMEOUT_MS = 5_000;

export async function checkReadiness(
  signal: AbortSignal,
): Promise<GatewayState> {
  try {
    const response = await fetch("/health/ready", {
      cache: "no-store",
      credentials: "omit",
      signal,
    });
    if (response.ok) return "ready";
    return response.status === 503 ? "draining" : "unavailable";
  } catch (error) {
    if (signal.aborted && !(signal.reason instanceof TimeoutReason))
      throw error;
    return "unavailable";
  }
}

const labels: Record<GatewayView["state"], [string, string]> = {
  checking: ["Checking gateway…", "CHECKING"],
  ready: ["Gateway ready", "READY"],
  draining: ["Gateway draining", "DRAINING"],
  unavailable: ["Gateway unavailable", "UNAVAILABLE"],
  stale: ["Gateway status stale", "STALE"],
  stopped: ["Traffic stopped", "STOPPED"],
};

export function gatewayView(
  status: GatewayStatus,
  now: number,
  stopped = false,
): GatewayView {
  // A result older than two intervals (for example after the tab slept) is
  // not presented as current.
  const stale =
    status.checkedAt !== null &&
    now - status.checkedAt > 2 * GATEWAY_STATUS_INTERVAL_MS;
  // An engaged emergency stop refuses inference while the process stays
  // ready, so it takes precedence over a ready answer.
  const state =
    stopped && status.state === "ready" && !stale
      ? "stopped"
      : stale
        ? "stale"
        : status.state;
  const [label, short] = labels[state];
  const when =
    status.checkedAt === null
      ? "not checked yet"
      : `last checked ${new Date(status.checkedAt).toLocaleTimeString()}`;
  return {
    state,
    label,
    short,
    title: `Readiness of the gateway process that answered, ${when}; rechecked every ${GATEWAY_STATUS_INTERVAL_MS / 1000} s while this tab is visible. It does not check PostgreSQL or providers; behind a load balancer another replica may answer.`,
  };
}

export function useGatewayStatus(stopped = false): GatewayView {
  const [status, setStatus] = useState<GatewayStatus>({
    state: "checking",
    checkedAt: null,
  });
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    let current: AbortController | null = null;
    let timer: ReturnType<typeof setInterval> | null = null;
    const check = () => {
      current?.abort();
      const controller = new AbortController();
      current = controller;
      const timeout = setTimeout(
        () => controller.abort(new TimeoutReason("readiness check timed out")),
        CHECK_TIMEOUT_MS,
      );
      checkReadiness(controller.signal)
        .then((state) => {
          if (current !== controller) return;
          const at = Date.now();
          setStatus({ state, checkedAt: at });
          setNow(at);
        })
        .catch(() => undefined)
        .finally(() => clearTimeout(timeout));
    };
    const schedule = () => {
      if (timer) clearInterval(timer);
      timer = null;
      if (document.visibilityState !== "visible") return;
      check();
      timer = setInterval(() => {
        setNow(Date.now());
        check();
      }, GATEWAY_STATUS_INTERVAL_MS);
    };
    // Returning to the tab rechecks at once and shows "checking" until the
    // answer: an old result is neither presented as current nor flashed as
    // stale (the staleness clock moves on the result).
    let hiddenAt = 0;
    const onVisibility = () => {
      if (document.visibilityState !== "visible") hiddenAt = Date.now();
      else if (hiddenAt && Date.now() - hiddenAt > GATEWAY_STATUS_INTERVAL_MS)
        // Only a long absence hides the old answer: a quick tab switch should
        // not announce "checking" and then the same state again.
        setStatus((old) => ({ ...old, state: "checking" }));
      schedule();
    };
    schedule();
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      document.removeEventListener("visibilitychange", onVisibility);
      if (timer) clearInterval(timer);
      current?.abort();
    };
  }, []);
  return gatewayView(status, now, stopped);
}
