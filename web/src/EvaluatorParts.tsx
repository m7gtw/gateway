import { useEffect, useRef, useState, type ReactNode } from "react";
import { api } from "./api";
import {
  evaluatorType,
  scopeLabels,
  sparklinePoints,
  statusLabels,
  typeLabels,
  type EvaluatorRecord,
} from "./evaluators.ts";
import "./evaluators.css";

// Small parts the evaluator screens share.

// EvaluatorChips are an evaluator's type, scope and status, and whether
// the configuration file declares it.
export function EvaluatorChips({ ev }: { ev: EvaluatorRecord }) {
  const type = evaluatorType(ev);
  const status = ev.status ?? "draft";
  return (
    <span className="evaluator-chips">
      <span className={`evaluator-chip is-type-${type}`}>
        {typeLabels[type]}
      </span>
      <span className="evaluator-chip is-scope">
        {scopeLabels[ev.scope ?? "span"]}
      </span>
      <span
        className={`evaluator-chip is-status-${status}`}
        title={
          status === "paused" && ev.paused_reason ? ev.paused_reason : undefined
        }
      >
        {statusLabels[status] ?? status}
      </span>
      {ev.managed_by === "yaml" && (
        <span
          className="evaluator-chip is-managed"
          title="Declared in the configuration file: read-only here"
        >
          Managed by configuration
        </span>
      )}
    </span>
  );
}

// Sparkline is the 7-day line of the list: decoration beside the number,
// which says the same.
export function Sparkline({ daily }: { daily: number[] }) {
  if (!daily.length) return null;
  return (
    <svg
      className="evaluator-sparkline"
      width={72}
      height={20}
      viewBox="0 0 72 20"
      role="img"
      aria-label={`Results per day, last ${daily.length} days: ${daily.join(", ")}`}
    >
      <polyline points={sparklinePoints(daily)} />
    </svg>
  );
}

// Dialog is a centred confirmation over the screen; Escape and the
// backdrop cancel it.
export function Dialog({
  label,
  onClose,
  children,
}: {
  label: string;
  onClose: () => void;
  children: ReactNode;
}) {
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    box.current?.focus();
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);
  return (
    <div className="modal-backdrop evaluator-backdrop" onClick={onClose}>
      <div
        ref={box}
        className="evaluator-dialog"
        role="dialog"
        aria-modal="true"
        aria-label={label}
        tabIndex={-1}
        onClick={(e) => e.stopPropagation()}
      >
        <h3>{label}</h3>
        {children}
      </div>
    </div>
  );
}

// useNarrow follows the width below which the editor is read-only
// (< 768 px).
export function useNarrow(): boolean {
  const query = "(max-width: 767px)";
  const [narrow, setNarrow] = useState(
    () => window.matchMedia?.(query).matches ?? false,
  );
  useEffect(() => {
    const media = window.matchMedia?.(query);
    if (!media) return;
    const onChange = () => setNarrow(media.matches);
    onChange();
    media.addEventListener("change", onChange);
    return () => media.removeEventListener("change", onChange);
  }, []);
  return narrow;
}

// useLoad reads one admin resource and reads it again when its path or
// the version changes; a late answer of an earlier path is dropped.
export function useLoad<T>(
  path: string | null,
  version: unknown = 0,
): { data: T | null; error: string; loading: boolean } {
  const [state, setState] = useState<{
    path: string | null;
    data: T | null;
    error: string;
  }>({ path: null, data: null, error: "" });
  useEffect(() => {
    if (!path) {
      setState({ path, data: null, error: "" });
      return;
    }
    const controller = new AbortController();
    api<T>(path, { signal: controller.signal })
      .then((data) => setState({ path, data, error: "" }))
      .catch((e: Error) => {
        if (!controller.signal.aborted)
          setState({ path, data: null, error: e.message });
      });
    return () => controller.abort();
  }, [path, version]);
  const current = state.path === path;
  return {
    data: current ? state.data : null,
    error: current ? state.error : "",
    loading: !!path && !current,
  };
}
