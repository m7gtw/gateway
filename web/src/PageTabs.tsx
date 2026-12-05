import type { Page } from "./api";

export type PageTab = { id: Page; label: string };

// Sibling pages (logs, receipts, audit) become tabs of a single menu item.
// Each tab is still a Page: the URL hash and internal links point at it
// directly.
export function PageTabs({
  label,
  tabs,
  page,
  onSelect,
}: {
  label: string;
  tabs: PageTab[];
  page: Page;
  onSelect: (page: Page) => void;
}) {
  if (tabs.length < 2) return null;
  return (
    <div className="page-tabs" role="tablist" aria-label={label}>
      {tabs.map((tab) => (
        <button
          key={tab.id}
          role="tab"
          aria-selected={page === tab.id}
          className={page === tab.id ? "active" : ""}
          onClick={() => onSelect(tab.id)}
        >
          {tab.label}
        </button>
      ))}
    </div>
  );
}
