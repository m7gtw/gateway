import { useId, useState, type ReactNode } from "react";
import { ChevronDown, SlidersHorizontal } from "lucide-react";

// The filter blocks took up half the screen before the results. Now they are
// collapsed into a drawer: the button shows how many are active and the
// period, and a click opens the full form. Whoever leaves the panel open
// finds it open on the next visit.
export function FilterPanel({
  label,
  active,
  summary,
  className = "",
  onSubmit,
  children,
}: {
  label: string;
  active: number;
  summary?: ReactNode;
  className?: string;
  onSubmit: () => void;
  children: ReactNode;
}) {
  const storageKey = "filters-open:" + label;
  const [open, setOpen] = useState(() => {
    try {
      return window.localStorage.getItem(storageKey) === "1";
    } catch {
      return false;
    }
  });
  function toggle() {
    const next = !open;
    setOpen(next);
    try {
      if (next) window.localStorage.setItem(storageKey, "1");
      else window.localStorage.removeItem(storageKey);
    } catch {
      // Without storage, the panel comes back collapsed on reload.
    }
  }
  const body = useId();
  return (
    <form
      className={"panel filter-panel " + className + (open ? " open" : "")}
      aria-label={label}
      onSubmit={(event) => {
        event.preventDefault();
        onSubmit();
        // On a phone the open form is ~1,300 px of fields above the
        // results; after Apply it folds into its summary so the first
        // result is on screen. The remembered choice is kept.
        if (window.matchMedia?.("(max-width: 767px)").matches) setOpen(false);
      }}
    >
      <button
        type="button"
        className="filter-toggle"
        aria-label={open ? "Hide filters" : "Show filters"}
        aria-expanded={open}
        aria-controls={body}
        onClick={toggle}
      >
        <SlidersHorizontal size={15} aria-hidden="true" />
        <strong>Filters</strong>
        {active > 0 && <span className="filter-count">{active}</span>}
        {summary && <span className="filter-summary">{summary}</span>}
        <ChevronDown size={15} aria-hidden="true" className="filter-chevron" />
      </button>
      <div id={body} className="filter-body" hidden={!open}>
        {children}
      </div>
    </form>
  );
}
