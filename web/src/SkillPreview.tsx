import { useEffect, useState } from "react";
import { type SkillDefinition } from "./skillRegistry";
export function SkillPreview({
  skill,
  hash,
  revision,
}: {
  skill: SkillDefinition;
  hash: string;
  revision: string;
}) {
  const [path, setPath] = useState("SKILL.md");
  useEffect(() => setPath("SKILL.md"), [skill]);
  const file = skill.files.find((file) => file.path === path) || skill.files[0];
  return (
    <section className="panel skill-preview">
      <header>
        <div>
          <h2>Text bundle preview</h2>
          <p>{revision} · escaped plain text · no execution</p>
        </div>
        <label>
          File
          <select
            aria-label="Preview skill file"
            value={file?.path || ""}
            onChange={(e) => setPath(e.target.value)}
          >
            {skill.files.map((file) => (
              <option key={file.path} value={file.path}>
                {file.path}
              </option>
            ))}
          </select>
        </label>
      </header>
      <dl className="skill-metadata">
        <div>
          <dt>Owner team</dt>
          <dd>{skill.team}</dd>
        </div>
        <div>
          <dt>Explicit team grants</dt>
          <dd>
            {skill.allowed_teams.join(", ") || "None · scoped reading denied"}
          </dd>
        </div>
        <div>
          <dt>Files SHA-256</dt>
          <dd>
            <code>{hash || "Not reported"}</code>
          </dd>
        </div>
        {skill.provenance && (
          <>
            <div>
              <dt>Declared source</dt>
              <dd>{skill.provenance.source_url}</dd>
            </div>
            <div>
              <dt>Immutable reference</dt>
              <dd>
                <code>{skill.provenance.immutable_ref}</code>
              </dd>
            </div>
          </>
        )}
      </dl>
      <pre aria-label={`Plain text ${file?.path || "file"}`}>
        <code>{file?.content || "Empty text file"}</code>
      </pre>
    </section>
  );
}
