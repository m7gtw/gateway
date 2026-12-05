import { useId, useRef } from "react";
import {
  networkBootSettings,
  readNetworkBootSettings,
} from "./networkSettings";
import "./BootSettingsTable.css";
import "./NetworkSettingsDetails.css";

export function NetworkSettingsDetails({
  settings,
  catalog,
}: {
  settings: unknown;
  catalog?: unknown;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const closeButton = useRef<HTMLButtonElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const id = useId();
  const rows = readNetworkBootSettings(settings, catalog);
  return (
    <>
      <button
        type="button"
        className="network-settings-trigger"
        onClick={() => dialog.current?.showModal()}
      >
        Inspect startup settings
      </button>
      <dialog
        ref={dialog}
        className="network-settings-dialog"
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
          const controls = [closeButton.current, content.current].filter(
            (element): element is HTMLButtonElement | HTMLDivElement =>
              element !== null &&
              element.isConnected &&
              element.tabIndex >= 0 &&
              !(element instanceof HTMLButtonElement && element.disabled),
          );
          if (!controls.length) return;
          const first = controls[0],
            last = controls[controls.length - 1];
          if (
            controls.length === 1 ||
            (event.shiftKey
              ? document.activeElement === first
              : document.activeElement === last)
          ) {
            event.preventDefault();
            (event.shiftKey ? last : first).focus();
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
        <div className="network-settings-dialog-head">
          <h2 id={id + "-title"}>Network startup settings</h2>
          <button
            ref={closeButton}
            className="secondary"
            type="button"
            onClick={() => dialog.current?.close()}
            autoFocus
          >
            Close
          </button>
        </div>
        <p id={id + "-help"}>
          Startup snapshot. Model deadlines and stream clocks can differ.
          Changes require a rollout.
        </p>
        <div
          ref={content}
          className="network-settings-content"
          tabIndex={0}
          aria-label="Network settings rows"
        >
          {[true, false].map((policy) => (
            <section
              key={String(policy)}
              aria-label={
                policy ? "Global network policy" : "Transport startup options"
              }
            >
              <h3>
                {policy ? "Global network policy" : "Transport startup options"}
              </h3>
              <table className="boot-settings-table">
                <caption className="boot-settings-caption">
                  {policy
                    ? "Global network policy"
                    : "Transport startup options"}
                </caption>
                <thead>
                  <tr>
                    <th scope="col">Parameter</th>
                    <th scope="col">Startup value</th>
                    <th scope="col">Default</th>
                    <th scope="col">Source</th>
                  </tr>
                </thead>
                <tbody>
                  {networkBootSettings.map((spec, index) => {
                    if (spec.policy !== policy) return null;
                    const row = rows?.[index];
                    return (
                      <tr key={spec.key}>
                        <th scope="row">
                          {spec.label}
                          <code>{spec.key}</code>
                          <small className="muted">
                            {spec.kind === "boolean"
                              ? "Boolean: false or true"
                              : `Applied range: ${spec.minimum}–${spec.maximum}`}
                            {spec.kind === "integer"
                              ? " · YAML 0 uses the default"
                              : ""}
                          </small>
                        </th>
                        <td>
                          <span className="boot-settings-mobile-label">
                            Startup value
                          </span>
                          {row?.value ?? "Unavailable"}
                        </td>
                        <td>
                          <span className="boot-settings-mobile-label">
                            Default
                          </span>
                          {String(spec.default)}
                        </td>
                        <td>
                          <span className="boot-settings-mobile-label">
                            Source
                          </span>
                          {row?.source === "yaml"
                            ? "YAML"
                            : row?.source === "default"
                              ? "Default"
                              : "Unavailable"}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </section>
          ))}
        </div>
        <p className="network-settings-scope">
          IPv4 controls the gateway TCP first hop, including a proxy; it does
          not describe the proxy’s downstream connection. These are not health
          or live-socket observations.
        </p>
      </dialog>
    </>
  );
}
