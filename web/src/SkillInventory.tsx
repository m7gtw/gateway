import { useAccessColumns } from "./AccessListTools";
import { useTeamNames } from "./teamNames";
import { RowMenu } from "./RowMenu";
import { Help } from "./Help";
import type { SkillPage } from "./skillRegistry";
export function SkillInventory({
  inventory,
  viewer,
  scoped,
  entitlementCeiling,
  loading,
  busy,
  selected,
  onSelect,
  offset,
  onOffset,
}: {
  viewer: string;
  inventory: SkillPage | null;
  scoped: boolean;
  entitlementCeiling: boolean;
  loading: boolean;
  busy: boolean;
  selected: string;
  onSelect: (id: string) => void;
  offset: number;
  onOffset: (offset: number) => void;
}) {
  const columns = useAccessColumns(viewer, "skills", [
    "Owner",
    "Source and draft",
  ]);
  const teamNames = useTeamNames();
  return (
    <section
      className="panel skill-inventory"
      aria-label="Skill inventory"
      data-records
    >
      <header>
        <div className="heading-with-help">
          <h2>
            {!scoped
              ? "Configured skills"
              : "Published skills shared with your teams"}
          </h2>
          <Help>
            {!scoped
              ? "Drafts and publication pointers are distinct. Ownership is stable and grants are explicit."
              : "Only the authorized published revision is visible. Owner membership alone does not grant reading."}
            {scoped &&
              entitlementCeiling &&
              " An authorized team’s plan must also allow skill reading."}
          </Help>
        </div>
        <div className="list-toolbar">
          {columns.menu}
          <span>
            {inventory
              ? `${inventory.total} matching skills`
              : loading
                ? "Loading…"
                : "Inventory unavailable"}
          </span>
        </div>
      </header>

      {inventory && (
        <>
          <div className="identity-list skill-rows">
            {inventory.items.map((entry) => (
              <div className="identity-row" key={entry.id}>
                <div>
                  <button
                    className="identity-link"
                    title={entry.id}
                    aria-current={selected === entry.id || undefined}
                    disabled={busy}
                    onClick={() => onSelect(entry.id)}
                  >
                    {entry.name}
                  </button>
                  <small>{entry.description || entry.id}</small>
                </div>
                <span title={entry.team} hidden={columns.hide(0)}>
                  {teamNames[entry.team] || entry.team}
                </span>
                <span hidden={columns.hide(1)}>
                  {entry.source}
                  {!scoped ? ` · draft ${entry.current_revision}` : ""}
                </span>
                <span
                  className={
                    entry.disabled ||
                    entry.deleted ||
                    entry.published_revision === null
                      ? "status-off"
                      : "status-on"
                  }
                >
                  {entry.disabled
                    ? "Disabled"
                    : entry.deleted
                      ? "Deleted"
                      : entry.published_revision !== null
                        ? `Published revision ${entry.published_revision}`
                        : "Unpublished"}
                </span>
                <RowMenu label={`Manage ${entry.name}`}>
                  <button
                    className="identity-link"
                    disabled={busy}
                    onClick={() => onSelect(entry.id)}
                  >
                    Open skill
                  </button>
                </RowMenu>
              </div>
            ))}
          </div>
          {!inventory.items.length && (
            <p className="table-note">
              No authorized skills match these filters.
            </p>
          )}
          <footer>
            <span>
              Page {Math.floor(offset / 50) + 1} · {inventory.items.length} on
              this page
            </span>
            <div>
              <button
                className="identity-button"
                disabled={!offset || loading || busy}
                onClick={() => onOffset(Math.max(0, offset - 50))}
              >
                Previous skills
              </button>
              <button
                className="identity-button"
                disabled={!inventory.truncated || loading || busy}
                onClick={() => onOffset(offset + 50)}
              >
                Next skills
              </button>
            </div>
          </footer>
        </>
      )}
    </section>
  );
}
