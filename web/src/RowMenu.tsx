import {
  Children,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";

// One "Manage" menu per table row: the row's non-destructive actions
// fold into it, and only the destructive action stays beside it. The actions
// keep their own buttons and names; choosing one closes the menu and returns
// focus to "Manage". With no action to offer, nothing is drawn.
//
// The items are drawn in a layer on the page, placed under the button: a
// list clips its overflow, and a panel's backdrop filter would otherwise
// become the containing block and cut the last rows' menus off.
export function RowMenu({
  label,
  buttonText = "Manage",
  children,
}: {
  // Names the row, e.g. "Manage Production assistant".
  label: string;
  buttonText?: string;
  children: ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const toggle = useRef<HTMLButtonElement>(null);
  const items = useRef<HTMLDivElement>(null);
  const id = useId();
  function close(refocus: boolean) {
    setOpen(false);
    if (refocus) toggle.current?.focus();
  }
  // Under the button, right edges aligned; above it when there is no room
  // below, and always inside the window. Set through the CSSOM, which the
  // console's content security policy allows.
  function place() {
    const menu = items.current;
    const button = toggle.current;
    if (!menu || !button) return;
    const anchor = button.getBoundingClientRect();
    const size = menu.getBoundingClientRect();
    const gap = 4;
    const edge = 8;
    const below = anchor.bottom + gap;
    // Inside the window even when the button itself is not (the page was
    // scrolled or laid out again under an open menu): every action stays
    // within reach.
    const top = Math.min(
      below + size.height <= window.innerHeight - edge
        ? below
        : Math.max(edge, anchor.top - gap - size.height),
      Math.max(edge, window.innerHeight - edge - size.height),
    );
    const left = Math.min(
      Math.max(edge, anchor.right - size.width),
      window.innerWidth - edge - size.width,
    );
    menu.style.top = `${top}px`;
    menu.style.left = `${Math.max(edge, left)}px`;
  }
  useLayoutEffect(() => {
    if (!open) return;
    place();
    items.current
      ?.querySelector<HTMLElement>("button:not(:disabled)")
      ?.focus({ preventScroll: true });
  }, [open]);
  useEffect(() => {
    if (!open) return;
    const outside = (event: PointerEvent) => {
      const target = event.target as Node;
      if (toggle.current?.contains(target) || items.current?.contains(target))
        return;
      setOpen(false);
    };
    // The layer follows its button when the page scrolls or resizes, and
    // when the page lays itself out again afterwards: a window that
    // crosses to the phone layout moves the button after the resize event,
    // and the menu used to stay where the button had been, at times below
    // the window.
    document.addEventListener("pointerdown", outside);
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, true);
    const reflow = new ResizeObserver(place);
    reflow.observe(document.body);
    return () => {
      document.removeEventListener("pointerdown", outside);
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
      reflow.disconnect();
    };
  }, [open]);
  if (Children.toArray(children).length === 0) return null;
  return (
    <span className="row-menu">
      <button
        ref={toggle}
        type="button"
        className="identity-link row-menu-toggle"
        aria-label={label}
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        onClick={() => setOpen((value) => !value)}
        onKeyDown={(event) => {
          if (event.key !== "Escape" || !open) return;
          // Only this menu closes, not a drawer the row may sit in.
          event.stopPropagation();
          close(true);
        }}
      >
        {buttonText}
      </button>
      {open &&
        createPortal(
          <div
            ref={items}
            id={id}
            className="row-menu-items"
            role="group"
            aria-label={label}
            onClick={(event) => {
              // An action was chosen. Its button leaves with the menu, so
              // focus goes back to "Manage" instead of being lost.
              if ((event.target as HTMLElement).closest("button")) close(true);
            }}
            onKeyDown={(event) => {
              if (event.key === "Escape") {
                event.stopPropagation();
                close(true);
              } else if (event.key === "Tab") {
                // The layer is outside the row's tab order: Tab leaves the
                // menu and continues from "Manage".
                event.preventDefault();
                close(true);
              } else if (event.key === "ArrowDown" || event.key === "ArrowUp") {
                event.preventDefault();
                const all = [
                  ...event.currentTarget.querySelectorAll<HTMLElement>(
                    "button:not(:disabled)",
                  ),
                ];
                const at = all.indexOf(document.activeElement as HTMLElement);
                const step = event.key === "ArrowDown" ? 1 : -1;
                all[(at + step + all.length) % all.length]?.focus();
              }
            }}
          >
            {children}
          </div>,
          toggle.current?.closest("dialog[open]") ?? document.body,
        )}
    </span>
  );
}
