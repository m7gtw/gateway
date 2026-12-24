import { Help } from "./Help";
import type { ReactNode } from "react";
import { RefreshCw } from "lucide-react";

type Props = {
  title: string;
  description: string;
  action?: string;
  loading: boolean;
  onRefresh: () => void;
  children: ReactNode;
};

/** Shared presentation for read-only operational snapshots. */
export function InsightPanel({
  title,
  description,
  action,
  loading,
  onRefresh,
  children,
}: Props) {
  return (
    <section className="panel insight-panel" aria-label={title}>
      <header className="insight-heading">
        <h2 aria-label={title}>
          {title}
          <Help>{description}</Help>
        </h2>
        {action && (
          <button
            className="identity-button"
            disabled={loading}
            onClick={onRefresh}
          >
            <RefreshCw size={14} aria-hidden="true" />
            {loading ? "Loading…" : action}
          </button>
        )}
      </header>
      {children}
    </section>
  );
}
