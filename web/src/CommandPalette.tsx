import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { Search } from "lucide-react";
import "./commandPalette.css";

export type PaletteItem = {
  id: string;
  label: string;
  // The menu group for a page, or "Create" for an action.
  group: string;
  run: () => void;
};

// ⌘K / Ctrl+K: jump to any page the reader can open, or start a common
// create action, by typing. Arrow keys move, Enter runs, Esc closes.
export function CommandPalette({ items }: { items: PaletteItem[] }) {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [active, setActive] = useState(0);
  const input = useRef<HTMLInputElement>(null);
  const returnTo = useRef<HTMLElement | null>(null);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setOpen((was) => {
          if (!was) returnTo.current = document.activeElement as HTMLElement;
          return !was;
        });
      }
    };
    const onOpen = () => {
      returnTo.current = document.activeElement as HTMLElement;
      setOpen(true);
    };
    window.addEventListener("keydown", onKey);
    window.addEventListener("open-command-palette", onOpen);
    return () => {
      window.removeEventListener("keydown", onKey);
      window.removeEventListener("open-command-palette", onOpen);
    };
  }, []);
  useEffect(() => {
    if (open) {
      setQuery("");
      setActive(0);
      window.setTimeout(() => input.current?.focus(), 0);
    } else returnTo.current?.focus?.();
  }, [open]);

  const shown = useMemo(() => {
    const q = query.trim().toLowerCase();
    const words = q.split(/\s+/).filter(Boolean);
    return items
      .filter((item) => {
        const text = `${item.label} ${item.group}`.toLowerCase();
        return words.every((w) => text.includes(w));
      })
      .slice(0, 12);
  }, [items, query]);

  if (!open) return null;
  function run(item?: PaletteItem) {
    if (!item) return;
    setOpen(false);
    item.run();
  }
  // Rendered on <body>: the rail's backdrop filter would otherwise trap the
  // fixed overlay inside the sidebar.
  return createPortal(
    <div
      className="command-palette-backdrop"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) setOpen(false);
      }}
    >
      <div
        className="command-palette"
        role="dialog"
        aria-modal="true"
        aria-label="Go to a page or action"
      >
        <label className="command-palette-search">
          <Search size={15} aria-hidden="true" />
          <input
            ref={input}
            value={query}
            placeholder="Go to a page or create something…"
            aria-label="Search pages and actions"
            onChange={(e) => {
              setQuery(e.target.value);
              setActive(0);
            }}
            onKeyDown={(e) => {
              if (e.key === "Escape") setOpen(false);
              else if (e.key === "ArrowDown") {
                e.preventDefault();
                setActive((i) => Math.min(i + 1, shown.length - 1));
              } else if (e.key === "ArrowUp") {
                e.preventDefault();
                setActive((i) => Math.max(i - 1, 0));
              } else if (e.key === "Enter") {
                e.preventDefault();
                run(shown[active]);
              }
            }}
          />
          <kbd>Esc</kbd>
        </label>
        <ul className="command-palette-list" role="listbox">
          {shown.map((item, i) => (
            <li
              key={item.id}
              role="option"
              aria-selected={i === active}
              className={i === active ? "active" : undefined}
              onMouseEnter={() => setActive(i)}
              onMouseDown={(e) => {
                e.preventDefault();
                run(item);
              }}
            >
              <span>{item.label}</span>
              <small>{item.group}</small>
            </li>
          ))}
          {!shown.length && (
            <li className="command-palette-empty">Nothing matches.</li>
          )}
        </ul>
      </div>
    </div>,
    document.body,
  );
}

// The rail's search button: the same palette, for those who do not know ⌘K.
export function PaletteButton() {
  const mac = /Mac|iPhone|iPad/.test(navigator.platform);
  return (
    <button
      type="button"
      className="palette-button"
      onClick={() => window.dispatchEvent(new Event("open-command-palette"))}
    >
      <Search size={14} aria-hidden="true" />
      <span>Search</span>
      <kbd>{mac ? "⌘K" : "Ctrl K"}</kbd>
    </button>
  );
}
