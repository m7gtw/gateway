import { Modal } from "./Modal";
import { RowMenu } from "./RowMenu";
import { Help } from "./Help";
import type {
  Draft,
  Catalog,
  Organization,
  OrganizationBinding,
  Plan,
  Versioned,
} from "./entitlementTypes";

export function OrganizationEntitlementEditor({
  error,
  draft,
  plans,
  organizations,
  busy,
  onChange,
  onSave,
  onCancel,
  onRefresh,
}: {
  error?: string;
  draft: Draft<OrganizationBinding>;
  plans: (Plan & Versioned)[];
  organizations: Organization[];
  busy: boolean;
  onChange: (value: Draft<OrganizationBinding>) => void;
  onSave: () => void;
  onCancel: () => void;
  onRefresh: () => void;
}) {
  return (
    <Modal title="Assign organization plan" onClose={onCancel} busy={busy}>
      {error && (
        <p role="alert" className="identity-message">
          {error}
        </p>
      )}
      <form
        className="entitlement-editor"
        onSubmit={(event) => {
          event.preventDefault();
          onSave();
        }}
      >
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
                  value: {
                    ...draft.value,
                    organization_id: event.target.value,
                  },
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
        <div className="heading-with-help">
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
          <Help>
            An assigned plan is an additional ceiling on every team in the
            organization. A disabled assignment denies the controlled rights;
            removing an override restores YAML or removes this additional
            ceiling. The active organization and administrator role are
            revalidated on save. Reviewed version {draft.version}.
          </Help>
        </div>

        <div className="entitlement-actions">
          <button
            className="identity-button"
            type="button"
            disabled={busy}
            onClick={onRefresh}
          >
            Refresh entitlements
          </button>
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
    </Modal>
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
          <h2 aria-label="Organization assignments">
            Organization assignments
            <Help>
              Optional additional ceiling for all teams in an active
              organization. No assignment adds no extra restriction.
            </Help>
          </h2>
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
              <th>Organization</th>
              <th>Ceiling plan</th>
              <th>State</th>
              <th aria-label="Actions" />
            </tr>
          </thead>
          <tbody>
            {(catalog.organization_bindings || []).map((item) => (
              <tr key={item.organization_id}>
                <td>
                  <strong title={item.organization_id}>
                    {organizations.find((o) => o.id === item.organization_id)
                      ?.name || item.organization_id}
                  </strong>
                  <small>
                    {item.source} · v{item.version}
                  </small>
                </td>
                <td title={item.plan_id}>
                  {catalog.plans.find((p) => p.id === item.plan_id)?.name ||
                    item.plan_id ||
                    "No additional ceiling"}
                </td>
                <td>
                  <span
                    className={
                      item.source === "none" || item.disabled
                        ? "status-off"
                        : "status-on"
                    }
                  >
                    {item.source === "none"
                      ? "Unassigned"
                      : item.disabled
                        ? "Disabled"
                        : "Enabled"}
                  </span>
                </td>
                <td>
                  <RowMenu
                    label={`Manage ${organizations.find((o) => o.id === item.organization_id)?.name || item.organization_id}`}
                  >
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
                  </RowMenu>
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
