import { KeySettingPanel, type KeySettingView } from "./KeySettingPanel";

// A key's cache-only setting (cache_only_requests): every inference
// request of the key is answered from the chat answer cache or refused with
// 504, never sent to a provider.
type KeyCacheOnlyView = KeySettingView & { cache_only: boolean };

export function KeyCacheOnlyPanel(props: {
  keyID: string;
  title: string;
  csrf: string;
  canEdit: boolean;
  onClose: () => void;
}) {
  return (
    <KeySettingPanel<KeyCacheOnlyView, boolean>
      {...props}
      setting="cache-only"
      name="Cache-only"
      read={(view) => view.cache_only}
      write={(value) => ({ cache_only: value })}
      status={(view) =>
        view.enabled
          ? "The setting is read."
          : "cache_only_requests is off; the stored choice is inactive."
      }
      saved="Saved. It applies to the key's next request."
    >
      {(value, set, disabled) => (
        <>
          <label>
            Where this key&apos;s answers come from
            <select
              value={value ? "on" : "off"}
              disabled={disabled}
              onChange={(e) => set(e.target.value === "on")}
            >
              <option value="off">Off: providers, as for any key</option>
              <option value="on">On: the chat answer cache only</option>
            </select>
          </label>
          <small>
            On answers every request of the key from the chat answer cache or
            refuses it with 504 cache_miss_only_if_cached; no provider is called
            and the client cannot opt out. Record the answers with another key
            of the same team, on an alias whose cache policy has scope team.
          </small>
        </>
      )}
    </KeySettingPanel>
  );
}
