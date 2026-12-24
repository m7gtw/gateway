import { createPortal } from "react-dom";
import { Help } from "./Help";
import { createContext, useContext, type ReactNode } from "react";
import { docsHref } from "./docsSite.ts";

// The Evals screens' empty states say what the object is and
// link its section of the reader guide, when the gateway has a docs site.
export const EvalsDocs = createContext<string | undefined>(undefined);
export const EvalsHeader = createContext<HTMLElement | null>(null);

// A tab owns its action and places it next to the page title.
export function EvalsAction({ children }: { children: ReactNode }) {
  const header = useContext(EvalsHeader);
  return header ? createPortal(children, header) : children;
}

export function EvalsEmpty({
  title,
  children,
  anchor,
  page = "evals",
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
    <div className="evals-empty compact" role="note" aria-label={title}>
      <strong>{title}</strong>{" "}
      <Help label={`About ${title.toLowerCase()}`}>
        {children}
        {href && (
          <>
            {" "}
            <a href={href} target="_blank" rel="noreferrer">
              Read the guide
            </a>
          </>
        )}
      </Help>
    </div>
  );
}
