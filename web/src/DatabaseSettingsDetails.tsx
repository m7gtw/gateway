import { useId, useRef } from "react";
import {
  databaseBootSettings,
  databaseSessionDefaults,
  readDatabaseBootSettings,
} from "./databaseSettings";
import "./BootSettingsTable.css";
import "./DatabaseSettingsDetails.css";

export function DatabaseSettingsDetails({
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
  const rows = readDatabaseBootSettings(settings, catalog);
  return (
    <>
      <button
        type="button"
        className="database-settings-trigger"
        aria-label="Inspect database startup settings"
        onClick={() => dialog.current?.showModal()}
      >
        Inspect startup settings
      </button>
      <dialog
        ref={dialog}
        className="database-settings-dialog"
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
        <div className="database-settings-dialog-head">
          <h2 id={id + "-title"}>Database startup settings</h2>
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
          Captured boot policy and selected client startup parameters. Changes
          require a rollout.
        </p>
        <div
          ref={content}
          className="database-settings-content"
          tabIndex={0}
          aria-label="Database settings rows"
        >
          <section aria-label="Configured database policy">
            <h3>Configured startup policy</h3>
            <table className="boot-settings-table">
              <caption className="boot-settings-caption">
                Configured database policy
              </caption>
              <thead>
                <tr>
                  <th scope="col">Parameter</th>
                  <th scope="col">Policy value</th>
                  <th scope="col">Default</th>
                  <th scope="col">Source</th>
                </tr>
              </thead>
              <tbody>
                {databaseBootSettings.map((spec, index) => {
                  const row = rows?.configured[index];
                  return (
                    <tr key={spec.key}>
                      <th scope="row">
                        {spec.label}
                        <code>{spec.key}</code>
                      </th>
                      <td>
                        <span className="boot-settings-mobile-label">
                          Policy value
                        </span>
                        {row?.value ?? "Unavailable"}
                      </td>
                      <td>
                        <span className="boot-settings-mobile-label">
                          Default
                        </span>
                        {spec.default}
                      </td>
                      <td>
                        <span className="boot-settings-mobile-label">
                          Source
                        </span>
                        {row?.source === "yaml"
                          ? "YAML"
                          : row?.source === "default"
                            ? "Default"
                            : row?.source === "environment"
                              ? "Environment"
                              : "Unavailable"}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </section>
          <section aria-label="Selected client startup parameters">
            <h3>Selected client startup parameters</h3>
            <table className="boot-settings-table">
              <caption className="boot-settings-caption">
                Selected client startup parameters
              </caption>
              <thead>
                <tr>
                  <th scope="col">Parameter</th>
                  <th scope="col">Selected value</th>
                  <th scope="col">Source</th>
                </tr>
              </thead>
              <tbody>
                {databaseSessionDefaults.map((spec) => {
                  const row = rows?.session_defaults[spec.key];
                  return (
                    <tr key={spec.key}>
                      <th scope="row">
                        {spec.label}
                        <code>{spec.key}</code>
                      </th>
                      <td>
                        <span className="boot-settings-mobile-label">
                          Selected value
                        </span>
                        {row?.value ?? "Unavailable"}
                      </td>
                      <td>
                        <span className="boot-settings-mobile-label">
                          Source
                        </span>
                        {row?.source === "policy"
                          ? "Typed policy"
                          : row?.source === "connection"
                            ? "Connection setting"
                            : "Unavailable"}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </section>
        </div>
        <p className="database-settings-scope">
          Connection settings can override the typed session fallbacks. Selected
          startup parameters are not current session values. TLS mode is policy,
          not negotiated TLS; this is not a health result. With migrations at
          startup off, this process only verified the schema.
        </p>
      </dialog>
    </>
  );
}
