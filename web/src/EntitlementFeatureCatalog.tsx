import { Help } from "./Help";
import { useState } from "react";
import type { EntitlementFeature } from "./entitlementTypes";

function matches(feature: EntitlementFeature, query: string, group: string) {
  const text =
    `${feature.id} ${feature.description} ${feature.group}`.toLowerCase();
  return (
    (!query || text.includes(query.toLowerCase())) &&
    (!group || feature.group === group)
  );
}
function groups(features: EntitlementFeature[]) {
  return [...new Set(features.map((feature) => feature.group))].sort();
}

export function EntitlementFeatureCatalog({
  features,
}: {
  features: EntitlementFeature[];
}) {
  const [query, setQuery] = useState(""),
    [scope, setScope] = useState(""),
    [group, setGroup] = useState("");
  const visible = features.filter(
    (feature) =>
      matches(feature, query, group) && (!scope || feature.scope === scope),
  );
  return (
    <section
      className="panel entitlement-section"
      aria-label="Feature applicability catalog"
    >
      <div className="entitlement-section-header">
        <div>
          <h2 aria-label="Feature applicability">
            Feature applicability
            <Help>
              Tenant features can be assigned to plans. Instance controls stay
              with the operator; quotas, authentication and other protections
              are never disabled by a plan.
            </Help>
          </h2>
        </div>
      </div>
      <div className="entitlement-feature-filters">
        <label>
          Search features
          <input
            aria-label="Search features"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Feature ID or description"
          />
        </label>
        <label>
          Applicability
          <select
            aria-label="Feature applicability"
            value={scope}
            onChange={(e) => setScope(e.target.value)}
          >
            <option value="">All applicability</option>
            <option value="tenant">Tenant features</option>
            <option value="operator">Instance controls</option>
          </select>
        </label>
        <label>
          Group
          <select
            aria-label="Feature group"
            value={group}
            onChange={(e) => setGroup(e.target.value)}
          >
            <option value="">All groups</option>
            {groups(features).map((item) => (
              <option key={item} value={item}>
                {item}
              </option>
            ))}
          </select>
        </label>
      </div>
      <p className="entitlement-feature-count">
        {visible.length} of {features.length} features
      </p>
      <div className="entitlement-feature-list">
        {visible.map((feature) => (
          <article className="entitlement-feature-row" key={feature.id}>
            <div>
              <code>{feature.id}</code>
              <p>{feature.description}</p>
              <small>
                {feature.group} · {feature.enforcement}
              </small>
            </div>
            <div className="entitlement-feature-badges">
              <span>
                {feature.scope === "tenant"
                  ? "Assignable to plans"
                  : "Instance control"}
              </span>
              {feature.enterprise && (
                <span>
                  {feature.license_available
                    ? "Enterprise available"
                    : "Enterprise license required"}
                </span>
              )}
            </div>
          </article>
        ))}
      </div>
      {!visible.length && <p>No features match these filters.</p>}
    </section>
  );
}

export function EntitlementRightSelector({
  rights,
  features,
  selected,
  busy,
  onChange,
}: {
  rights: string[];
  features?: EntitlementFeature[];
  selected: string[];
  busy: boolean;
  onChange: (rights: string[]) => void;
}) {
  const [query, setQuery] = useState(""),
    [group, setGroup] = useState("");
  const assignable =
    features?.filter((feature) => feature.scope === "tenant") ??
    rights.map((id) => ({
      id,
      group: "Supported rights",
      description: "Additional team feature ceiling",
      scope: "tenant" as const,
      enforcement: "Existing plan policy",
      enterprise: false,
      license_available: true,
    }));
  const visible = assignable.filter((feature) =>
    matches(feature, query, group),
  );
  return (
    <fieldset disabled={busy} className="entitlement-rights">
      <legend>Explicit feature rights</legend>
      <div className="entitlement-feature-filters entitlement-right-filters">
        <label>
          Search rights
          <input
            aria-label="Search plan rights"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Feature ID or description"
          />
        </label>
        <label>
          Group
          <select
            aria-label="Plan right group"
            value={group}
            onChange={(e) => setGroup(e.target.value)}
          >
            <option value="">All groups</option>
            {groups(assignable).map((item) => (
              <option key={item} value={item}>
                {item}
              </option>
            ))}
          </select>
        </label>
      </div>
      <p>
        {selected.length} rights selected. Only tenant features are assignable.
        Removing an existing right remains possible when a license is
        unavailable.
      </p>
      <div className="entitlement-right-list">
        {visible.map((feature) => {
          const checked = selected.includes(feature.id),
            unavailable =
              feature.enterprise && !feature.license_available && !checked;
          return (
            <label className="entitlement-right-option" key={feature.id}>
              <input
                aria-label={feature.id}
                type="checkbox"
                checked={checked}
                disabled={busy || unavailable}
                onChange={(e) =>
                  onChange(
                    e.target.checked
                      ? [...selected, feature.id]
                      : selected.filter((right) => right !== feature.id),
                  )
                }
              />
              <span>
                <code>{feature.id}</code>
                <span>{feature.description}</span>
                {feature.enterprise && (
                  <small>
                    {feature.license_available
                      ? "Enterprise available"
                      : checked
                        ? "License unavailable · removal allowed"
                        : "License required for a new grant"}
                  </small>
                )}
              </span>
            </label>
          );
        })}
      </div>
      {!visible.length && <p>No rights match these filters.</p>}
    </fieldset>
  );
}
