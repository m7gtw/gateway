import { useState } from "react";
import { Check, Copy } from "lucide-react";
import { middle, requestHref } from "./format";
import "./dataDisplay.css";

// Identifier prints a long ID on one line: shortened in the middle, never
// wrapped inside the ID, with the full value as a tooltip and a copy
// button. A request ID can link to its request log entry and journey
// (evaluation screens printed request IDs as plain text).
export function Identifier({
  value,
  request = false,
  max = 28,
  copy = true,
  onOpen,
}: {
  value: string;
  // request links the ID to #/logs/request/<id>.
  request?: boolean;
  max?: number;
  copy?: boolean;
  // onOpen opens the ID in place (the journey drawer of the logs page).
  onOpen?: (value: string) => void;
}) {
  const [copied, setCopied] = useState(false);
  const shown = middle(value, max);
  return (
    <span className="identifier">
      {onOpen ? (
        <button
          type="button"
          className="identifier-text identifier-link"
          title={value}
          aria-label={`Open request ${value}`}
          onClick={(e) => {
            e.stopPropagation();
            onOpen(value);
          }}
        >
          {shown}
        </button>
      ) : request ? (
        <a
          className="identifier-text identifier-link"
          href={requestHref(value)}
          title={value}
          aria-label={`Open request ${value}`}
          onClick={(e) => e.stopPropagation()}
        >
          {shown}
        </a>
      ) : (
        <code className="identifier-text" title={value}>
          {shown}
        </code>
      )}
      {copy && (
        <button
          type="button"
          className="identifier-copy"
          aria-label={`Copy ${value}`}
          title="Copy"
          onClick={(e) => {
            e.stopPropagation();
            void navigator.clipboard?.writeText(value).then(() => {
              setCopied(true);
              window.setTimeout(() => setCopied(false), 1200);
            });
          }}
        >
          {copied ? (
            <Check size={12} aria-hidden="true" />
          ) : (
            <Copy size={12} aria-hidden="true" />
          )}
        </button>
      )}
    </span>
  );
}
