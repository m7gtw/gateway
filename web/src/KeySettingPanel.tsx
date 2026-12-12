import { useEffect, useState, type ReactNode } from "react";
import { api } from "./api";

// One versioned setting of a key, read and saved at
// /keys/{id}/{setting}: the panel the key list opens for it. The view
// carries the setting's own version, which the save sends back; a YAML key
// is read here and changed in the YAML.
export type KeySettingView = {
  id: string;
  source: "yaml" | "console";
  version: number;
  enabled: boolean;
};

export function KeySettingPanel<V extends KeySettingView, T>({
  keyID,
  setting,
  name,
  title,
  csrf,
  canEdit,
  onClose,
  read,
  write,
  flag,
  status = (view) =>
    view.enabled
      ? "The setting is read."
      : `${flag} is off; the stored choice is inactive.`,
  saved = "Saved. It applies to the key's next request.",
  children,
}: {
  keyID: string;
  // The last path segment of the setting's endpoint.
  setting: string;
  // What the panel is called, before the key's name.
  name: string;
  title: string;
  csrf: string;
  canEdit: boolean;
  onClose: () => void;
  // The editable value of a view, and the fields a save sends for it.
  read: (view: V) => T;
  write: (value: T) => Record<string, unknown>;
  // The flag the setting is read under, for the default status line.
  flag?: string;
  status?: (view: V) => string;
  saved?: string;
  children: (value: T, set: (value: T) => void, disabled: boolean) => ReactNode;
}) {
  const path = `/keys/${encodeURIComponent(keyID)}/${setting}`;
  const [view, setView] = useState<V | null>(null);
  const [value, setValue] = useState<T | null>(null);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  function load(v: V) {
    setView(v);
    setValue(read(v));
  }
  useEffect(() => {
    let live = true;
    api<V>(path)
      .then((v) => live && load(v))
      .catch((e) => live && setMessage((e as Error).message));
    return () => {
      live = false;
    };
  }, [path]);
  const editable = canEdit && view?.source === "console";
  async function save() {
    if (!view || value === null) return;
    setBusy(true);
    setMessage("");
    try {
      load(
        await api<V>(
          path,
          {
            method: "PUT",
            body: JSON.stringify({ version: view.version, ...write(value) }),
          },
          csrf,
        ),
      );
      setMessage(saved);
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <section
      className="panel request-ceiling-panel"
      aria-label={`${name} of ${title}`}
    >
      <header className="panel-title">
        <h3>
          {name} · {title}
        </h3>
        <button className="identity-link" onClick={onClose}>
          Close
        </button>
      </header>
      {view && value !== null && (
        <>
          <p role="status">
            {status(view)}
            {view.source === "yaml" && " Declared in the gateway YAML."}
          </p>
          <div className="identity-form">
            {children(value, setValue, !editable || busy)}
            {editable && (
              <div className="identity-form-foot">
                <button
                  className="identity-button primary"
                  disabled={busy || value === read(view)}
                  onClick={() => void save()}
                >
                  Save
                </button>
              </div>
            )}
          </div>
        </>
      )}
      {message && <p role="alert">{message}</p>}
    </section>
  );
}
