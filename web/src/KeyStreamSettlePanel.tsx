import { useEffect, useState } from "react";
import { api } from "./api";

// A key's settle-on-disconnect override (stream_settle_overrides):
// on, off or inherit. The key's value wins over the alias's, which wins
// over the global stream_settle_on_disconnect flag. A YAML key is read here
// and changed in the YAML.
export type KeyStreamSettleView = {
  id: string;
  source: "yaml" | "console";
  stream_settle_on_disconnect: "inherit" | "on" | "off";
  version: number;
  enabled: boolean;
  global: boolean;
};

export function KeyStreamSettlePanel({
  keyID,
  title,
  csrf,
  canEdit,
  onClose,
}: {
  keyID: string;
  title: string;
  csrf: string;
  canEdit: boolean;
  onClose: () => void;
}) {
  const path = `/keys/${encodeURIComponent(keyID)}/stream-settle`;
  const [view, setView] = useState<KeyStreamSettleView | null>(null);
  const [value, setValue] =
    useState<KeyStreamSettleView["stream_settle_on_disconnect"]>("inherit");
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  function load(v: KeyStreamSettleView) {
    setView(v);
    setValue(v.stream_settle_on_disconnect);
  }
  useEffect(() => {
    let live = true;
    api<KeyStreamSettleView>(path)
      .then((v) => live && load(v))
      .catch((e) => live && setMessage((e as Error).message));
    return () => {
      live = false;
    };
  }, [path]);
  const editable = canEdit && view?.source === "console";
  async function save() {
    if (!view) return;
    setBusy(true);
    setMessage("");
    try {
      load(
        await api<KeyStreamSettleView>(
          path,
          {
            method: "PUT",
            body: JSON.stringify({
              version: view.version,
              stream_settle_on_disconnect: value,
            }),
          },
          csrf,
        ),
      );
      setMessage("Saved. It applies to the key's next stream.");
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <section
      className="panel request-ceiling-panel"
      aria-label={`Settle on disconnect of ${title}`}
    >
      <header className="panel-title">
        <h3>Settle on disconnect · {title}</h3>
        <button className="identity-link" onClick={onClose}>
          Close
        </button>
      </header>
      {view && (
        <>
          <p role="status">
            {view.enabled
              ? "Overrides are read."
              : "stream_settle_overrides or stream_usage is off; the stored choice is inactive."}{" "}
            Inherit follows the model alias, then the global flag (
            {view.global ? "on" : "off"}).
            {view.source === "yaml" && " Declared in the gateway YAML."}
          </p>
          <div className="identity-form">
            <label>
              When the client disconnects from a measured stream
              <select
                value={value}
                disabled={!editable || busy}
                onChange={(e) =>
                  setValue(
                    e.target
                      .value as KeyStreamSettleView["stream_settle_on_disconnect"],
                  )
                }
              >
                <option value="inherit">Inherit (alias, then global)</option>
                <option value="on">On: read to the end and settle</option>
                <option value="off">Off: cut the provider at once</option>
              </select>
            </label>
            <small>
              On reads the provider&apos;s answer to its end without writing to
              the client, so the reservation settles; the provider bills the
              whole answer. Off closes the provider connection at once and the
              reservation stays unknown.
            </small>
            {editable && (
              <div className="identity-form-foot">
                <button
                  className="identity-button primary"
                  disabled={busy || value === view.stream_settle_on_disconnect}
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
