import type { KeyboardEvent } from "react";

// tabKeys gives a tablist its arrow keys: left and right (Home and End)
// move to the neighbouring tab and choose it, as a tablist is expected to.
export function tabKeys(e: KeyboardEvent<HTMLElement>) {
  const step =
    e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : undefined;
  if (step === undefined && e.key !== "Home" && e.key !== "End") return;
  const tabs = [
    ...e.currentTarget.querySelectorAll<HTMLElement>('[role="tab"]'),
  ].filter((t) => t.offsetParent !== null);
  const at = tabs.indexOf(document.activeElement as HTMLElement);
  if (at < 0 || !tabs.length) return;
  e.preventDefault();
  e.stopPropagation();
  const next =
    e.key === "Home"
      ? 0
      : e.key === "End"
        ? tabs.length - 1
        : (at + (step ?? 0) + tabs.length) % tabs.length;
  tabs[next].focus();
  tabs[next].click();
}
