import { useEffect, useState } from "react";
import { api, type Config } from "./api";

type PanicState = {
  engaged: boolean;
  reason: string;
  actor: string;
  at: string;
};

// Emergency stop. While engaged every inference, agent and
// realtime request is refused and background work pauses; the console stays
// up so it can be released. Any role that can read config sees the banner;
// only administrators (features:manage) can throw or release the switch.
export function PanicControl({
  config,
  csrf,
  onEngagedChange,
}: {
  config: Config;
  csrf: string;
  onEngagedChange?: (engaged: boolean) => void;
}) {
  const [state, setState] = useState<PanicState | null>(null);
  // The status indicator must not say "ready" while traffic is stopped.
  useEffect(() => {
    onEngagedChange?.(!!state?.engaged);
  }, [state?.engaged, onEngagedChange]);
  const [error, setError] = useState("");
  const canSwitch = config.permissions.includes("features:manage");
  // Off, a stop can still be seen and released, never engaged.
  const canEngage = canSwitch && config.features.emergency_stop !== false;
  async function load() {
    try {
      setState(await api<PanicState>("/panic"));
    } catch {
      // A console without the permission simply shows nothing.
    }
  }
  useEffect(() => {
    void load();
    const timer = window.setInterval(() => void load(), 10000);
    return () => window.clearInterval(timer);
  }, []);
  async function engage() {
    const reason = window.prompt(
      "!panic: every request and background job stops. Reason?",
    );
    if (!reason?.trim()) return;
    try {
      setState(
        await api<PanicState>(
          "/panic",
          { method: "POST", body: JSON.stringify({ reason }) },
          csrf,
        ),
      );
      setError("");
    } catch (e) {
      setError((e as Error).message);
    }
  }
  async function release() {
    if (!window.confirm("Release the emergency stop and resume traffic?"))
      return;
    try {
      setState(
        await api<PanicState>("/panic", { method: "DELETE", body: "{}" }, csrf),
      );
      setError("");
    } catch (e) {
      setError((e as Error).message);
    }
  }
  if (state?.engaged)
    return (
      <div className="panic-banner" role="alert">
        <strong>!panic engaged.</strong> All traffic and background work are
        stopped. Reason: {state.reason} · by {state.actor} ·{" "}
        {new Date(state.at).toLocaleString()}
        {canSwitch && (
          <button className="panic-release" onClick={() => void release()}>
            Release
          </button>
        )}
        {error && <span> {error}</span>}
      </div>
    );
  // What the button does, when to press it and who may, on hover or focus.
  return canEngage && state ? (
    <span className="panic-wrap">
      <button
        className="panic-button"
        aria-describedby="panic-tip"
        onClick={() => void engage()}
      >
        !panic
      </button>
      <span id="panic-tip" role="tooltip" className="panic-tip">
        <strong>Emergency stop.</strong> Refuses every inference request (503)
        and pauses background jobs; the console, admin API, health and metrics
        stay up.
        <br />
        <strong>When:</strong> an incident you cannot contain otherwise, such as
        runaway spend, a leaked key or a provider returning harmful output.
        <br />
        <strong>Who:</strong> administrators with the features:manage
        permission. Release it here when the incident is over.
      </span>
    </span>
  ) : null;
}
