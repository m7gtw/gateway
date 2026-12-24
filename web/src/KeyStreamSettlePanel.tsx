import { Help } from "./Help";
import { KeySettingPanel, type KeySettingView } from "./KeySettingPanel";

// A key's settle-on-disconnect override (stream_settle_overrides):
// on, off or inherit. The key's value wins over the alias's, which wins
// over the global stream_settle_on_disconnect flag.
type Settle = "inherit" | "on" | "off";
type KeyStreamSettleView = KeySettingView & {
  stream_settle_on_disconnect: Settle;
  global: boolean;
};

export function KeyStreamSettlePanel(props: {
  keyID: string;
  title: string;
  csrf: string;
  canEdit: boolean;
  onClose: () => void;
}) {
  return (
    <KeySettingPanel<KeyStreamSettleView, Settle>
      {...props}
      setting="stream-settle"
      name="Settle on disconnect"
      read={(view) => view.stream_settle_on_disconnect}
      write={(value) => ({ stream_settle_on_disconnect: value })}
      status={(view) =>
        (view.enabled
          ? "Overrides are read."
          : "Off: the stored choice is inactive (stream_settle_overrides or stream_usage is off).") +
        ` Inherit: model alias, then global flag (${view.global ? "on" : "off"}).`
      }
      saved="Saved. It applies to the key's next stream."
    >
      {(value, set, disabled) => (
        <div className="field-with-help">
          <label>
            When the client disconnects from a measured stream
            <select
              value={value}
              disabled={disabled}
              onChange={(e) => set(e.target.value as Settle)}
            >
              <option value="inherit">Inherit (alias, then global)</option>
              <option value="on">On: read to the end and settle</option>
              <option value="off">Off: cut the provider at once</option>
            </select>
          </label>
          <Help>
            On reads the provider&apos;s answer to its end without writing to
            the client, so the reservation settles; the provider bills the whole
            answer. Off closes the provider connection at once and the
            reservation stays unknown.
          </Help>
        </div>
      )}
    </KeySettingPanel>
  );
}
