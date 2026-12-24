import type { Model } from "./api";
import { Help } from "./Help";

// Alias-level settle-on-disconnect override. Shown while the
// overrides are read, or when a stored value would otherwise be invisible.
// A key's own value wins over this one; inherit follows the global flag.
export function ModelStreamSettleField({
  model,
  enabled,
  global,
  onChange,
}: {
  model: Model;
  enabled: boolean;
  global: boolean;
  onChange: (model: Model) => void;
}) {
  if (!enabled && !model.stream_settle_on_disconnect) return null;
  return (
    <fieldset className="target-routing" aria-label="Settle on disconnect">
      <legend>
        Settle on disconnect
        <Help>
          When the client of a measured stream disconnects, on reads the
          provider&apos;s answer to its end without writing to the client, so
          the reservation settles; the provider bills the whole answer. Off
          closes the provider connection at once. A key&apos;s own setting wins
          over this one.
        </Help>
      </legend>
      <small>
        {enabled
          ? `Overrides enabled; inherit follows the global flag (${global ? "on" : "off"})`
          : "stream_settle_overrides is off; the stored choice is inactive"}
      </small>
      <label>
        When the client disconnects
        <select
          value={model.stream_settle_on_disconnect || "inherit"}
          onChange={(e) => {
            const next = { ...model };
            if (e.target.value === "on" || e.target.value === "off")
              next.stream_settle_on_disconnect = e.target.value;
            else delete next.stream_settle_on_disconnect;
            onChange(next);
          }}
        >
          <option value="inherit">Inherit the global flag</option>
          <option value="on">On: read to the end and settle</option>
          <option value="off">Off: cut the provider at once</option>
        </select>
      </label>
    </fieldset>
  );
}
