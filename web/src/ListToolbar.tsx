import type { ReactNode } from "react";
import { Search, X } from "lucide-react";

export function ListToolbar({
  label,
  query,
  onQuery,
  count,
  total,
  onReset,
  children,
  onApply,
  maxLength,
  active,
}: {
  label: string;
  query: string;
  onQuery: (value: string) => void;
  count: number;
  total: number;
  onReset: () => void;
  children?: ReactNode;
  onApply?: () => void;
  maxLength?: number;
  // Whether any filter is set: the clear button is off when there is nothing to clear.
  active?: boolean;
}) {
  return (
    <div className="list-toolbar" role="search" aria-label={`${label} filters`}>
      <label className="list-search">
        <Search size={16} aria-hidden="true" />
        <input
          type="search"
          maxLength={maxLength}
          onKeyDown={(event) => {
            if (event.key === "Enter") onApply?.();
          }}
          aria-label={`Search ${label}`}
          placeholder={`Search ${label.toLowerCase()}…`}
          value={query}
          onChange={(e) => onQuery(e.target.value)}
        />
      </label>
      {children}
      {onApply && (
        <button
          className="identity-button primary"
          type="button"
          onClick={onApply}
        >
          Apply filters
        </button>
      )}
      <span className="list-count" role="status">
        {count} of {total}
      </span>
      <button
        className="identity-button"
        type="button"
        title={active === false ? "No filter to clear" : "Clear filters"}
        disabled={active === false}
        onClick={onReset}
      >
        <X size={13} /> Clear filters
      </button>
    </div>
  );
}
