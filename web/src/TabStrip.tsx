import { useEffect, useRef, useState } from "react";
import { ChevronDown } from "lucide-react";
import "./dataDisplay.css";

export type StripTab<T extends string> = {
  id: T;
  label: string;
  // A count after the label; negative hides it.
  count?: number;
};

// TabStrip keeps a page's tabs on one line. On a phone the nine
// Evals tabs wrapped into three rows (~130 px) before any content; now they
// scroll sideways inside one row, the clipped edge fades, and a "More" menu
// lists the tabs that do not fit, so every tab stays one tap away.
export function TabStrip<T extends string>({
  label,
  tabs,
  value,
  onChange,
}: {
  label: string;
  tabs: StripTab<T>[];
  value: T;
  onChange: (id: T) => void;
}) {
  const strip = useRef<HTMLDivElement>(null);
  const [hidden, setHidden] = useState<T[]>([]);
  const [edges, setEdges] = useState({ start: false, end: false });
  const [menu, setMenu] = useState(false);
  useEffect(() => {
    const el = strip.current;
    if (!el) return;
    const measure = () => {
      const box = el.getBoundingClientRect();
      const out: T[] = [];
      el.querySelectorAll<HTMLElement>("[data-tab]").forEach((tab) => {
        const r = tab.getBoundingClientRect();
        if (r.left < box.left - 1 || r.right > box.right + 1)
          out.push(tab.dataset.tab as T);
      });
      setHidden((old) =>
        old.length === out.length && old.every((x, i) => x === out[i])
          ? old
          : out,
      );
      const room = el.scrollWidth - el.clientWidth;
      setEdges({ start: el.scrollLeft > 1, end: el.scrollLeft < room - 1 });
    };
    measure();
    el.addEventListener("scroll", measure, { passive: true });
    const observer =
      typeof ResizeObserver === "undefined"
        ? null
        : new ResizeObserver(measure);
    observer?.observe(el);
    return () => {
      el.removeEventListener("scroll", measure);
      observer?.disconnect();
    };
  }, [tabs.length]);
  // The chosen tab scrolls into the strip, also when chosen from the menu;
  // only the strip moves, never the page (the strip is offsetParent).
  useEffect(() => {
    const s = strip.current;
    const el = s?.querySelector<HTMLElement>(
      `[data-tab="${CSS.escape(value)}"]`,
    );
    if (!s || !el) return;
    if (el.offsetLeft < s.scrollLeft)
      s.scrollLeft = Math.max(0, el.offsetLeft - 8);
    else if (el.offsetLeft + el.offsetWidth > s.scrollLeft + s.clientWidth)
      s.scrollLeft = el.offsetLeft + el.offsetWidth - s.clientWidth + 8;
  }, [value]);
  const choose = (id: T) => {
    setMenu(false);
    onChange(id);
  };
  return (
    <div
      className={`tab-strip${edges.start && hidden.length ? " fade-start" : ""}${edges.end && hidden.length ? " fade-end" : ""}`}
      data-records-filter
    >
      <div
        ref={strip}
        className="tab-strip-scroll evals-tabs"
        role="tablist"
        aria-label={label}
      >
        {tabs.map((tab) => (
          <button
            key={tab.id}
            role="tab"
            data-tab={tab.id}
            aria-selected={value === tab.id}
            className={value === tab.id ? "active" : ""}
            onClick={() => choose(tab.id)}
          >
            {tab.label}{" "}
            {tab.count !== undefined && tab.count >= 0 && (
              <span>{tab.count}</span>
            )}
          </button>
        ))}
      </div>
      {hidden.length > 0 && (
        <div className="tab-strip-more">
          <button
            type="button"
            aria-haspopup="menu"
            aria-expanded={menu}
            onClick={() => setMenu((v) => !v)}
          >
            More <ChevronDown size={13} aria-hidden="true" />
          </button>
          {menu && (
            <div
              className="tab-strip-menu"
              role="menu"
              aria-label={`${label}: more`}
            >
              {tabs
                .filter((t) => hidden.includes(t.id))
                .map((t) => (
                  <button
                    key={t.id}
                    type="button"
                    role="menuitem"
                    data-tab={t.id}
                    className={value === t.id ? "active" : ""}
                    onClick={() => choose(t.id)}
                  >
                    {t.label}
                    {t.count !== undefined && t.count >= 0
                      ? ` (${t.count})`
                      : ""}
                  </button>
                ))}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
