import { createContext, useContext, type ReactNode } from "react";
import { Help } from "./Help";

// A page's title with its description one click away (web/AGENTS.md,
// "Explanations live behind an icon"). The icon sits beside the <h1>, not in
// it, so the heading's text and accessible name are the title alone.
// Sibling-page tabs (Logs: Requests, Delivery receipts, Admin audit) sit on
// the title row of the page that shows them, not above it.
export const PageTitleTabs = createContext<ReactNode>(null);

export function PageTitle({
  title,
  children,
}: {
  title: string;
  children?: ReactNode;
}) {
  const tabs = useContext(PageTitleTabs);
  const heading = (
    <div className="heading-with-help">
      <h1>{title}</h1>
      {children && <Help label={`About ${title}`}>{children}</Help>}
    </div>
  );
  if (!tabs) return heading;
  return (
    <div className="page-title-with-tabs">
      {heading}
      {tabs}
    </div>
  );
}
