import { Modal } from "./Modal";
import { Help, More } from "./Help";
import type {
  Plan,
  Binding,
  Versioned,
  Draft,
  Team,
  EntitlementFeature,
} from "./entitlementTypes";

import { EntitlementRightSelector } from "./EntitlementFeatureCatalog";

export function EntitlementPlanEditor({
  error,
  draft,
  rights,
  features,
  busy,
  onChange,
  onSave,
  onCancel,
  onRefresh,
}: {
  error?: string;
  draft: Draft<Plan>;
  rights: string[];
  features?: EntitlementFeature[];
  busy: boolean;
  onChange: (value: Draft<Plan>) => void;
  onSave: () => void;
  onCancel: () => void;
  onRefresh: () => void;
}) {
  return (
    <Modal
      title={draft.existing ? "Edit plan" : "New plan"}
      onClose={onCancel}
      busy={busy}
      help={
        <Help>
          Reviewing version {draft.version}. Refreshing preserves this draft.
        </Help>
      }
    >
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
            Plan ID
            <input
              aria-label="Plan ID"
              required
              maxLength={64}
              pattern="[a-z][a-z0-9_-]*"
              disabled={draft.existing || busy}
              value={draft.value.id}
              onChange={(e) =>
                onChange({
                  ...draft,
                  value: { ...draft.value, id: e.target.value },
                })
              }
            />
          </label>
          <label>
            Plan name
            <input
              aria-label="Plan name"
              required
              maxLength={120}
              disabled={busy}
              value={draft.value.name}
              onChange={(e) =>
                onChange({
                  ...draft,
                  value: { ...draft.value, name: e.target.value },
                })
              }
            />
          </label>
        </div>
        <EntitlementRightSelector
          rights={rights}
          features={features}
          selected={draft.value.rights}
          busy={busy}
          onChange={(rights) =>
            onChange({ ...draft, value: { ...draft.value, rights } })
          }
        />
        <More summary="Plan status">
          <label className="entitlement-checkbox">
            <input
              type="checkbox"
              checked={draft.value.disabled}
              disabled={busy}
              onChange={(e) =>
                onChange({
                  ...draft,
                  value: { ...draft.value, disabled: e.target.checked },
                })
              }
            />
            Disable plan
          </label>
        </More>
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
            Save plan
          </button>
          <button
            className="identity-button"
            type="button"
            onClick={() => onCancel()}
          >
            Cancel plan
          </button>
        </div>
      </form>
    </Modal>
  );
}

export function TeamEntitlementEditor({
  error,
  draft,
  plans,
  teams,
  busy,
  onChange,
  onSave,
  onCancel,
  onRefresh,
}: {
  error?: string;
  draft: Draft<Binding>;
  plans: (Plan & Versioned)[];
  teams: Team[];
  busy: boolean;
  onChange: (value: Draft<Binding>) => void;
  onSave: () => void;
  onCancel: () => void;
  onRefresh: () => void;
}) {
  return (
    <Modal
      title="Assign team plan"
      onClose={onCancel}
      busy={busy}
      help={
        <Help>
          Reviewing version {draft.version}. The active team and administrator
          role are revalidated on save.
        </Help>
      }
    >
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
            Team ID
            <input
              aria-label="Team ID"
              list="entitlement-team-ids"
              required
              maxLength={128}
              disabled={draft.existing || busy}
              value={draft.value.team_id}
              onChange={(e) =>
                onChange({
                  ...draft,
                  value: { ...draft.value, team_id: e.target.value },
                })
              }
            />
            <datalist id="entitlement-team-ids">
              {teams.map((team) => (
                <option key={team.id} value={team.id}>
                  {team.name}
                </option>
              ))}
            </datalist>
          </label>
          <label>
            Assigned plan
            <select
              aria-label="Assigned plan"
              required
              disabled={busy}
              value={draft.value.plan_id}
              onChange={(e) =>
                onChange({
                  ...draft,
                  value: { ...draft.value, plan_id: e.target.value },
                })
              }
            >
              <option value="">Select a plan</option>
              {plans
                .filter((p) => p.source !== "none")
                .map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name} ({p.id}){p.disabled ? " · disabled" : ""}
                  </option>
                ))}
            </select>
          </label>
        </div>
        <More summary="Assignment status">
          <label className="entitlement-checkbox">
            <input
              type="checkbox"
              checked={draft.value.disabled}
              disabled={busy}
              onChange={(e) =>
                onChange({
                  ...draft,
                  value: { ...draft.value, disabled: e.target.checked },
                })
              }
            />
            Disable team assignment
          </label>
        </More>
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
            Save team assignment
          </button>
          <button
            className="identity-button"
            type="button"
            onClick={() => onCancel()}
          >
            Cancel assignment
          </button>
        </div>
      </form>
    </Modal>
  );
}
