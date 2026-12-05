import type { StructuredCheck } from "./playgroundStructured";

// StructuredView renders a JSON answer as escaped, indented text
// with the browser's reading of it. Nothing in it is interpreted as markup.
export function StructuredView({ check }: { check: StructuredCheck }) {
  return (
    <div className="playground-structured" aria-label="Structured output">
      <span className={`playground-structured-state ${check.state}`}>
        {check.state === "valid"
          ? "Structured output · valid JSON"
          : check.state === "mismatch"
            ? `Structured output · ${check.reason}`
            : `Structured output · ${check.reason}`}
      </span>
      {check.state !== "invalid" && <pre>{check.pretty}</pre>}
    </div>
  );
}
