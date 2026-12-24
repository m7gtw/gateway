import React, { useEffect, useId, useRef, useState } from "react";
import { Info } from "lucide-react";
import "./ui-kit.css";

// Explanations stay one click away instead of filling the screen: a small
// info icon that shows its text on hover, focus or click (web/AGENTS.md,
// "Simple by default"). Use it for any help longer than a short phrase.
export function Help({
  children,
  label = "More information",
  align = "start",
}: {
  children: React.ReactNode;
  label?: string;
  align?: "start" | "end";
}) {
  const [display, setDisplay] = useState<"auto" | "open" | "dismissed">("auto");
  const open = display === "open";
  const root = useRef<HTMLSpanElement>(null);
  const id = useId();
  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      if (!root.current?.contains(e.target as Node)) setDisplay("auto");
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented) return;
      e.preventDefault();
      e.stopPropagation();
      setDisplay("dismissed");
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);
  return (
    <span
      className="help-tip"
      data-open={open || undefined}
      data-dismissed={display === "dismissed" || undefined}
      ref={root}
      onPointerEnter={() => {
        if (display === "dismissed") setDisplay("auto");
      }}
      onFocus={(event) => {
        if (
          display === "dismissed" &&
          !event.currentTarget.contains(event.relatedTarget)
        )
          setDisplay("auto");
      }}
      onKeyDown={(event) => {
        if (event.key !== "Escape" || display === "dismissed") return;
        event.preventDefault();
        event.stopPropagation();
        setDisplay("dismissed");
      }}
    >
      <button
        type="button"
        className="help-tip-button"
        aria-label={label}
        aria-expanded={open}
        aria-describedby={id}
        onClick={(e) => {
          // Inside a <label> a click must not reach the control.
          e.preventDefault();
          e.stopPropagation();
          setDisplay(open ? "dismissed" : "open");
        }}
      >
        <Info size={13} aria-hidden="true" />
      </button>
      <span
        className="help-tip-bubble"
        id={id}
        role="tooltip"
        data-align={align}
      >
        {children}
      </span>
    </span>
  );
}

// Optional and advanced fields fold under one line, closed by default:
// what is required comes first and alone (web/AGENTS.md, "Simple by
// default"). `summary` names what is inside, e.g. "Limits and expiry".
export function More({
  summary,
  children,
  defaultOpen = false,
  hint,
}: {
  summary: React.ReactNode;
  children: React.ReactNode;
  defaultOpen?: boolean;
  hint?: React.ReactNode;
}) {
  return (
    <details className="more-section" open={defaultOpen || undefined}>
      <summary>
        <span className="more-section-title">{summary}</span>
        {hint && <span className="more-section-hint">{hint}</span>}
      </summary>
      <div className="more-section-body">{children}</div>
    </details>
  );
}
