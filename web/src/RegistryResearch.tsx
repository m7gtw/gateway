import { Help } from "./Help";
import { useState, type ReactNode } from "react";
import { ArrowDown, ArrowUp, ArrowUpDown } from "lucide-react";
import {
  registrySorts,
  appendRegistryFilters,
  readRegistryFilterQuery,
  type RegistryFilters,
  type RegistryFacets,
  type RegistrySort,
  type RegistryMetric,
} from "./registryFilters";
import { registryModelURL, type RegistryModel } from "./publicRegistry";
import "./registryResearch.css";
const features = {
  tools: ["Tools", "supports_function_calling"],
  json: ["JSON schema", "supports_response_schema"],
  reasoning: ["Reasoning", "supports_reasoning"],
  cache: ["Prompt cache", "supports_prompt_caching"],
} as const;
const currentOptions = (options: string[], current?: string) =>
  current && !options.includes(current) ? [current, ...options] : options;
export function RegistryResearchFilters({
  facets,
  active,
  onApply,
  onReset,
}: {
  facets: RegistryFacets;
  active: RegistryFilters;
  onApply: (filters: RegistryFilters) => void;
  onReset: () => void;
}) {
  const [draft, setDraft] = useState<RegistryFilters>(() => ({
      ...active,
      input_modalities: active.input_modalities
        ? [...active.input_modalities]
        : undefined,
    })),
    [error, setError] = useState("");
  const select = (
    key: "provider" | "mode" | "output_modality",
    label: string,
    values: string[],
  ) => (
    <div className="registry-filter-field">
      <label htmlFor={`registry-filter-${key}`}>{label}</label>
      <select
        id={`registry-filter-${key}`}
        value={draft[key] || ""}
        onChange={(e) =>
          setDraft((value) => ({
            ...value,
            [key]: e.target.value || undefined,
          }))
        }
      >
        <option value="">Any published or unknown</option>
        {currentOptions(values, draft[key]).map((value) => (
          <option value={value} key={value}>
            {value}
          </option>
        ))}
      </select>
    </div>
  );
  return (
    <form
      className="registry-research-filters"
      aria-label="Advanced public research filters"
      onSubmit={(e) => {
        e.preventDefault();
        const value = readRegistryFilterQuery(
          appendRegistryFilters(new URLSearchParams(), draft),
        );
        if (!value) {
          setError(
            "Use canonical nonnegative token counts up to 9007199254740991 and at most eight unique input modalities.",
          );
          return;
        }
        setError("");
        onApply(value);
      }}
    >
      <div className="registry-filter-heading">
        <div>
          <h2 aria-label="Refine the source offers.">
            Refine the source offers.
            <Help>
              All criteria must match the same original offer. Missing facts
              stay unknown; a published No is different from an absent field.
            </Help>
          </h2>
        </div>
        <span className="registry-tag">Public source filters</span>
      </div>
      <div className="registry-filter-grid">
        {select("provider", "Provider", facets.providers)}
        {select("mode", "Source mode", facets.modes)}
        {select("output_modality", "Output modality", facets.output_modalities)}
        {(["min_input_tokens", "min_output_tokens"] as const).map((key) => (
          <div className="registry-filter-field" key={key}>
            <label htmlFor={`registry-filter-${key}`}>
              {key === "min_input_tokens"
                ? "Minimum input tokens"
                : "Minimum output tokens"}
            </label>
            <input
              id={`registry-filter-${key}`}
              inputMode="numeric"
              value={draft[key] || ""}
              placeholder="No minimum"
              onChange={(e) =>
                setDraft((value) => ({
                  ...value,
                  [key]: e.target.value || undefined,
                }))
              }
            />
            <small>
              Exact named source limit; no fallback to another token field.
            </small>
          </div>
        ))}
        <div className="registry-filter-field">
          <label htmlFor="registry-filter-deprecation">
            Deprecation metadata
          </label>
          <select
            id="registry-filter-deprecation"
            value={draft.deprecation || ""}
            onChange={(e) =>
              setDraft((value) => ({
                ...value,
                deprecation:
                  (e.target.value as RegistryFilters["deprecation"]) ||
                  undefined,
              }))
            }
          >
            <option value="">Any date coverage</option>
            <option value="published">Date published</option>
            <option value="unknown">No date published</option>
          </select>
          <small>A future date does not mean already deprecated.</small>
        </div>
      </div>
      <fieldset className="registry-modality-filters">
        <legend>Required input modalities · match all</legend>
        <div>
          {[
            ...new Set([
              ...facets.input_modalities,
              ...(draft.input_modalities || []),
            ]),
          ].map((value) => (
            <label key={value}>
              <input
                type="checkbox"
                checked={draft.input_modalities?.includes(value) || false}
                onChange={(e) => {
                  const next = e.target.checked
                    ? [...(draft.input_modalities || []), value]
                    : (draft.input_modalities || []).filter(
                        (item) => item !== value,
                      );
                  if (next.length > 8) {
                    setError("Choose at most eight input modalities.");
                    return;
                  }
                  setDraft((current) => ({
                    ...current,
                    input_modalities: next.length ? next : undefined,
                  }));
                }}
              />
              {value}
            </label>
          ))}
        </div>
      </fieldset>
      <div className="registry-filter-grid registry-feature-filters">
        {Object.entries(features).map(([key, [label, field]]) => (
          <div className="registry-filter-field" key={key}>
            <label htmlFor={`registry-filter-${key}`}>{label}</label>
            <select
              id={`registry-filter-${key}`}
              value={
                draft[key as keyof typeof features] === undefined
                  ? ""
                  : String(draft[key as keyof typeof features])
              }
              onChange={(e) =>
                setDraft((value) => ({
                  ...value,
                  [key]:
                    e.target.value === ""
                      ? undefined
                      : e.target.value === "true",
                }))
              }
            >
              <option value="">Any published or unknown</option>
              <option value="true">Published Yes</option>
              <option value="false">Published No</option>
            </select>
            <small>{field}</small>
          </div>
        ))}
        <div className="registry-filter-field">
          <label htmlFor="registry-filter-zero">Published zero USD rate</label>
          <select
            id="registry-filter-zero"
            value={
              draft.zero_listed_price === undefined
                ? ""
                : String(draft.zero_listed_price)
            }
            onChange={(e) =>
              setDraft((value) => ({
                ...value,
                zero_listed_price:
                  e.target.value === "" ? undefined : e.target.value === "true",
              }))
            }
          >
            <option value="">Any published or unknown</option>
            <option value="true">At least one zero USD rate</option>
            <option value="false">Known USD rates, none zero</option>
          </select>
          <small>
            Includes published cache/media rates. Not a free complete call.
          </small>
        </div>
      </div>
      <div className="registry-filter-footer">
        <div className="registry-filter-sort">
          <div className="registry-filter-field">
            <label htmlFor="registry-filter-sort">Sort source models</label>
            <select
              id="registry-filter-sort"
              value={draft.sort || "model"}
              onChange={(e) =>
                setDraft((value) => ({
                  ...value,
                  sort: e.target.value as RegistrySort,
                }))
              }
            >
              {Object.entries(registrySorts).map(([key, label]) => (
                <option key={key} value={key}>
                  {label}
                </option>
              ))}
            </select>
          </div>
          <div className="registry-filter-field">
            <label htmlFor="registry-filter-direction">Direction</label>
            <select
              id="registry-filter-direction"
              value={draft.direction || "asc"}
              onChange={(e) =>
                setDraft((value) => ({
                  ...value,
                  direction: e.target.value as "asc" | "desc",
                }))
              }
            >
              <option value="asc">Ascending · unknowns last</option>
              <option value="desc">Descending · unknowns last</option>
            </select>
          </div>
        </div>
        <div className="registry-filter-actions">
          <button
            type="button"
            className="registry-button subtle"
            onClick={onReset}
          >
            Reset research filters
          </button>
          <button type="submit" className="registry-button">
            Apply research filters
          </button>
        </div>
      </div>
      {error && <p role="alert">{error}</p>}
    </form>
  );
}
function Metric({ metric }: { metric?: RegistryMetric }) {
  if (!metric)
    return <span className="registry-metric-unknown">Not published</span>;
  return (
    <div className="registry-metric">
      <strong>
        {metric.unit === "per_token"
          ? `$${metric.value}`
          : metric.unit === "tokens"
            ? BigInt(metric.value).toLocaleString()
            : metric.value}
      </strong>
      <small>{metric.provider}</small>
      <code title={metric.offer_id}>{metric.offer_id}</code>
    </div>
  );
}
export function RegistryResearchTable({
  models,
  active,
  onSort,
  link,
}: {
  models: RegistryModel[];
  active: RegistryFilters;
  onSort: (key: RegistrySort) => void;
  link: (to: string, children: ReactNode, className?: string) => ReactNode;
}) {
  return (
    <div className="registry-research-results">
      <p className="registry-research-method">
        Columns use matching offers only: highest named limits, latest published
        release, and lowest exact USD base text-token rates. Columns may refer
        to different offers; each value identifies its origin. Unknowns sort
        last in both directions. A zero rate is not a complete free workload.
      </p>
      <div
        className="registry-table-scroll"
        role="region"
        aria-label="Scrollable source research table"
        tabIndex={0}
      >
        <table className="registry-research-table">
          <thead>
            <tr>
              {Object.entries(registrySorts).map(([key, label]) => (
                <th
                  key={key}
                  aria-sort={
                    (active.sort || "model") === key
                      ? active.direction === "desc"
                        ? "descending"
                        : "ascending"
                      : "none"
                  }
                >
                  <button onClick={() => onSort(key as RegistrySort)}>
                    {label}
                    {(active.sort || "model") === key ? (
                      active.direction === "desc" ? (
                        <ArrowDown size={13} />
                      ) : (
                        <ArrowUp size={13} />
                      )
                    ) : (
                      <ArrowUpDown size={13} />
                    )}
                  </button>
                  {key.endsWith("price") && <small>USD / text token</small>}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {models.map((model) => (
              <tr key={model.id}>
                <td>
                  <h3>{link(registryModelURL(model.id), model.name)}</h3>
                  <code>{model.model_id}</code>
                  <span>
                    {model.matching_offer_ids?.length} of {model.offer_count}{" "}
                    matching offers
                  </span>
                  <small>Detail retains all original offers.</small>
                </td>
                {Object.keys(registrySorts)
                  .filter((key) => key !== "model")
                  .map((key) => (
                    <td key={key}>
                      <Metric
                        metric={
                          model.columns?.[
                            key as keyof NonNullable<RegistryModel["columns"]>
                          ]
                        }
                      />
                    </td>
                  ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
}
