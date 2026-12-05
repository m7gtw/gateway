import { Download } from "lucide-react";
import { time } from "./api";
import { SkillPreview } from "./SkillPreview";
import {
  skillPath,
  skillGuard,
  type SkillDetail,
  type SkillHistory,
  type SkillVersion,
} from "./skillRegistry";
const signatureLabel: Record<string, string> = {
  unsigned: "Unsigned",
  verified: "Signature verified",
  untrusted_key: "Signed by a key that is not trusted",
  invalid: "Signature does not match this revision",
};
export function SkillDetailPanels({
  detail,
  history,
  inspected,
  writable,
  busy,
  scoped,
  onEdit,
  onDownload,
  onInspect,
  onMutate,
}: {
  detail: SkillDetail;
  history: SkillHistory | null;
  inspected: SkillVersion | null;
  writable: boolean;
  busy: boolean;
  scoped: boolean;
  onEdit: () => void;
  onDownload: () => Promise<void>;
  onInspect: (revision: number) => Promise<void>;
  onMutate: (method: string, path: string, body: unknown) => Promise<void>;
}) {
  const shown = inspected?.skill || detail.skill;
  return (
    <>
      <section className="panel skill-lifecycle">
        <header>
          <div>
            <h2>{detail.entry.name}</h2>
            <p>
              Resource v{detail.entry.version} · published{" "}
              {detail.entry.published_revision ?? "none"} ·{" "}
              {detail.entry.owner_active ? "owner active" : "owner inactive"}
            </p>
          </div>
          <button
            className="identity-button"
            disabled={
              busy ||
              detail.entry.disabled ||
              detail.entry.deleted ||
              detail.entry.base_changed ||
              !detail.entry.references_active ||
              (!!detail.signing_required &&
                detail.signature_status !== "verified")
            }
            onClick={() => void onDownload()}
          >
            <Download size={15} />
            Download JSON bundle
          </button>
        </header>
        {detail.signature_status && (
          <p
            className={
              detail.signing_required && detail.signature_status !== "verified"
                ? "error-banner"
                : "muted"
            }
            data-testid="skill-signature-status"
          >
            {signatureLabel[detail.signature_status]}
            {detail.signature_key_id ? ` · key ${detail.signature_key_id}` : ""}
            {detail.signing_required
              ? " · signing is required to publish and download"
              : ""}
          </p>
        )}
        {detail.entry.base_changed && (
          <p className="error-banner">
            The YAML base changed. Review the current definition before saving
            or publishing.
          </p>
        )}
        {writable && (
          <div className="skill-actions">
            <button
              className="primary"
              disabled={busy}
              onClick={() => onEdit()}
            >
              Edit skill draft
            </button>
            <button
              className="identity-button"
              disabled={
                busy ||
                !detail.entry.owner_active ||
                detail.entry.disabled ||
                detail.entry.deleted ||
                detail.entry.base_changed
              }
              onClick={() => {
                if (
                  window.confirm(
                    `Publish revision ${detail.entry.current_revision} with its explicit reader team grants?`,
                  )
                )
                  void onMutate(
                    "POST",
                    `${skillPath(detail.entry.id)}/publish`,
                    {
                      ...skillGuard(detail.entry),
                      revision: detail.entry.current_revision,
                    },
                  ).catch(() => {});
              }}
            >
              Publish current skill revision
            </button>
            <button
              className="identity-button"
              disabled={busy || detail.entry.disabled || detail.entry.deleted}
              onClick={() => {
                if (
                  window.confirm(
                    "Disable this skill and remove publication access? History is retained.",
                  )
                )
                  void onMutate("DELETE", skillPath(detail.entry.id), {
                    ...skillGuard(detail.entry),
                    mode: "disable",
                  }).catch(() => {});
              }}
            >
              Disable skill
            </button>
            <button
              className="identity-button"
              disabled={busy || detail.entry.source !== "console"}
              onClick={() => {
                if (
                  window.confirm(
                    "Revert the override to YAML, or remove the console entry if no YAML definition exists? History is retained.",
                  )
                )
                  void onMutate("DELETE", skillPath(detail.entry.id), {
                    ...skillGuard(detail.entry),
                    mode: "revert",
                  }).catch(() => {});
              }}
            >
              Revert skill override
            </button>
          </div>
        )}
      </section>
      {detail.declared_base && !scoped && (
        <details className="panel skill-declarative">
          <summary>Review declarative YAML base</summary>
          <p className="muted">
            This is the current YAML declaration, separate from the selected
            managed revision. Changing the owner still requires operator review;
            saving never silently moves ownership.
          </p>
          <p className="muted">
            Configuration fingerprint:{" "}
            <code>{detail.entry.current_base_fingerprint}</code>
          </p>
          <SkillPreview
            skill={detail.declared_base}
            hash=""
            revision="Current declarative YAML base"
          />
        </details>
      )}
      {shown && (
        <SkillPreview
          skill={shown}
          hash={inspected?.files_sha256 || detail.files_sha256}
          revision={
            inspected
              ? `Revision ${inspected.revision}`
              : !scoped
                ? `Current draft ${detail.entry.current_revision}`
                : `Published revision ${detail.entry.published_revision}`
          }
        />
      )}
      {history && (
        <section className="panel skill-history">
          <header>
            <h2>Revision history</h2>
            <span>{history.items.length} retained revisions</span>
          </header>
          <div className="skill-history-scroll">
            <table>
              <thead>
                <tr>
                  <th>Revision</th>
                  <th>Source</th>
                  <th>Created</th>
                  <th>Content hash</th>
                  <th>Actions</th>
                </tr>
              </thead>
              <tbody>
                {history.items.map((item) => (
                  <tr key={item.revision}>
                    <td>
                      {item.revision}
                      {detail.entry.published_revision === item.revision
                        ? " · published"
                        : ""}
                    </td>
                    <td>{item.source}</td>
                    <td>
                      {item.created_at
                        ? time(item.created_at)
                        : "YAML declaration"}
                    </td>
                    <td>
                      <code>{item.content_hash}</code>
                    </td>
                    <td>
                      <button
                        className="identity-button"
                        disabled={busy}
                        onClick={() => void onInspect(item.revision)}
                      >
                        Inspect revision {item.revision}
                      </button>
                      {writable && (
                        <button
                          className="identity-button"
                          disabled={
                            busy ||
                            !detail.entry.owner_active ||
                            !detail.entry.references_active ||
                            !detail.entry.references_active ||
                            detail.entry.base_changed ||
                            detail.entry.disabled ||
                            detail.entry.deleted
                          }
                          onClick={() => {
                            if (
                              window.confirm(
                                `Publish retained revision ${item.revision} and its original team grants?`,
                              )
                            )
                              void onMutate(
                                "POST",
                                `${skillPath(detail.entry.id)}/publish`,
                                {
                                  ...skillGuard(detail.entry),
                                  revision: item.revision,
                                },
                              ).catch(() => {});
                          }}
                        >
                          Publish revision {item.revision}
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}
    </>
  );
}
