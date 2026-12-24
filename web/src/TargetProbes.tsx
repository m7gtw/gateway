import { ScrollTable } from "./ScrollTable";
import {
  useEffect,
  useId,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { can, type Config, type Target } from "./api";
import { fetchConnectionModels } from "./externalCatalog";
import { Help } from "./Help";
import { ListToolbar } from "./ListToolbar";
import { matchesSearch } from "./listFilters";
import { modelTestAvailable, runModelTest } from "./ModelConnectionTest";
import "./targetProbes.css";

type Scope = "models" | "providers";
type Outcome = {
  state: "Passed" | "Failed" | "Unavailable";
  status?: number;
  latency?: number;
  error?: string;
  version?: number;
  verifiedTarget?: boolean;
};
type Probe = {
  id: string;
  group: string;
  alias?: string;
  index?: number;
  provider: string;
  upstream?: string;
  run: (signal: AbortSignal) => Promise<Outcome>;
};

let session = "";
let restored: Promise<string | undefined> | undefined;
const storageKey = "m7gtw.target-checks";
const sessionResults = {
  models: new Map<string, Outcome>(),
  providers: new Map<string, Outcome>(),
};
let resultRevision = 0;
const resultListeners = new Set<() => void>();
function notifyProbeResults() {
  resultRevision++;
  for (const listener of resultListeners) listener();
}
function subscribeProbeResults(listener: () => void) {
  resultListeners.add(listener);
  return () => {
    resultListeners.delete(listener);
  };
}
const probeRevision = () => resultRevision;
const probeID = (
  group: string,
  alias: string | undefined,
  provider: string,
  upstream: string | undefined,
  index: number | undefined,
) => JSON.stringify([group, alias, provider, upstream, index]);

export function useModelTargetChecks(
  csrf: string | undefined,
  version: number | undefined,
  alias: string,
  targets: Target[],
) {
  useSyncExternalStore(subscribeProbeResults, probeRevision);
  if (!csrf || csrf !== session || version === undefined) return [];
  return targets.map((target, index) => {
    const id = probeID(alias, alias, target.provider, target.model, index);
    const outcome = sessionResults.models.get(id);
    return outcome?.verifiedTarget && outcome.version === version
      ? outcome
      : undefined;
  });
}

// Keep completed checks across console pages, within the active sign-in.
export function setTargetProbeSession(csrf: string) {
  if (session === csrf) return;
  if (session) {
    try {
      sessionStorage.removeItem(storageKey);
    } catch {
      // The current page can still use memory when storage is unavailable.
    }
  }
  session = csrf;
  sessionResults.models.clear();
  sessionResults.providers.clear();
  notifyProbeResults();
  restored = csrf ? restoreResults(csrf) : undefined;
}

async function restoreResults(csrf: string) {
  try {
    const digest = await crypto.subtle.digest(
      "SHA-256",
      new TextEncoder().encode(csrf),
    );
    if (session !== csrf) return;
    const owner = Array.from(new Uint8Array(digest), (byte) =>
      byte.toString(16).padStart(2, "0"),
    ).join("");
    const stored = JSON.parse(sessionStorage.getItem(storageKey) ?? "null");
    if (stored?.owner === owner) {
      for (const scope of ["models", "providers"] as const) {
        if (!Array.isArray(stored[scope])) continue;
        for (const entry of stored[scope]) {
          if (!Array.isArray(entry)) continue;
          const [id, outcome] = entry as [unknown, Partial<Outcome> | null];
          const state = outcome?.state;
          if (
            typeof id !== "string" ||
            (state !== "Passed" &&
              state !== "Failed" &&
              state !== "Unavailable")
          )
            continue;
          sessionResults[scope].set(id, {
            state,
            status:
              typeof outcome?.status === "number" ? outcome.status : undefined,
            latency:
              typeof outcome?.latency === "number"
                ? outcome.latency
                : undefined,
            error:
              typeof outcome?.error === "string" ? outcome.error : undefined,
            version:
              typeof outcome?.version === "number"
                ? outcome.version
                : undefined,
            verifiedTarget: outcome?.verifiedTarget === true,
          });
        }
      }
    } else {
      sessionStorage.removeItem(storageKey);
    }
    notifyProbeResults();
    return owner;
  } catch {
    // Storage and Web Crypto can be disabled by the browser.
  }
}

function persistResults(owner: string) {
  try {
    sessionStorage.setItem(
      storageKey,
      JSON.stringify({
        owner,
        models: [...sessionResults.models],
        providers: [...sessionResults.providers],
      }),
    );
  } catch {
    // Keep the live results even if the tab has no storage quota.
  }
}

export function catalogProbes(
  config: Config | null,
  csrf: string,
  scope: Scope,
) {
  if (!config) return [];
  const probes: Probe[] = [];
  const add = (probe: Omit<Probe, "id">, index?: number) => {
    const { group, alias, provider, upstream } = probe;
    probes.push({
      ...probe,
      index,
      id: probeID(group, alias, provider, upstream, index),
    });
  };
  const testModels =
    config.features.model_test !== false && can(config, "models:manage");
  const providers = new Set(config.providers.map((p) => p.id));
  const models = new Map(config.models.map((model) => [model.id, model]));
  if (testModels) {
    for (const model of config.models) {
      const canonicalID = model.alias_of || model.follow_resolution?.model;
      const canonical = canonicalID ? models.get(canonicalID) : model;
      const targets = canonical?.targets ?? [];
      const reason =
        model.disabled || canonical?.disabled
          ? "Enable the alias and its canonical model before testing."
          : !targets.length || canonical?.auto_route || model.id.endsWith("/*")
            ? "This alias has no fixed inference target to test."
            : !modelTestAvailable(config, model)
              ? "This alias is unavailable for chat or embedding tests."
              : "";
      targets.forEach((target, index) => {
        if (scope === "providers" && !providers.has(target.provider)) return;
        add(
          {
            group: scope === "models" ? model.id : target.provider,
            alias: model.id,
            provider: target.provider,
            upstream: target.model,
            async run(signal) {
              if (reason) return { state: "Unavailable", error: reason };
              const result = await runModelTest(model.id, csrf, signal, index);
              if ("failed" in result)
                return {
                  state: "Failed",
                  status: result.status,
                  error: result.failed,
                };
              if (
                result.target_index !== index ||
                result.provider !== target.provider ||
                result.upstream_model !== target.model
              )
                return {
                  state: "Failed",
                  error:
                    "The target changed. Refresh the catalog before testing again.",
                };
              return {
                state: result.ok ? "Passed" : "Failed",
                status: result.status,
                latency: result.latency_ms,
                error: result.error || result.error_code,
                verifiedTarget: true,
              };
            },
          },
          index,
        );
      });
      if (scope === "models" && !targets.length) {
        add({
          group: model.id,
          alias: model.id,
          provider: "",
          async run() {
            return { state: "Unavailable", error: reason };
          },
        });
      }
    }
  }
  if (
    scope === "providers" &&
    config.features.external_model_catalog &&
    config.features.provider_model_discovery &&
    can(config, "catalog:read")
  ) {
    for (const provider of config.providers) {
      add({
        group: provider.id,
        provider: provider.id,
        async run(signal) {
          if (!provider.model_listing) {
            return {
              state: "Unavailable",
              error: "This connection does not publish a model listing.",
            };
          }
          const started = performance.now();
          const result = await fetchConnectionModels(provider.id, signal);
          const latency = Math.round(performance.now() - started);
          return result.sources.some((source) => source.state === "stale")
            ? {
                state: "Failed",
                latency,
                error: "Only a stale model listing was available.",
              }
            : { state: "Passed", status: 200, latency };
        },
      });
    }
  }
  return probes;
}

export function useProbeSelection() {
  const [selected, setSelected] = useState<Set<string>>(() => new Set());
  return {
    selected,
    toggle(id: string) {
      setSelected((current) => {
        const next = new Set(current);
        if (next.has(id)) next.delete(id);
        else next.add(id);
        return next;
      });
    },
  };
}

export function TargetProbes({
  scope,
  csrf,
  version,
  probes,
  selected,
}: {
  scope: Scope;
  csrf: string;
  version: number;
  probes: Probe[];
  selected: Set<string>;
}) {
  const id = useId();
  const [mode, setMode] = useState("all");
  const [query, setQuery] = useState("");
  const [status, setStatus] = useState("");
  const [progress, setProgress] = useState<{ done: number; total: number }>();
  const [, refresh] = useState(0);
  const active = useRef<AbortController | null>(null);
  useEffect(() => {
    setTargetProbeSession(csrf);
    setProgress(undefined);
    let stopped = false;
    let storageOwner: string | undefined;
    const saveChecks = () => {
      if (storageOwner && session === csrf) persistResults(storageOwner);
    };
    void restored?.then((owner) => {
      storageOwner = owner;
      if (!stopped) refresh((value) => value + 1);
    });
    window.addEventListener("pagehide", saveChecks);
    return () => {
      stopped = true;
      window.removeEventListener("pagehide", saveChecks);
      saveChecks();
      active.current?.abort();
      active.current = null;
    };
  }, [csrf, version]);

  const results = session === csrf ? sessionResults[scope] : undefined;
  const checked = probes.flatMap((probe) => {
    const outcome = results?.get(probe.id);
    return outcome ? [{ probe, outcome }] : [];
  });
  const failed = new Set(
    checked
      .filter(({ outcome }) => outcome.state === "Failed")
      .map(({ probe }) => probe.group),
  );
  const work = probes.filter(
    ({ group }) =>
      mode === "all" || (mode === "selected" ? selected : failed).has(group),
  );
  const visible = checked.filter(
    ({ probe, outcome }) =>
      (!status || outcome.state === status) &&
      matchesSearch(
        query,
        probe.alias,
        probe.provider,
        probe.upstream,
        outcome.error,
      ),
  );
  const records = scope === "models" ? "aliases" : "providers";

  async function run() {
    if (active.current || !work.length) return;
    setTargetProbeSession(csrf);
    const controller = new AbortController();
    active.current = controller;
    const owner = await restored;
    if (controller.signal.aborted || session !== csrf) return;
    const saved = sessionResults[scope];
    const currentIDs = new Set(probes.map((probe) => probe.id));
    for (const key of saved.keys()) {
      if (!currentIDs.has(key)) saved.delete(key);
    }
    setProgress({ done: 0, total: work.length });
    for (const [index, probe] of work.entries()) {
      let outcome: Outcome;
      const started = performance.now();
      try {
        outcome = await probe.run(controller.signal);
      } catch (cause) {
        const error = cause as Error & { status?: number };
        outcome = {
          state: "Failed",
          status: error.status,
          latency: Math.round(performance.now() - started),
          error: error.message,
        };
      }
      if (controller.signal.aborted || session !== csrf) {
        if (owner && session === csrf) persistResults(owner);
        return;
      }
      saved.set(probe.id, { ...outcome, version });
      if (scope === "models") notifyProbeResults();
      setProgress({ done: index + 1, total: work.length });
    }
    if (owner) persistResults(owner);
    active.current = null;
    setProgress(undefined);
    refresh((value) => value + 1);
  }

  if (!probes.length) return null;
  return (
    <section className="panel target-probes" aria-label="Target checks">
      <div className="target-probes-actions">
        <label htmlFor={id}>Test scope</label>
        <select
          id={id}
          value={mode}
          disabled={!!progress}
          onChange={(e) => setMode(e.target.value)}
        >
          <option value="all">All {records}</option>
          <option value="selected">Selected {records}</option>
          <option value="failed">Previously failed {records}</option>
        </select>
        <div className="control-with-help">
          <button
            className="identity-button"
            type="button"
            disabled={!!progress || !work.length}
            onClick={() => void run()}
          >
            Test targets
          </button>
          <Help label="About target checks">
            Each inference probe can spend provider credit. Previously failed{" "}
            {records} are checked again across all of their targets.
          </Help>
        </div>
        {progress && (
          <>
            <button
              className="identity-button"
              type="button"
              onClick={() => {
                active.current?.abort();
                active.current = null;
                setProgress(undefined);
              }}
            >
              Stop
            </button>
            <span role="status">
              {progress.done} of {progress.total} checked
            </span>
          </>
        )}
      </div>
      {checked.length > 0 && (
        <>
          <ListToolbar
            label="Target results"
            query={query}
            onQuery={setQuery}
            count={visible.length}
            total={checked.length}
            active={!!(query || status)}
            onReset={() => {
              setQuery("");
              setStatus("");
            }}
          >
            <select
              aria-label="Probe status"
              value={status}
              onChange={(e) => setStatus(e.target.value)}
            >
              <option value="">Any status</option>
              <option>Passed</option>
              <option>Failed</option>
              <option>Unavailable</option>
            </select>
          </ListToolbar>
          <ScrollTable label="Target check results">
            <table className="target-probes-table" aria-label="Target results">
              <thead>
                <tr>
                  <th>Alias</th>
                  <th>Provider</th>
                  <th>Upstream model</th>
                  <th>Status</th>
                  <th>Latency</th>
                  <th>Error</th>
                </tr>
              </thead>
              <tbody>
                {visible.map(({ probe, outcome }) => (
                  <tr key={probe.id}>
                    <td>
                      {probe.alias ?? "Model listing"}
                      {probe.index !== undefined && (
                        <small>Target {probe.index + 1}</small>
                      )}
                    </td>
                    <td>{probe.provider || "—"}</td>
                    <td>{probe.upstream ?? "—"}</td>
                    <td>
                      <span
                        className="provider-test"
                        data-state={
                          outcome.state === "Passed"
                            ? "ok"
                            : outcome.state === "Failed"
                              ? "error"
                              : undefined
                        }
                      >
                        {outcome.state}
                        {outcome.status ? ` · ${outcome.status}` : ""}
                      </span>
                    </td>
                    <td>
                      {outcome.latency === undefined
                        ? "—"
                        : `${outcome.latency} ms`}
                    </td>
                    <td>{outcome.error || "—"}</td>
                  </tr>
                ))}
                {!visible.length && (
                  <tr>
                    <td colSpan={6}>No matching results</td>
                  </tr>
                )}
              </tbody>
            </table>
          </ScrollTable>
        </>
      )}
    </section>
  );
}
