import type { KeyboardEvent } from "react";

export type PlaygroundTab<T extends string> = { id: T; label: string };

export function PlaygroundTabs<T extends string>({
  id,
  label,
  tabs,
  value,
  onChange,
  panel,
  disabled = false,
}: {
  id: string;
  label: string;
  tabs: PlaygroundTab<T>[];
  value: T;
  onChange: (id: T) => void;
  panel: string;
  disabled?: boolean;
}) {
  function move(event: KeyboardEvent<HTMLButtonElement>, index: number) {
    const next =
      event.key === "ArrowRight"
        ? (index + 1) % tabs.length
        : event.key === "ArrowLeft"
          ? (index + tabs.length - 1) % tabs.length
          : event.key === "Home"
            ? 0
            : event.key === "End"
              ? tabs.length - 1
              : null;
    if (next === null || disabled) return;
    event.preventDefault();
    const tab = tabs[next].id;
    onChange(tab);
    document.getElementById(`${id}-${tab}`)?.focus();
  }

  return (
    <div
      className="page-tabs playground-tabs"
      role="tablist"
      aria-label={label}
    >
      {tabs.map((tab, index) => (
        <button
          key={tab.id}
          id={`${id}-${tab.id}`}
          type="button"
          role="tab"
          className={value === tab.id ? "active" : undefined}
          aria-selected={value === tab.id}
          aria-controls={panel}
          tabIndex={value === tab.id ? 0 : -1}
          disabled={disabled && value !== tab.id}
          onClick={() => onChange(tab.id)}
          onKeyDown={(event) => move(event, index)}
        >
          {tab.label}
        </button>
      ))}
    </div>
  );
}
