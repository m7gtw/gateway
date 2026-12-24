import { Modal } from "./Modal";
import { useEffect, useMemo, useRef, useState } from "react";
import {
  api,
  can,
  getConfig,
  type Config,
  type Model,
  type Target,
} from "./api";
import { fetchConnectionModels } from "./externalCatalog";
import {
  catalogResult,
  readCatalogSnapshot,
  type CatalogModel,
  type CatalogResult,
} from "./catalogSnapshot";
import { catalogAliasDraft } from "./catalogRouting";
import { canExposeAllModels, wildcardAliasModel } from "./ExposeAllModels";
import { modelSaveBody } from "./modelSaveBody";
import { PayloadPreview } from "./PayloadPreview";
import { Help } from "./Help";
import { fileOwned } from "./SourceOfTruthPanel";
import "./providers.css";

type ProviderDraft = {
  version: number | null;
  provider: { id: string };
  secret?: string;
  credential_secrets?: Record<string, string>;
};

type Change = { model: Model; before?: Model };
type Outcome = {
  status: "Created" | "Updated" | "Skipped" | "Failed";
  detail?: string;
};
type Listing = (signal: AbortSignal) => Promise<CatalogResult>;

export function canDiscoverModels(config: Config | null) {
  return (
    !!config?.features.external_model_catalog &&
    !!config.features.provider_model_discovery &&
    can(config, "catalog:read")
  );
}

export function canManageModels(config: Config | null) {
  return !!config?.features.admin_model_editor && can(config, "models:manage");
}

function useRequest() {
  const request = useRef<AbortController | null>(null);
  useEffect(() => () => request.current?.abort(), []);
  return () => {
    request.current?.abort();
    request.current = new AbortController();
    return request.current.signal;
  };
}

function useListing() {
  const start = useRequest();
  const [listing, setListing] = useState<CatalogResult>();
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);

  async function load(fetch: Listing) {
    const signal = start();
    setLoading(true);
    setListing(undefined);
    setError("");
    try {
      const result = await fetch(signal);
      if (signal.aborted) return;
      if (result.sources[0]?.state !== "fresh") {
        setError(
          "A current listing is unavailable. Try again after the provider recovers.",
        );
      } else {
        setListing(result);
      }
    } catch (e) {
      if (!signal.aborted) setError((e as Error).message);
    } finally {
      if (!signal.aborted) setLoading(false);
    }
  }

  return { listing, error, loading, load };
}

async function applyChanges(
  changes: Change[],
  config: Config,
  version: number,
  csrf: string,
  signal: AbortSignal,
  onResult: (id: string, outcome: Outcome) => void,
) {
  const existing = new Map(config.models.map((m) => [m.id, m]));
  for (const { model, before } of changes) {
    if (signal.aborted) break;
    const current = existing.get(model.id);
    if (!before && current) {
      onResult(model.id, { status: "Skipped", detail: "Alias already exists" });
      continue;
    }
    if (before && JSON.stringify(current) !== JSON.stringify(before)) {
      onResult(model.id, {
        status: "Skipped",
        detail: "Alias changed. Review its current configuration.",
      });
      continue;
    }
    try {
      const saved = await api<{ version: number }>(
        "/models/" + encodeURIComponent(model.id),
        {
          method: "PUT",
          body: JSON.stringify(modelSaveBody(model, version)),
          signal,
        },
        csrf,
      );
      if (!Number.isSafeInteger(saved?.version))
        throw new Error(
          "Save returned no configuration version. Refresh before retrying.",
        );
      version = saved.version;
      onResult(model.id, { status: before ? "Updated" : "Created" });
    } catch (e) {
      if (!signal.aborted)
        onResult(model.id, { status: "Failed", detail: (e as Error).message });
    }
  }
  return version;
}

function OutcomeText({ result }: { result?: Outcome }) {
  return (
    result && (
      <small
        className="provider-test"
        data-state={result.status === "Failed" ? "error" : "ok"}
      >
        {result.status}
        {result.detail && ` · ${result.detail}`}
      </small>
    )
  );
}

function ModelPicker({
  models,
  picked,
  setPicked,
  disabled,
  problems,
}: {
  models: CatalogModel[];
  picked: Map<string, string>;
  setPicked: (picked: Map<string, string>) => void;
  disabled?: boolean;
  problems: Map<string, string>;
}) {
  const [query, setQuery] = useState("");
  const search = query.trim().toLowerCase();
  const matches = models.filter((m) =>
    [m.name, m.id].some((name) => name.toLowerCase().includes(search)),
  );
  const [limit, setLimit] = useState(50);
  const shown = matches.slice(0, limit);
  return (
    <>
      <div className="provider-models-bar">
        <input
          aria-label="Search models"
          placeholder="Search models"
          value={query}
          onChange={(e) => {
            setQuery(e.target.value);
            setLimit(50);
          }}
        />
        <button
          type="button"
          className="identity-button"
          disabled={disabled || !shown.length}
          onClick={() => {
            const next = new Map(picked);
            shown.forEach(({ id }) => {
              if (!next.has(id)) next.set(id, id);
            });
            setPicked(next);
          }}
        >
          Select shown
        </button>
        <button
          type="button"
          className="identity-button"
          disabled={disabled || !picked.size}
          onClick={() => setPicked(new Map())}
        >
          Clear
        </button>
        <small>{picked.size} selected</small>
      </div>
      {!shown.length && <p>No models match.</p>}
      <ul className="provider-models-list">
        {shown.map(({ id }) => (
          <li key={id}>
            <label className="provider-models-pick">
              <input
                type="checkbox"
                checked={picked.has(id)}
                disabled={disabled}
                onChange={(e) => {
                  const next = new Map(picked);
                  if (e.target.checked) next.set(id, id);
                  else next.delete(id);
                  setPicked(next);
                }}
              />
              <strong>{id}</strong>
            </label>
            {picked.has(id) && (
              <label className="provider-models-alias">
                Alias
                <input
                  value={picked.get(id)}
                  disabled={disabled}
                  onChange={(e) =>
                    setPicked(new Map(picked).set(id, e.target.value))
                  }
                />
                {problems.has(id) && (
                  <small className="provider-test" data-state="error">
                    {problems.get(id)}
                  </small>
                )}
              </label>
            )}
          </li>
        ))}
      </ul>
      {matches.length > shown.length && (
        <button
          type="button"
          className="identity-button"
          onClick={() => setLimit(limit + 50)}
        >
          Show more ({shown.length} of {matches.length})
        </button>
      )}
    </>
  );
}

function aliasProblems(config: Config, picked: Map<string, string>) {
  const existing = new Set(config.models.map((m) => m.id));
  const counts = new Map<string, number>();
  for (const alias of picked.values()) {
    const id = alias.trim();
    counts.set(id, (counts.get(id) ?? 0) + 1);
  }
  const problems = new Map<string, string>();
  for (const [model, alias] of picked) {
    const id = alias.trim();
    if (!id) problems.set(model, "Alias required");
    else if (id === "." || id === ".." || id === "*" || id.endsWith("/*"))
      problems.set(model, "Use a single model alias");
    else if (existing.has(id)) problems.set(model, "Alias already exists");
    else if ((counts.get(id) ?? 0) > 1) problems.set(model, "Duplicate alias");
  }
  return problems;
}

function newAliases(
  providerID: string,
  picked: Map<string, string>,
  enabled: boolean,
): Change[] {
  return [...picked].map(([modelID, alias]) => ({
    model: {
      ...catalogAliasDraft(modelID, providerID),
      id: alias.trim(),
      disabled: !enabled,
    },
  }));
}

function missingTargets(model: Model, providerID: string, listed: Set<string>) {
  return (model.targets || []).filter(
    (target) =>
      target.provider === providerID &&
      target.model !== "*" &&
      !listed.has(target.model),
  );
}

function EnableAliases({
  enabled,
  onChange,
}: {
  enabled: boolean;
  onChange: (enabled: boolean) => void;
}) {
  return (
    <label className="identity-check">
      <input
        type="checkbox"
        checked={enabled}
        onChange={(e) => onChange(e.target.checked)}
      />
      Enable the aliases right away
    </label>
  );
}

export function ProviderOnboarding({
  config,
  csrf,
  providerID,
  build,
  staticCredential,
  onBack,
  onClose,
  onChanged,
  onProviderSaved,
}: {
  config: Config;
  csrf: string;
  providerID: string;
  build: () => ProviderDraft;
  staticCredential: boolean;
  onBack: () => void;
  onClose: () => void;
  onChanged: () => Promise<void>;
  onProviderSaved: () => void;
}) {
  const { listing, loading, error, load } = useListing();
  const start = useRequest();
  const [picked, setPicked] = useState(new Map<string, string>());
  const [wildcard, setWildcard] = useState(false);
  const [enable, setEnable] = useState(false);
  const [review, setReview] = useState(false);
  const [preview, setPreview] = useState(false);
  const [previewID, setPreviewID] = useState("");
  const [busy, setBusy] = useState(false);
  const [providerResult, setProviderResult] = useState<Outcome>();
  const [results, setResults] = useState(new Map<string, Outcome>());
  const [refreshError, setRefreshError] = useState("");
  const problems = aliasProblems(config, picked);
  const changes: Change[] = wildcard
    ? [{ model: { ...wildcardAliasModel(providerID), passthrough: undefined } }]
    : newAliases(providerID, picked, enable);
  const wildcardExists =
    wildcard && config.models.some((m) => m.id === changes[0].model.id);
  const retry =
    providerResult?.status === "Failed" ||
    [...results.values()].some((result) => result.status === "Failed");
  const selectedPreview = changes.find(({ model }) => model.id === previewID);

  async function test(signal: AbortSignal) {
    const query = new URLSearchParams({
      source: "connection",
      provider_id: providerID,
    });
    const value = await api<unknown>(
      `/catalog/models?${query}`,
      { method: "POST", body: JSON.stringify(build()), signal },
      csrf,
    );
    return catalogResult(readCatalogSnapshot(value, "connection"));
  }

  async function save() {
    if (busy || (providerResult && !retry)) return;
    const signal = start();
    setBusy(true);
    setPreview(false);
    setRefreshError("");
    let providerSaved = providerResult?.status === "Created";
    try {
      const current = providerResult ? await getConfig(signal) : config;
      let version = current.version;
      if (!providerSaved) {
        const draft = build();
        if (current.providers.some((p) => p.id === providerID)) {
          setProviderResult({
            status: "Failed",
            detail:
              "Provider ID already exists. Verify the connection before adding aliases.",
          });
          return;
        }
        const saved = await api<{ version: number }>(
          "/providers/" + encodeURIComponent(providerID),
          {
            method: "PUT",
            body: JSON.stringify(
              providerResult ? { ...draft, version } : draft,
            ),
            signal,
          },
          csrf,
        );
        if (signal.aborted) return;
        if (!Number.isSafeInteger(saved?.version))
          throw new Error(
            "Provider save returned no configuration version. Verify the connection.",
          );
        version = saved.version;
        providerSaved = true;
        setProviderResult({ status: "Created" });
        onProviderSaved();
      } else if (!current.providers.some((p) => p.id === providerID)) {
        setRefreshError(
          "The saved provider is no longer available. Review the current configuration.",
        );
        return;
      }
      await applyChanges(
        changes.filter(
          ({ model }) =>
            (results.get(model.id)?.status ?? "Failed") === "Failed",
        ),
        current,
        version,
        csrf,
        signal,
        (id, result) => setResults((old) => new Map(old).set(id, result)),
      );
    } catch (e) {
      if (signal.aborted) return;
      if (providerSaved) setRefreshError((e as Error).message);
      else
        setProviderResult({ status: "Failed", detail: (e as Error).message });
    } finally {
      if (!signal.aborted) {
        if (providerSaved) {
          try {
            await onChanged();
          } catch (e) {
            if (!signal.aborted) setRefreshError((e as Error).message);
          }
        }
        if (!signal.aborted) setBusy(false);
      }
    }
  }

  return (
    <Modal
      title={`${review ? "Review" : "Models"} · ${providerID}`}
      onClose={onClose}
      busy={busy}
    >
      <section className="provider-models">
        {!review ? (
          <>
            {canDiscoverModels(config) && (
              <div className="provider-models-bar">
                <button
                  type="button"
                  className="identity-button"
                  disabled={loading}
                  onClick={() => {
                    setPicked(new Map());
                    void load(test);
                  }}
                >
                  {loading ? "Testing…" : "Test connection"}
                </button>
                {listing && (
                  <span role="status">
                    Connected · {listing.models.length} models listed
                  </span>
                )}
              </div>
            )}
            {error && <p role="alert">{error}</p>}
            {canExposeAllModels(config) && (
              <div className="provider-models-bar">
                <label className="identity-check">
                  <input
                    type="checkbox"
                    checked={wildcard}
                    onChange={(e) => setWildcard(e.target.checked)}
                  />
                  Expose all models
                </label>
                <Help>
                  Creates {providerID}/*. Clients call {providerID}
                  /&lt;model&gt; with a key that allows the wildcard.
                </Help>
              </div>
            )}
            {wildcardExists && (
              <p role="alert">The wildcard alias already exists.</p>
            )}
            {!wildcard &&
              canManageModels(config) &&
              canDiscoverModels(config) && (
                <EnableAliases enabled={enable} onChange={setEnable} />
              )}
            {!wildcard && canManageModels(config) && listing && (
              <ModelPicker
                models={listing.models.filter((m) => m.active !== false)}
                picked={picked}
                setPicked={setPicked}
                problems={problems}
              />
            )}
          </>
        ) : (
          <>
            <ul className="provider-models-list" aria-live="polite">
              <li>
                <strong>Provider {providerID}</strong>
                <OutcomeText result={providerResult} />
              </li>
              {changes.map(({ model }) => (
                <li key={model.id}>
                  <strong>{model.id}</strong>
                  <span>
                    {model.targets[0].model} ·{" "}
                    {model.disabled ? "Disabled" : "Enabled"}
                  </span>
                  <OutcomeText
                    result={
                      results.get(model.id) ??
                      (providerResult?.status === "Failed"
                        ? { status: "Skipped", detail: "Waiting for provider" }
                        : undefined)
                    }
                  />
                </li>
              ))}
            </ul>
            <p>
              {changes.length} {changes.length === 1 ? "alias" : "aliases"}
            </p>
            {preview && !providerResult && (
              <>
                {changes.length > 0 && (
                  <label className="provider-models-alias">
                    Preview item
                    <select
                      value={previewID}
                      onChange={(e) => setPreviewID(e.target.value)}
                    >
                      <option value="">Provider {providerID}</option>
                      {changes.map(({ model }) => (
                        <option key={model.id} value={model.id}>
                          {model.id}
                        </option>
                      ))}
                    </select>
                  </label>
                )}
                {selectedPreview && (
                  <p>
                    Use the version returned by the previous write when sending
                    this alias.
                  </p>
                )}
                <PayloadPreview
                  key={previewID}
                  staticCredential={!selectedPreview && staticCredential}
                  build={
                    selectedPreview
                      ? () =>
                          modelSaveBody(selectedPreview.model, config.version)
                      : build
                  }
                />
              </>
            )}
            {refreshError && <p role="alert">{refreshError}</p>}
          </>
        )}
        <div className="provider-models-foot">
          <button
            type="button"
            className="identity-button"
            disabled={busy}
            onClick={onClose}
          >
            {providerResult ? "Done" : "Cancel"}
          </button>
          <div className="identity-actions">
            {providerResult?.status !== "Created" && (
              <button
                type="button"
                className="identity-button"
                disabled={busy}
                onClick={
                  review
                    ? () => {
                        setReview(false);
                        setPreview(false);
                        setProviderResult(undefined);
                      }
                    : onBack
                }
              >
                Back
              </button>
            )}
            {review ? (
              <>
                {!providerResult && (
                  <button
                    type="button"
                    className="identity-button"
                    disabled={busy}
                    aria-expanded={preview}
                    onClick={() => setPreview(!preview)}
                  >
                    Preview
                  </button>
                )}
                {(!providerResult || retry) && (
                  <button
                    type="button"
                    className="identity-button primary"
                    disabled={busy}
                    onClick={() => void save()}
                  >
                    {busy ? "Saving…" : retry ? "Retry failed" : "Save"}
                  </button>
                )}
              </>
            ) : (
              <button
                type="button"
                className="identity-button primary"
                disabled={
                  loading || (wildcard ? wildcardExists : !!problems.size)
                }
                onClick={() => setReview(true)}
              >
                Review
              </button>
            )}
          </div>
        </div>
      </section>
    </Modal>
  );
}

function unaliased(config: Config, providerID: string, models: CatalogModel[]) {
  const exact = new Set(config.models.map((m) => m.id));
  const routed = new Set<string>();
  for (const model of config.models)
    for (const target of model.targets || [])
      if (target.provider === providerID && target.model !== "*")
        routed.add(target.model);
  const wildcards = config.models.filter((m) => m.id.endsWith("/*"));
  const wildcardIDs = new Set(wildcards.map((m) => m.id));
  const prefixes = wildcards
    .filter(
      (m) => !m.disabled && m.targets.some((t) => t.provider === providerID),
    )
    .map((m) => m.id.slice(0, -1));
  return models.filter(({ id, active }) => {
    if (active === false || routed.has(id)) return false;
    if (
      config.features.wildcard_aliases === false ||
      !/^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,199}$/.test(id) ||
      id.includes("..")
    )
      return true;
    return !prefixes.some((prefix) => {
      if (exact.has(prefix + id)) return false;
      for (
        let slash = id.indexOf("/");
        slash >= 0;
        slash = id.indexOf("/", slash + 1)
      ) {
        if (
          /^[A-Za-z0-9]/.test(id.slice(slash + 1)) &&
          wildcardIDs.has(prefix + id.slice(0, slash + 1) + "*")
        )
          return false;
      }
      return true;
    });
  });
}

function BackupTarget({
  config,
  model,
  providerID,
  models,
  absent,
  onPick,
}: {
  config: Config;
  model: Model;
  providerID: string;
  models: CatalogModel[];
  absent: Target[];
  onPick: (target: Target | null) => void;
}) {
  const [provider, setProvider] = useState(providerID);
  const [upstream, setUpstream] = useState("");
  const distinctConditions =
    new Set(absent.map((target) => JSON.stringify(target.when))).size > 1;
  const [source, setSource] = useState(distinctConditions ? "" : "0");
  const { listing, error, loading, load } = useListing();
  const listingBusy = provider !== providerID && loading;
  const choices = (
    provider === providerID ? models : (listing?.models ?? [])
  ).filter(
    (m) =>
      m.active !== false &&
      !model.targets.some((t) => t.provider === provider && t.model === m.id),
  );
  return (
    <div className="provider-models-bar">
      {distinctConditions && (
        <label className="provider-models-alias">
          Target to back up
          <select
            value={source}
            onChange={(e) => {
              setSource(e.target.value);
              setUpstream("");
              onPick(null);
            }}
          >
            <option value="">Choose a target</option>
            {absent.map((target, i) => (
              <option key={i} value={i}>
                {target.model} · target {model.targets.indexOf(target) + 1}
              </option>
            ))}
          </select>
        </label>
      )}
      <label className="provider-models-alias">
        Backup provider
        <select
          value={provider}
          onChange={(e) => {
            const id = e.target.value;
            setProvider(id);
            setUpstream("");
            onPick(null);
            if (id !== providerID)
              void load((signal) => fetchConnectionModels(id, signal));
          }}
        >
          {config.providers
            .filter((p) => p.model_listing)
            .map((p) => (
              <option key={p.id}>{p.id}</option>
            ))}
        </select>
      </label>
      <label className="provider-models-alias">
        Backup model
        <select
          value={upstream}
          disabled={listingBusy || !source || !choices.length}
          onChange={(e) => {
            setUpstream(e.target.value);
            onPick(
              e.target.value
                ? {
                    provider,
                    model: e.target.value,
                    when: absent[Number(source)].when,
                  }
                : null,
            );
          }}
        >
          <option value="">
            {listingBusy
              ? "Listing models…"
              : choices.length
                ? "Choose a model"
                : "No eligible models"}
          </option>
          {choices.map((m) => (
            <option key={m.id}>{m.id}</option>
          ))}
        </select>
      </label>
      {error && provider !== providerID && (
        <>
          <small role="alert">{error}</small>
          <button
            type="button"
            className="identity-button"
            disabled={loading}
            onClick={() =>
              void load((signal) => fetchConnectionModels(provider, signal))
            }
          >
            Retry listing
          </button>
        </>
      )}
    </div>
  );
}

export function ProviderModelsDialog({
  config,
  csrf,
  providerID,
  onClose,
  onChanged,
}: {
  config: Config;
  csrf: string;
  providerID?: string;
  onClose: () => void;
  onChanged: () => Promise<void>;
}) {
  const providers = config.providers.filter((p) => p.model_listing);
  const [provider, setProvider] = useState(
    providerID ?? (providers.length === 1 ? providers[0].id : ""),
  );
  const [applying, setApplying] = useState(false);
  return (
    <Modal
      title={`Review model changes${providerID ? ` · ${providerID}` : ""}`}
      onClose={onClose}
      busy={applying}
    >
      <section className="provider-models">
        {!providerID && (
          <label className="provider-models-alias">
            Provider
            <select
              value={provider}
              disabled={applying}
              onChange={(e) => setProvider(e.target.value)}
            >
              <option value="">Choose a provider</option>
              {providers.map((p) => (
                <option key={p.id}>{p.id}</option>
              ))}
            </select>
          </label>
        )}
        {providers.some((p) => p.id === provider) && (
          <DriftReview
            key={provider}
            config={config}
            csrf={csrf}
            providerID={provider}
            onChanged={onChanged}
            onApplying={setApplying}
          />
        )}
      </section>
    </Modal>
  );
}

function DriftReview({
  config,
  csrf,
  providerID,
  onChanged,
  onApplying,
}: {
  config: Config;
  csrf: string;
  providerID: string;
  onChanged: () => Promise<void>;
  onApplying: (busy: boolean) => void;
}) {
  const { listing, error, loading, load } = useListing();
  const start = useRequest();
  const [baseline, setBaseline] = useState(config);
  const reviewedVersion = useRef(config.version);
  const [picked, setPicked] = useState(new Map<string, string>());
  const [actions, setActions] = useState(new Map<string, string>());
  const [backups, setBackups] = useState(new Map<string, Target | null>());
  const [enable, setEnable] = useState(false);
  const [busy, setBusy] = useState(false);
  const [submitted, setSubmitted] = useState<Change[]>();
  const [results, setResults] = useState(new Map<string, Outcome>());
  const [saveError, setSaveError] = useState("");
  const writable = canManageModels(config);
  const fetchListing = (signal: AbortSignal) =>
    fetchConnectionModels(providerID, signal);
  useEffect(() => {
    void load(fetchListing);
  }, [providerID]);

  const models = listing?.models ?? [];
  const listed = useMemo(
    () => new Set(listing?.models.map((m) => m.id)),
    [listing],
  );
  const missing = useMemo(
    () =>
      listing
        ? baseline.models.filter(
            (alias) =>
              !alias.disabled &&
              missingTargets(alias, providerID, listed).length > 0,
          )
        : [],
    [baseline, providerID, listing, listed],
  );
  const additions = useMemo(
    () => (listing ? unaliased(baseline, providerID, listing.models) : []),
    [baseline, providerID, listing],
  );
  const problems = aliasProblems(baseline, picked);
  const fixes: Change[] = missing.flatMap((before) => {
    if (actions.get(before.id) === "disable")
      return [{ before, model: { ...before, disabled: true } }];
    const backup = backups.get(before.id);
    if (actions.get(before.id) === "backup" && backup)
      return [
        { before, model: { ...before, targets: [...before.targets, backup] } },
      ];
    return [];
  });
  const changes = [...newAliases(providerID, picked, enable), ...fixes];
  const incomplete = missing.some(
    (m) => actions.get(m.id) === "backup" && !backups.get(m.id),
  );
  const failed =
    submitted?.filter(
      ({ model }) => results.get(model.id)?.status === "Failed",
    ) ?? [];

  function refresh() {
    setBaseline(config);
    reviewedVersion.current = config.version;
    setSubmitted(undefined);
    setResults(new Map());
    setSaveError("");
    setPicked(new Map());
    setActions(new Map());
    setBackups(new Map());
    void load(fetchListing);
  }

  async function apply() {
    if (busy || !writable || (!submitted && (problems.size || incomplete)))
      return;
    const signal = start();
    const pending = submitted ? failed : changes;
    setBusy(true);
    onApplying(true);
    setSubmitted(submitted ?? changes);
    setSaveError("");
    try {
      const current = submitted ? await getConfig(signal) : baseline;
      // A changed configuration can include a credential rotation invisible in
      // the provider row. Require a fresh diff before rebasing these writes.
      if (submitted && current.version !== reviewedVersion.current) {
        setSaveError(
          "Configuration changed. Review again before applying more changes.",
        );
        await onChanged();
        return;
      }
      reviewedVersion.current = await applyChanges(
        pending,
        current,
        current.version,
        csrf,
        signal,
        (id, result) => setResults((old) => new Map(old).set(id, result)),
      );
      if (!signal.aborted) await onChanged();
    } catch (e) {
      if (!signal.aborted) setSaveError((e as Error).message);
    } finally {
      if (!signal.aborted) {
        setBusy(false);
        onApplying(false);
      }
    }
  }

  return (
    <>
      {loading && <p role="status">Listing models…</p>}
      {error && <p role="alert">{error}</p>}
      {listing && (
        <small>
          Listing from{" "}
          {new Date(listing.sources[0].fetched_at!).toLocaleString()}
        </small>
      )}
      {submitted ? (
        <ul className="provider-models-list" aria-live="polite">
          {submitted.map(({ model, before }) => (
            <li key={model.id}>
              <strong>{model.id}</strong>
              <span>
                {!before
                  ? "Add alias"
                  : model.disabled
                    ? "Disable alias"
                    : "Add backup target"}
              </span>
              <OutcomeText result={results.get(model.id)} />
            </li>
          ))}
        </ul>
      ) : (
        listing && (
          <>
            <h4>Listed without an alias ({additions.length})</h4>
            {additions.length > 0 &&
              (writable ? (
                <>
                  <ModelPicker
                    models={additions}
                    picked={picked}
                    setPicked={setPicked}
                    problems={problems}
                  />
                  {!!picked.size && (
                    <EnableAliases enabled={enable} onChange={setEnable} />
                  )}
                </>
              ) : (
                <p>{additions.map((m) => m.id).join(", ")}</p>
              ))}
            <h4>Aliases with missing upstream models ({missing.length})</h4>
            {missing.length > 0 && (
              <ul className="provider-models-list">
                {missing.map((m) => {
                  const absent = missingTargets(m, providerID, listed);
                  const readOnly =
                    !writable ||
                    fileOwned(config, "models", m.id) ||
                    String(m.source) === "local_inference";
                  return (
                    <li key={m.id}>
                      <div className="provider-models-pick">
                        <strong>{m.id}</strong>
                        <span>{absent.map((t) => t.model).join(", ")}</span>
                      </div>
                      {readOnly ? (
                        <small>Read only</small>
                      ) : (
                        <select
                          aria-label={`Change for ${m.id}`}
                          value={actions.get(m.id) ?? ""}
                          onChange={(e) => {
                            setActions(
                              new Map(actions).set(m.id, e.target.value),
                            );
                            setBackups(new Map(backups).set(m.id, null));
                          }}
                        >
                          <option value="">Keep alias</option>
                          <option value="disable">Disable alias</option>
                          {!m.passthrough && (
                            <option value="backup">Add backup target</option>
                          )}
                        </select>
                      )}
                      {actions.get(m.id) === "backup" && (
                        <>
                          <Help>
                            The new target is appended. This alias’s routing
                            policy controls target order and fallback.
                          </Help>
                          <BackupTarget
                            config={config}
                            model={m}
                            providerID={providerID}
                            models={models}
                            absent={absent}
                            onPick={(target) =>
                              setBackups((old) =>
                                new Map(old).set(m.id, target),
                              )
                            }
                          />
                        </>
                      )}
                    </li>
                  );
                })}
              </ul>
            )}
          </>
        )
      )}
      {saveError && <p role="alert">{saveError}</p>}
      <div className="provider-models-foot">
        <button
          type="button"
          className="identity-button"
          disabled={busy || loading}
          onClick={refresh}
        >
          {error ? "Retry listing" : "Review again"}
        </button>
        {writable && (submitted ? failed.length > 0 : !!listing) && (
          <button
            type="button"
            className="identity-button primary"
            disabled={
              busy ||
              (!submitted &&
                (!changes.length ||
                  !!problems.size ||
                  incomplete ||
                  config.version !== baseline.version))
            }
            onClick={() => void apply()}
          >
            {busy
              ? "Applying…"
              : submitted
                ? "Retry failed"
                : `Apply ${changes.length} ${changes.length === 1 ? "change" : "changes"}`}
          </button>
        )}
      </div>
      {!submitted && listing && config.version !== baseline.version && (
        <p role="status">
          Configuration changed. Review again to apply changes.
        </p>
      )}
    </>
  );
}
