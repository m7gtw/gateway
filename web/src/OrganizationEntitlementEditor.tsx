import type {
  Draft,
  Catalog,
  Organization,
  OrganizationBinding,
  Plan,
  Versioned,
} from "./entitlementTypes";

export function OrganizationEntitlementEditor({
  draft,
  plans,
  organizations,
  busy,
  onChange,
  onSave,
  onCancel,
}: {
  draft: Draft<OrganizationBinding>;
  plans: (Plan & Versioned)[];
  organizations: Organization[];
  busy: boolean;
  onChange: (value: Draft<OrganizationBinding>) => void;
  onSave: () => void;
  onCancel: () => void;
}) {
  return (
    <form
      className="panel entitlement-editor"
      aria-label="Organization plan editor"
      onSubmit={(event) => {
        event.preventDefault();
        onSave();
      }}
    >
      <h2>Assign organization plan</h2>
      <div className="entitlement-editor-grid">
        <label>
          Organization
          <select
            aria-label="Organization"
            required
            disabled={draft.existing || busy}
            value={draft.value.organization_id}
            onChange={(event) =>
              onChange({
                ...draft,
                value: { ...draft.value, organization_id: event.target.value },
              })
            }
          >
            <option value="">Select an active organization</option>
            {draft.existing &&
              !organizations.some(
                (o) => o.id === draft.value.organization_id,
              ) && (
                <option value={draft.value.organization_id}>
                  {draft.value.organization_id} · unavailable
                </option>
              )}
            {organizations.map((organization) => (
              <option key={organization.id} value={organization.id}>
                {organization.name} ({organization.id})
              </option>
            ))}
          </select>
        </label>
        <label>
          Organization ceiling plan
          <select
            aria-label="Organization ceiling plan"
            required
            disabled={busy}
            value={draft.value.plan_id}
            onChange={(event) =>
              onChange({
                ...draft,
                value: { ...draft.value, plan_id: event.target.value },
              })
            }
          >
            <option value="">Select a plan</option>
            {plans
              .filter((plan) => plan.source !== "none")
              .map((plan) => (
                <option key={plan.id} value={plan.id}>
                  {plan.name} ({plan.id}){plan.disabled ? " · disabled" : ""}
                </option>
              ))}
          </select>
        </label>
      </div>
      <label className="entitlement-checkbox">
        <input
          type="checkbox"
          checked={draft.value.disabled}
          disabled={busy}
          onChange={(event) =>
            onChange({
              ...draft,
              value: { ...draft.value, disabled: event.target.checked },
            })
          }
        />
        Disable organization assignment
      </label>
      <p>
        An assigned plan is an additional ceiling on every team in the
        organization. A disabled assignment denies the controlled rights;
        removing an override restores YAML or removes this additional ceiling.
      </p>
      <p>
        Reviewed entity version {draft.version}. The active organization and
        administrator role are revalidated on save.
      </p>
      <div className="entitlement-actions">
        <button
          className="identity-button primary"
          disabled={busy}
          type="submit"
        >
          Save organization assignment
        </button>
        <button className="identity-button" type="button" onClick={onCancel}>
          Cancel organization assignment
        </button>
      </div>
    </form>
  );
}

// Keep the organization assignment presentation separate from page loading,
// authority transitions and mutation ownership.
export function OrganizationEntitlementSection({
  catalog,
  organizations,
  busy,
  onEdit,
  onRevert,
}: {
  catalog: Catalog;
  organizations: Organization[];
  busy: boolean;
  onEdit: (draft: Draft<OrganizationBinding>) => void;
  onRevert: (item: OrganizationBinding & Versioned) => void;
}) {
  return (
    <section
      className="panel entitlement-section"
      aria-label="Organization plan assignments"
    >
      <div className="entitlement-section-header">
        <div>
          <h2>Organization assignments</h2>
          <p>
            Optional additional ceiling for all teams in an active organization.
            No assignment adds no extra restriction.
          </p>
        </div>
        <button
          className="identity-button primary"
          disabled={
            busy ||
            !organizations.some(
              (organization) =>
                !catalog.organization_bindings?.some(
                  (binding) => binding.organization_id === organization.id,
                ),
            ) ||
            !catalog.plans.some((p) => p.source !== "none" && !p.disabled)
          }
          onClick={() =>
            onEdit({
              value: {
                organization_id: "",
                plan_id: "",
                disabled: false,
              },
              version: 0,
              fingerprint: catalog.base_fingerprint,
              existing: false,
            })
          }
        >
          Assign organization plan
        </button>
      </div>
      <div className="table-scroll">
        <table className="data-table">
          <thead>
            <tr>
              <th>Organization name / ID</th>
              <th>Ceiling plan</th>
              <th>State</th>
              <th>Source / version</th>
              <th>Actions</th>
            </tr>
          </thead>
          <tbody>
            {(catalog.organization_bindings || []).map((item) => (
              <tr key={item.organization_id}>
                <td>
                  <strong>
                    {organizations.find((o) => o.id === item.organization_id)
                      ?.name || "Organization ID"}
                  </strong>
                  <code>{item.organization_id}</code>
                </td>
                <td>{item.plan_id || "No additional ceiling"}</td>
                <td>
                  {item.source === "none"
                    ? "No additional ceiling"
                    : item.disabled
                      ? "Disabled · controlled rights denied"
                      : "Enabled"}
                </td>
                <td>
                  {item.source} · v{item.version}
                </td>
                <td>
                  <div className="entitlement-actions">
                    <button
                      className="identity-button"
                      disabled={busy}
                      aria-label={
                        "Edit organization plan " + item.organization_id
                      }
                      onClick={() =>
                        onEdit({
                          value: {
                            organization_id: item.organization_id,
                            plan_id: item.plan_id,
                            disabled: item.disabled,
                          },
                          version: item.version,
                          fingerprint: catalog.base_fingerprint,
                          existing: true,
                        })
                      }
                    >
                      Edit
                    </button>
                    {item.source === "console" && (
                      <button
                        className="identity-button"
                        disabled={busy}
                        aria-label={
                          "Revert organization plan " + item.organization_id
                        }
                        onClick={() => onRevert(item)}
                      >
                        Revert override
                      </button>
                    )}
                  </div>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {!catalog.organization_bindings?.length && (
        <p>No organization assignments configured. Team plans still apply.</p>
      )}
    </section>
  );
}
