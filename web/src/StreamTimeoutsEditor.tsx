import { Modal } from "./Modal";
import { configParameterCatalog } from "./parameterCatalog.ts";
import { matchingParameterCatalog } from "./parameterCatalog.ts";
import { managedRange, validManagedDuration } from "./managedPolicy.ts";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config, type StreamTimeouts } from "./api";
import { InsightPanel } from "./InsightPanel";
import { readStreamSettings, type StreamSettings } from "./resilienceSettings";
import "./resiliencePolicy.css";

type Clock = keyof StreamTimeouts;
type Settings = StreamSettings;
const clocks: [Clock, string, string][] = [
  [
    "first_byte",
    "First byte",
    managedRange("network.stream_first_byte_timeout"),
  ],
  [
    "idle",
    "Idle between bytes",
    `${managedRange("network.stream_idle_timeout")} (0s off)`,
  ],
  [
    "max_duration",
    "Maximum duration",
    managedRange("network.stream_max_duration"),
  ],
  [
    "write_stall",
    "Client write stall",
    managedRange("network.client_write_stall_timeout"),
  ],
];
const sourceLabels: Record<string, string> = {
  yaml: "from YAML",
  default: "default",
  console: "from console",
};

// StreamTimeoutsEditor edits the deployment's stream clocks. A change
// applies to the streams that start after it; open streams keep theirs.
export function StreamTimeoutsEditor({
  config,
  csrf,
  onChanged,
}: {
  config: Config;
  csrf: string;
  onChanged: () => Promise<void>;
}) {
  const catalog = configParameterCatalog(config);
  const catalogValid = matchingParameterCatalog(catalog);
  const allowed =
    !!config.features.stream_timeouts &&
    !!config.features.stream_timeout_management &&
    can(config, "resilience:read");
  const manage = allowed && can(config, "resilience:manage");
  const access = `${config.admin_user_id}:${config.admin_role}:${[...config.permissions].sort().join(",")}:${allowed}:${manage}:${catalogValid}`;
  const latestAccess = useRef(access);
  latestAccess.current = access;
  const previousAccess = useRef(access),
    request = useRef(0),
    mutation = useRef<AbortController | null>(null);
  const [loaded, setLoaded] = useState<{
    access: string;
    settings: Settings;
  } | null>(null);
  const [storedDraft, setDraft] = useState<
    (StreamTimeouts & { version: number; access: string }) | null
  >(null);
  const data =
    allowed && catalogValid && loaded?.access === access
      ? loaded.settings
      : null;
  const draft =
    manage && catalogValid && storedDraft?.access === access
      ? storedDraft
      : null;
  const [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [reload, setReload] = useState(0);
  useEffect(
    () => () => {
      request.current++;
      mutation.current?.abort();
    },
    [],
  );
  useEffect(() => {
    const id = ++request.current,
      abort = new AbortController();
    if (previousAccess.current !== access) {
      previousAccess.current = access;
      mutation.current?.abort();
      setDraft(null);
    }
    setLoaded(null);
    setError("");
    if (!allowed || !catalogValid) {
      setDraft(null);
      setBusy(false);
      return () => abort.abort();
    }
    const current = () =>
      !abort.signal.aborted &&
      id === request.current &&
      latestAccess.current === access;
    setBusy(true);
    void api<unknown>("/stream-timeouts", { signal: abort.signal })
      .then((value) => {
        const settings = readStreamSettings(value, catalog);
        if (!settings) throw new Error("Invalid stream timeout response");
        if (current()) setLoaded({ access, settings });
      })
      .catch((e: Error) => {
        if (current()) {
          setError(e.message);
          setLoaded(null);
          setDraft(null);
        }
      })
      .finally(() => {
        if (current()) setBusy(false);
      });
    return () => abort.abort();
  }, [config.version, reload, access, allowed, catalogValid]);
  async function save(revert: boolean) {
    if (busy || !data || !manage || (!revert && !draft)) return;
    const values: StreamTimeouts = {};
    for (const [clock] of clocks) {
      const value = draft?.[clock]?.trim();
      if (value) values[clock] = value;
    }
    if (!revert && Object.keys(values).length === 0) {
      setError(
        "Set at least one clock. To inherit every clock, cancel this draft and revert to YAML.",
      );
      return;
    }
    if (
      !revert &&
      Object.entries(values).some(
        ([key, value]) =>
          !validManagedDuration(`models[].stream_timeouts.${key}`, value),
      )
    ) {
      setError("Policy value is outside its accepted range");
      return;
    }
    request.current++;
    const abort = new AbortController();
    mutation.current?.abort();
    mutation.current = abort;
    const current = () =>
      !abort.signal.aborted && latestAccess.current === access;
    setBusy(true);
    setError("");
    try {
      await api(
        "/stream-timeouts",
        {
          method: revert ? "DELETE" : "PUT",
          signal: abort.signal,
          body: JSON.stringify(
            revert
              ? { version: data.version }
              : { version: draft?.version, stream_timeouts: values },
          ),
        },
        csrf,
      );
      if (!current()) return;
      setDraft(null);
      await onChanged();
      if (current()) setReload((v) => v + 1);
    } catch (e) {
      if (!current()) return;
      if ([401, 403, 404].includes((e as { status?: number }).status || 0)) {
        request.current++;
        setLoaded(null);
        setDraft(null);
      }
      setError((e as Error).message);
    } finally {
      if (current()) setBusy(false);
    }
  }
  if (!allowed) return null;
  const overridden = !!data?.override;
  return (
    <InsightPanel
      title="Stream timeouts"
      description="The clocks every streamed answer runs under. A change applies to streams that start after it; streams already open keep the clocks they started with. Models can override each clock in the model catalog."
      action={draft ? undefined : "Reload stream timeouts"}
      loading={busy}
      onRefresh={() => setReload((v) => v + 1)}
    >
      <div className="resiliency-policy">
        {!catalogValid && <p role="alert">Policy metadata unavailable</p>}
        {!draft && error && <p role="alert">{error}</p>}
        {data && (
          <p className="feature-help">
            {clocks
              .map(
                ([clock, label]) =>
                  `${label} ${data.effective[clock]} (${sourceLabels[data.sources[clock]]})`,
              )
              .join(" · ")}{" "}
            · configuration version {data.version}
          </p>
        )}
        {config.features.boot_settings_view && data?.defaults && (
          <p className="feature-help" aria-label="Stream clock defaults">
            Defaults:{" "}
            {clocks
              .map(([clock, label]) => `${label} ${data.defaults![clock]}`)
              .join(" · ")}
            . Models and runtime overrides can differ; open streams keep their
            snapshot.
          </p>
        )}
        {data && can(config, "resilience:manage") && !draft && (
          <div className="resiliency-actions">
            <button
              className="identity-button"
              disabled={busy}
              onClick={() =>
                setDraft({
                  version: data.version,
                  ...(data.override ?? {}),
                  access,
                })
              }
            >
              Edit stream timeouts
            </button>
            {overridden && (
              <button
                className="identity-button"
                disabled={busy}
                onClick={() => void save(true)}
              >
                Revert stream timeouts to YAML
              </button>
            )}
          </div>
        )}
        {draft && (
          <Modal
            title="Edit stream timeouts"
            onClose={() => setDraft(null)}
            busy={busy}
          >
            {error && <p role="alert">{error}</p>}
            <form
              className="resiliency-form"
              onSubmit={(e) => {
                e.preventDefault();
                void save(false);
              }}
            >
              {clocks.map(([clock, label, range]) => (
                <label key={clock}>
                  {label}
                  <input
                    aria-label={label}
                    maxLength={16}
                    placeholder={`${data?.effective[clock] ?? ""} (${range})`}
                    disabled={busy}
                    value={draft[clock] ?? ""}
                    onChange={(e) =>
                      setDraft({ ...draft, [clock]: e.target.value })
                    }
                  />
                </label>
              ))}
              <p className="feature-help">
                Empty inherits the YAML value; set at least one clock to save.
                To inherit every clock, cancel and revert to YAML. This draft
                keeps configuration version {draft.version}; reload does not
                silently advance it.
              </p>
              <div className="resiliency-actions">
                <button
                  type="submit"
                  className="identity-button"
                  disabled={busy}
                >
                  Save stream timeouts
                </button>
                <button
                  type="button"
                  className="identity-button"
                  disabled={busy}
                  onClick={() => setDraft(null)}
                >
                  Cancel stream timeouts
                </button>
                <button
                  type="button"
                  className="identity-button"
                  disabled={busy}
                  onClick={() => setReload((v) => v + 1)}
                >
                  Reload stream timeouts
                </button>
              </div>
            </form>
          </Modal>
        )}
      </div>
    </InsightPanel>
  );
}
