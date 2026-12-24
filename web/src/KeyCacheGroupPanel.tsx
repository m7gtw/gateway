import { Help } from "./Help";
import { KeySettingPanel, type KeySettingView } from "./KeySettingPanel";

// A key's cache group (cache_groups): every chat request of the key stores
// and replays its answers in that group alone, inside the key's team. Empty
// leaves the choice to the request. The server checks the name.
type KeyCacheGroupView = KeySettingView & { cache_group: string };

export function KeyCacheGroupPanel(props: {
  keyID: string;
  title: string;
  csrf: string;
  canEdit: boolean;
  onClose: () => void;
}) {
  return (
    <KeySettingPanel<KeyCacheGroupView, string>
      {...props}
      setting="cache-group"
      name="Cache group"
      read={(view) => view.cache_group}
      write={(value) => ({ cache_group: value })}
      flag="cache_groups"
    >
      {(value, set, disabled) => (
        <div className="field-with-help">
          <label>
            Group of this key&apos;s cached answers
            <input
              name="cache_group"
              maxLength={100}
              value={value}
              disabled={disabled}
              onChange={(e) => set(e.target.value.trim())}
            />
          </label>
          <Help>
            The key&apos;s chat answers are cached and replayed in this group
            only. Letters, digits, . _ / -; empty: the request chooses.
          </Help>
        </div>
      )}
    </KeySettingPanel>
  );
}
