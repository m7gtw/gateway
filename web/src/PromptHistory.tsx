import type {
  PromptEntry,
  PromptRevision,
  PromptVersion,
} from "./promptRegistry";
export function PromptHistory({
  entry,
  versions,
  inspected,
  writable,
  busy,
  onInspect,
  onPublish,
  delegatedPublication = false,
  labels = [],
}: {
  entry: PromptEntry;
  versions: PromptRevision[];
  inspected: PromptVersion | null;
  writable: boolean;
  busy: boolean;
  onInspect: (revision: number) => void;
  onPublish: (revision: number) => void;
  delegatedPublication?: boolean;
  // The labels pointing at each revision.
  labels?: { label: string; revision: number }[];
}) {
  return (
    <section className="panel prompt-history" aria-label="Prompt history">
      <header>
        <h2>Immutable revision history</h2>
        <span>{entry.revision_count} / 100 revisions</span>
      </header>
      <p>
        {delegatedPublication
          ? "Inspect an authorized revision. Publishing requires the current explicit owner-team publication action, feature and plan rights."
          : "Inspect an authorized revision. Publishing requires a global administrator."}
      </p>
      {!versions.length ? (
        <p>
          No persisted revisions. Publishing the reviewed YAML draft creates
          revision 1.
        </p>
      ) : (
        <ul>
          {versions.map((item) => (
            <li key={item.revision}>
              <div>
                <strong>Revision {item.revision}</strong>
                {labels.some((l) => l.revision === item.revision) && (
                  <span className="prompt-label-pills">
                    {labels
                      .filter((l) => l.revision === item.revision)
                      .map((l) => (
                        <span key={l.label} className="prompt-label-pill">
                          {l.label}
                        </span>
                      ))}
                  </span>
                )}
                <small>
                  {item.source} · {new Date(item.created_at).toLocaleString()}
                </small>
                <small>
                  {item.actor
                    ? `${item.actor} · request ${item.request_id || "unavailable"}`
                    : "Administrative actor metadata is not included in this view."}
                </small>
                <code>{item.content_hash}</code>
              </div>
              <button
                className="identity-button"
                disabled={busy}
                onClick={() => onInspect(item.revision)}
              >
                Inspect revision {item.revision}
              </button>
            </li>
          ))}
        </ul>
      )}
      {inspected && (
        <div className="prompt-inspected">
          <h3>Reviewed revision {inspected.revision}</h3>
          <pre>{JSON.stringify(inspected.prompt, null, 2)}</pre>
          {writable && (
            <button
              className="identity-button"
              disabled={
                busy ||
                !entry.owner_active ||
                entry.base_changed ||
                inspected.prompt.disabled ||
                inspected.base_fingerprint !== entry.base_fingerprint
              }
              onClick={() => onPublish(inspected.revision)}
            >
              Publish reviewed revision {inspected.revision}
            </button>
          )}
        </div>
      )}
    </section>
  );
}
