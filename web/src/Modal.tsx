import { useEffect, useId, useRef, type ReactNode } from "react";
import { X } from "lucide-react";
import "./ClientConnectDialog.css";

export function Modal({
  title,
  help,
  children,
  onClose,
  busy = false,
  wide = false,
  className,
  preventEscape = false,
}: {
  title: string;
  help?: ReactNode;
  children: ReactNode;
  onClose: () => void;
  busy?: boolean;
  wide?: boolean;
  className?: string;
  preventEscape?: boolean;
}) {
  const heading = useId();
  const dialog = useRef<HTMLDialogElement>(null);
  const closeButton = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    const node = dialog.current;
    const trigger = document.activeElement;
    node?.showModal();
    if (document.activeElement?.matches(".help-tip-button"))
      closeButton.current?.focus({ preventScroll: true });
    return () => {
      node?.close();
      if (trigger instanceof HTMLElement && trigger.isConnected) {
        trigger.focus({ preventScroll: true });
      }
    };
  }, []);

  return (
    <dialog
      ref={dialog}
      className={`client-connect-dialog${wide ? " console-dialog-wide" : ""}${className ? ` ${className}` : ""}`}
      aria-modal="true"
      aria-labelledby={heading}
      onCancel={(event) => {
        event.preventDefault();
        event.stopPropagation();
        if (!busy && !preventEscape) onClose();
      }}
      onKeyDown={(event) => {
        if (
          event.key !== "Tab" ||
          (event.target as Element).closest("dialog") !== event.currentTarget
        )
          return;
        const stops = Array.from(
          event.currentTarget.querySelectorAll<HTMLElement>(
            "button, a[href], input, select, textarea, summary, [tabindex]",
          ),
        ).filter(
          (node) =>
            node.tabIndex >= 0 &&
            !node.matches(":disabled") &&
            !node.closest("[inert]") &&
            !node.matches(
              "details:not([open]) > :not(summary), details:not([open]) > :not(summary) *",
            ) &&
            node.closest("dialog") === event.currentTarget &&
            node.getClientRects().length > 0 &&
            getComputedStyle(node).visibility === "visible",
        );
        const edge = event.shiftKey ? stops[0] : stops.at(-1);
        if (document.activeElement === edge) {
          event.preventDefault();
          (event.shiftKey ? stops.at(-1) : stops[0])?.focus();
        }
      }}
    >
      <header className="client-connect-head">
        <h2>
          <span id={heading}>{title}</span>
          {help}
        </h2>
        <button
          ref={closeButton}
          type="button"
          className="client-connect-close"
          aria-label="Close"
          disabled={busy}
          onClick={onClose}
        >
          <X size={16} aria-hidden="true" />
        </button>
      </header>
      {children}
    </dialog>
  );
}
