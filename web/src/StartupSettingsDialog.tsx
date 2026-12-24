import { useId, useRef, type ReactNode } from "react";
import { Help } from "./Help";
import "./BootSettingsTable.css";
import "./DatabaseSettingsDetails.css";

export function StartupSettingsDialog({
  classPrefix,
  triggerLabel,
  title,
  rowsLabel,
  help,
  additionalHelp,
  children,
  footer,
}: {
  classPrefix: "database-settings" | "network-settings";
  triggerLabel?: string;
  title: string;
  rowsLabel: string;
  help: string;
  additionalHelp?: string;
  children: ReactNode;
  footer?: ReactNode;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const closeButton = useRef<HTMLButtonElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const id = useId();
  return (
    <>
      <button
        type="button"
        className={classPrefix + "-trigger"}
        aria-label={triggerLabel}
        onClick={() => {
          dialog.current?.showModal();
          closeButton.current?.focus({ preventScroll: true });
        }}
      >
        Inspect startup settings
      </button>
      <dialog
        ref={dialog}
        className={classPrefix + "-dialog"}
        aria-labelledby={id + "-title"}
        aria-describedby={id + "-help"}
        onKeyDown={(event) => {
          if (
            event.key !== "Tab" ||
            event.altKey ||
            event.ctrlKey ||
            event.metaKey
          )
            return;
          const first =
            event.currentTarget.querySelector<HTMLButtonElement>(
              ".help-tip-button",
            ) ?? closeButton.current;
          const last = content.current;
          if (
            event.shiftKey
              ? document.activeElement === first
              : document.activeElement === last
          ) {
            event.preventDefault();
            (event.shiftKey ? last : first)?.focus();
          }
        }}
        onClick={(event) => {
          if (event.target === event.currentTarget) {
            const r = event.currentTarget.getBoundingClientRect();
            if (
              event.clientX < r.left ||
              event.clientX > r.right ||
              event.clientY < r.top ||
              event.clientY > r.bottom
            )
              dialog.current?.close();
          }
        }}
      >
        <div className={classPrefix + "-dialog-head"}>
          <div className="heading-with-help">
            <h2 id={id + "-title"}>{title}</h2>
            <Help>
              <span id={id + "-help"} className="help-paragraph">
                {help}
              </span>
              {additionalHelp && (
                <span className="help-paragraph">{additionalHelp}</span>
              )}
            </Help>
          </div>
          <button
            ref={closeButton}
            className="secondary"
            type="button"
            onClick={() => dialog.current?.close()}
          >
            Close
          </button>
        </div>

        <div
          ref={content}
          className={classPrefix + "-content"}
          tabIndex={0}
          aria-label={rowsLabel}
        >
          {children}
        </div>
        {footer}
      </dialog>
    </>
  );
}
