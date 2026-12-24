import { Modal } from "./Modal";
import { Help, More } from "./Help";
import { useState } from "react";
import { Plus, Trash2 } from "lucide-react";
import { skillError, type SkillDefinition } from "./skillRegistry";
export function SkillEditor({
  initial,
  existing,
  busy,
  onSave,
  onCancel,
  title,
  intro,
  saveLabel,
}: {
  initial: SkillDefinition;
  existing: boolean;
  busy: boolean;
  onSave: (skill: SkillDefinition) => Promise<void>;
  onCancel: () => void;
  title?: string;
  intro?: string;
  saveLabel?: string;
}) {
  const [value, setValue] = useState<SkillDefinition>(() =>
    structuredClone(initial),
  );
  const [grants, setGrants] = useState(initial.allowed_teams.join("\n"));
  const [source, setSource] = useState(initial.provenance?.source_url || "");
  const [commit, setCommit] = useState(initial.provenance?.immutable_ref || "");
  const [signer, setSigner] = useState(initial.signature?.key_id || "");
  const [signature, setSignature] = useState(initial.signature?.value || "");
  const [error, setError] = useState("");
  function field<K extends keyof SkillDefinition>(
    key: K,
    next: SkillDefinition[K],
  ) {
    setValue((old) => ({ ...old, [key]: next }));
  }
  async function submit() {
    const skill: SkillDefinition = {
      ...value,
      published: false,
      allowed_teams: grants
        .split(/[\n,]/)
        .map((v) => v.trim())
        .filter(Boolean),
    };
    delete skill.provenance;
    if (source || commit)
      skill.provenance = { source_url: source, immutable_ref: commit };
    delete skill.signature;
    if (signer || signature)
      skill.signature = { key_id: signer.trim(), value: signature.trim() };
    const invalid = skillError(skill);
    if (invalid) {
      setError(invalid);
      return;
    }
    try {
      setError("");
      await onSave(skill);
    } catch (cause) {
      setError((cause as Error).message);
    }
  }
  return (
    <Modal
      title={title || (existing ? "Edit skill draft" : "Create skill draft")}
      onClose={onCancel}
      busy={busy}
      help={
        <Help>
          <span className="help-paragraph">
            {intro ||
              "Saving creates a revision. Publication is a separate reviewed action."}
          </span>
          <span className="help-paragraph">
            Provenance is an operator declaration. The gateway computes content
            hashes; it does not fetch or verify the remote repository.
          </span>
          <span className="help-paragraph">
            Optional. A signature covers the ID, name, description and files;
            changing any of them needs a new signature. With signing required,
            only verified revisions can be published and downloaded.
          </span>
        </Help>
      }
    >
      <div className="skill-editor">
        <div className="skill-fields">
          <label>
            Skill ID
            <input
              aria-label="Skill ID"
              value={value.id}
              disabled={existing || busy}
              maxLength={64}
              onChange={(e) => field("id", e.target.value)}
              placeholder="review-request"
            />
          </label>
          <label>
            Owner team ID
            <input
              aria-label="Skill owner team ID"
              value={value.team}
              disabled={existing || busy}
              maxLength={64}
              onChange={(e) => field("team", e.target.value)}
              placeholder="team_…"
            />
          </label>
          <label>
            Name
            <input
              aria-label="Skill name"
              value={value.name}
              disabled={busy}
              maxLength={128}
              onChange={(e) => field("name", e.target.value)}
            />
          </label>
        </div>
        <div className="skill-files-heading">
          <h3>
            Text files{" "}
            <Help>
              Include SKILL.md. Up to 32 files, 16 KiB per file and 128 KiB
              total.
            </Help>
          </h3>
          <button
            className="identity-button"
            disabled={busy || value.files.length >= 32}
            onClick={() =>
              field("files", [...value.files, { path: "", content: "" }])
            }
          >
            <Plus size={15} />
            Add text file
          </button>
        </div>
        {value.files.map((file, index) => (
          <fieldset className="skill-file-editor" key={index}>
            <legend>File {index + 1}</legend>
            <div>
              <label>
                Relative file path
                <input
                  aria-label={`Skill file ${index + 1} path`}
                  value={file.path}
                  disabled={busy}
                  maxLength={128}
                  onChange={(e) =>
                    field(
                      "files",
                      value.files.map((f, i) =>
                        i === index ? { ...f, path: e.target.value } : f,
                      ),
                    )
                  }
                />
              </label>
              <button
                className="identity-button"
                aria-label={`Remove skill file ${index + 1}`}
                disabled={busy || value.files.length === 1}
                onClick={() =>
                  field(
                    "files",
                    value.files.filter((_, i) => i !== index),
                  )
                }
              >
                <Trash2 size={15} />
                Remove
              </button>
            </div>
            <label>
              Plain text content
              <textarea
                aria-label={`Skill file ${index + 1} content`}
                value={file.content}
                disabled={busy}
                rows={12}
                spellCheck={false}
                onChange={(e) =>
                  field(
                    "files",
                    value.files.map((f, i) =>
                      i === index ? { ...f, content: e.target.value } : f,
                    ),
                  )
                }
              />
            </label>
          </fieldset>
        ))}
        <More summary="Description, reader grants and signing">
          <div className="skill-fields">
            <label className="skill-wide">
              Description
              <textarea
                aria-label="Skill description"
                value={value.description || ""}
                disabled={busy}
                maxLength={2048}
                rows={3}
                onChange={(e) => field("description", e.target.value)}
              />
            </label>
            <div className="field-with-help">
              <label className="skill-wide">
                Explicit reader team grants
                <textarea
                  aria-label="Skill reader team IDs"
                  value={grants}
                  disabled={busy}
                  rows={3}
                  onChange={(e) => setGrants(e.target.value)}
                  placeholder="One existing team ID per line. Empty denies scoped readers."
                />
              </label>
              <Help>
                Up to 20 teams. The owner does not receive access automatically.
              </Help>
            </div>
            <label>
              Provenance source URL
              <input
                aria-label="Skill source URL"
                type="url"
                value={source}
                disabled={busy}
                onChange={(e) => setSource(e.target.value)}
                placeholder="https://example.org/repository"
              />
            </label>
            <label>
              Immutable source reference
              <input
                aria-label="Skill immutable reference"
                value={commit}
                disabled={busy}
                onChange={(e) => setCommit(e.target.value)}
                placeholder="40 or 64 lowercase hexadecimal characters"
              />
            </label>
            <label>
              Publisher key ID
              <input
                aria-label="Skill signature key ID"
                value={signer}
                disabled={busy}
                maxLength={64}
                onChange={(e) => setSigner(e.target.value)}
                placeholder="publisher-1"
              />
            </label>
            <label>
              Signature
              <input
                aria-label="Skill signature"
                value={signature}
                disabled={busy}
                maxLength={88}
                spellCheck={false}
                onChange={(e) => setSignature(e.target.value)}
                placeholder="Base64 Ed25519 signature from skillsign"
              />
            </label>
          </div>
          <label className="skill-checkbox">
            <input
              type="checkbox"
              checked={value.disabled}
              disabled={busy}
              onChange={(e) => field("disabled", e.target.checked)}
            />
            Disabled draft
          </label>
        </More>
        {error && (
          <p role="alert" className="error-banner">
            {error}
          </p>
        )}
        <footer>
          <span>
            Only text is stored. HTML, scripts and instructions are never
            executed by this console.
          </span>
          <button
            className="primary"
            disabled={busy}
            onClick={() => void submit()}
          >
            {busy ? "Saving…" : saveLabel || "Save draft revision"}
          </button>
        </footer>
      </div>
    </Modal>
  );
}
