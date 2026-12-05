import { createContext, useContext, type ReactNode } from "react";
import { docsHref } from "./docsSite.ts";

// The Evals screens' empty states say what the object is and
// link its section of the reader guide, when the gateway has a docs site.
export const EvalsDocs = createContext<string | undefined>(undefined);

export function EvalsEmpty({
  title,
  children,
  anchor,
  page = "evals",
  compact = false,
}: {
  title: string;
  children: ReactNode;
  // The section of the guide ("#concepts"; the mark may be left out, for an
  // id the design-token check would read as a color) and its page, a file
  // of docs/ that the site publishes under features/ (evals, human-review).
  anchor: string;
  page?: string;
  compact?: boolean;
}) {
  const root = useContext(EvalsDocs);
  const section = anchor.startsWith("#") ? anchor : `#${anchor}`;
  const href = docsHref(root, `features/${page}/${section}`);
  return (
    <div
      className={`evals-empty${compact ? " compact" : ""}`}
      role="note"
      aria-label={title}
    >
      <p className="evals-empty-title">{title}</p>
      <p>
        {children}
        {href && (
          <>
            {" "}
            <a href={href} target="_blank" rel="noreferrer">
              Read the guide
            </a>
          </>
        )}
      </p>
    </div>
  );
}
