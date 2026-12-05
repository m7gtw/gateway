import type { SkillPage } from "./skillRegistry";
export function SkillInventory({
  inventory,
  scoped,
  entitlementCeiling,
  loading,
  busy,
  selected,
  onSelect,
  offset,
  onOffset,
}: {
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
  return (
    <section className="panel skill-inventory" aria-label="Skill inventory">
      <header>
        <h2>
          {!scoped
            ? "Configured skills"
            : "Published skills shared with your teams"}
        </h2>
        <span>
          {inventory
            ? `${inventory.total} matching skills`
            : loading
              ? "Loading…"
              : "Inventory unavailable"}
        </span>
      </header>
      <p className="muted">
        {!scoped
          ? "Drafts and publication pointers are distinct. Ownership is stable and grants are explicit."
          : "Only the authorized published revision is visible. Owner membership alone does not grant reading."}
      </p>
      {scoped && entitlementCeiling && (
        <p className="muted" role="note">
          At least one team explicitly granted access must be an active
          membership whose plan allows skill reading. This view does not expose
          plans or grant access.
        </p>
      )}
      {inventory && (
        <>
          <div className="skill-cards">
            {inventory.items.map((entry) => (
              <button
                className={`skill-select ${selected === entry.id ? "is-selected" : ""}`}
                key={entry.id}
                disabled={busy}
                onClick={() => onSelect(entry.id)}
              >
                <strong>{entry.name}</strong>
                <code>{entry.id}</code>
                <span>{entry.description || "No description"}</span>
                <small>
                  Owner: {entry.team} · {entry.source}
                </small>
                <small>
                  {entry.disabled
                    ? "Disabled"
                    : entry.deleted
                      ? "Deleted"
                      : entry.published_revision !== null
                        ? `Published revision ${entry.published_revision}`
                        : "Unpublished"}
                  {!scoped ? ` · draft ${entry.current_revision}` : ""}
                </small>
              </button>
            ))}
          </div>
          {!inventory.items.length && (
            <div>
              <p>No authorized skills match these filters.</p>
              {scoped && (
                <p className="muted">
                  Skills must be published and shared with your teams
                  {entitlementCeiling
                    ? ", with a plan that allows skill reading"
                    : ""}
                  . Contact an administrator if an expected skill is missing.
                </p>
              )}
            </div>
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
