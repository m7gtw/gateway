import "./keyPolicy.css";
import type { KeyExpiryDraft } from "./keyExpiry";
export function KeyExpiryFields({
  value,
  onChange,
  disabled = false,
  prefix = "Credential",
  anchor = "issuance",
  extendedAvailable = true,
}: {
  value: KeyExpiryDraft;
  onChange: (value: KeyExpiryDraft) => void;
  disabled?: boolean;
  prefix?: string;
  anchor?: "issuance" | "activation";
  extendedAvailable?: boolean;
}) {
  return (
    <fieldset className="key-expiry-fields" disabled={disabled}>
      <legend>{prefix} expiration</legend>
      <label>
        Expiration
        <select
          aria-label={`${prefix} expiration`}
          value={value.mode}
          onChange={(event) =>
            onChange({
              ...value,
              mode: event.target.value as KeyExpiryDraft["mode"],
            })
          }
        >
          <option value="never">Never</option>
          <option value="duration" disabled={!extendedAvailable}>
            After a duration
          </option>
          <option value="date" disabled={!extendedAvailable}>
            At an absolute date
          </option>
        </select>
      </label>
      {value.mode === "duration" && (
        <label>
          Duration
          <input
            aria-label={`${prefix} duration`}
            value={value.duration}
            onChange={(event) =>
              onChange({ ...value, duration: event.target.value })
            }
            placeholder="30d"
            autoComplete="off"
          />
          <small>
            Positive integer followed by s, m, h, d or w. Starts at{" "}
            {anchor === "activation" ? "actual activation" : "issuance"} using
            the database clock.
          </small>
        </label>
      )}
      {value.mode === "date" && (
        <label>
          Expiration date (UTC or explicit offset)
          <input
            aria-label={`${prefix} expiration date`}
            value={value.date}
            onChange={(event) =>
              onChange({ ...value, date: event.target.value })
            }
            placeholder="2030-01-01T00:00:00Z"
            autoComplete="off"
          />
          <small>
            RFC3339 with Z or an explicit timezone offset. Fractional seconds
            are preserved.
          </small>
        </label>
      )}
      {!extendedAvailable && (
        <p>
          Prospective policy metadata is unavailable. Never remains available;
          reload the console before using extended controls.
        </p>
      )}
      <p>
        Never keeps this credential without an expiry. Rotation does not require
        an expiration date.
      </p>
    </fieldset>
  );
}
