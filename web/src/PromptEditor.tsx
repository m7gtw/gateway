import { Modal } from "./Modal";
import { useTeamNames } from "./teamNames";
import { Help, More } from "./Help";
import { rawPromptObject } from "./promptRegistry";
import { useEffect, useState } from "react";
import type { PromptDefinition } from "./promptRegistry";
export function PromptEditor({
  prompt,
  existing,
  busy,
  writable,
  onSave,
  onCancel,
  typedEnabled,
  ownerTeams,
  draftOnly = false,
  rolesEnabled = false,
}: {
  prompt: PromptDefinition;
  existing: boolean;
  busy: boolean;
  writable: boolean;
  onSave: (prompt: PromptDefinition, schemaJSON?: string) => Promise<void>;
  onCancel: () => void;
  typedEnabled: boolean;
  ownerTeams?: string[];
  draftOnly?: boolean;
  // prompt_tracking: mark what each variable holds.
  rolesEnabled?: boolean;
}) {
  const teamNames = useTeamNames();
  const [draft, setDraft] = useState(prompt);
  const [messages, setMessages] = useState(
    JSON.stringify(prompt.messages, null, 2),
  );
  const [variables, setVariables] = useState(
    JSON.stringify(prompt.variables ?? {}, null, 2),
  );
  const [schema, setSchema] = useState(
    JSON.stringify(
      prompt.input_schema ?? {
        type: "object",
        properties: { input: { type: "string" } },
        required: ["input"],
        additionalProperties: false,
      },
      null,
      2,
    ),
  );
  const [roles, setRoles] = useState(
    prompt.variable_roles && Object.keys(prompt.variable_roles).length
      ? JSON.stringify(prompt.variable_roles, null, 2)
      : "",
  );
  const [error, setError] = useState("");
  useEffect(() => {
    if (!writable || !typedEnabled) {
      setSchema("{}");
      setError("");
    }
  }, [writable, typedEnabled]);
  return (
    <Modal
      title={
        existing
          ? writable
            ? "Edit prompt draft"
            : "View prompt draft"
          : "New prompt"
      }
      onClose={onCancel}
      busy={busy}
      wide
      help={
        <Help>
          Saving creates an immutable draft revision. Publication is a separate
          action. Never put credentials in a template. Use {"{{name}}"}{" "}
          placeholders. Values are inserted once as literal text. The text
          profile supports required, min_length, max_length and enum. Typed JSON
          uses the closed object schema; validation and safe-number checks run
          on the gateway before saving.
        </Help>
      }
    >
      <form
        className="prompt-editor"
        onSubmit={(event) => {
          event.preventDefault();
          setError("");
          try {
            const next: PromptDefinition = {
              ...draft,
              messages: JSON.parse(messages),
              variables:
                draft.schema_profile === "flat_strings_v1"
                  ? JSON.parse(variables)
                  : {},
            };
            // An empty roles field leaves the definition without roles, so its
            // content hash stays the one of before.
            if (roles.trim()) next.variable_roles = JSON.parse(roles);
            else delete next.variable_roles;
            if (next.schema_profile === "json_schema_v1") {
              if (!typedEnabled) throw new Error();
              rawPromptObject(schema, true);
            }
            void onSave(
              next,
              next.schema_profile === "json_schema_v1" ? schema : undefined,
            ).catch((cause) => setError(cause.message));
          } catch {
            setError("Messages and variable schema must contain valid JSON.");
          }
        }}
      >
        <fieldset
          disabled={
            busy ||
            !writable ||
            (draft.schema_profile === "json_schema_v1" && !typedEnabled)
          }
        >
          <label>
            Schema profile
            <select
              value={draft.schema_profile}
              disabled={
                !typedEnabled && draft.schema_profile !== "flat_strings_v1"
              }
              onChange={(e) => {
                setDraft({
                  ...draft,
                  schema_profile: e.target
                    .value as PromptDefinition["schema_profile"],
                });
                setSchema(
                  JSON.stringify(
                    {
                      type: "object",
                      properties: { input: { type: "string" } },
                      required: ["input"],
                      additionalProperties: false,
                    },
                    null,
                    2,
                  ),
                );
                setVariables(
                  JSON.stringify(
                    { input: { required: true, max_length: 8192 } },
                    null,
                    2,
                  ),
                );
                setError("");
              }}
            >
              <option value="flat_strings_v1">Text variables · v1</option>
              {(typedEnabled || draft.schema_profile === "json_schema_v1") && (
                <option value="json_schema_v1">Typed JSON Schema · v1</option>
              )}
            </select>
          </label>
          {!typedEnabled && draft.schema_profile === "json_schema_v1" && (
            <p>Typed schema is disabled. This draft is read only.</p>
          )}
          <div className="prompt-fields">
            <label>
              Prompt ID
              <input
                value={draft.id}
                required
                maxLength={64}
                disabled={existing}
                onChange={(e) => setDraft({ ...draft, id: e.target.value })}
                autoComplete="off"
              />
            </label>
            <label>
              Owner team ID
              {ownerTeams && !existing ? (
                <select
                  value={draft.team}
                  required
                  onChange={(e) => setDraft({ ...draft, team: e.target.value })}
                >
                  <option value="">Choose an admitted owner team</option>
                  {ownerTeams.map((id) => (
                    <option key={id} value={id}>
                      {teamNames[id] || id}
                    </option>
                  ))}
                </select>
              ) : (
                <input
                  value={draft.team}
                  required
                  maxLength={128}
                  disabled={existing}
                  onChange={(e) => setDraft({ ...draft, team: e.target.value })}
                  placeholder="Existing active team ID"
                  autoComplete="off"
                />
              )}
            </label>
            <label>
              Name
              <input
                value={draft.name}
                required
                maxLength={128}
                onChange={(e) => setDraft({ ...draft, name: e.target.value })}
              />
            </label>
          </div>
          {!draftOnly && (
            <label className="prompt-check">
              <input
                type="checkbox"
                checked={draft.disabled}
                onChange={(e) =>
                  setDraft({ ...draft, disabled: e.target.checked })
                }
              />{" "}
              Disable this revision
            </label>
          )}
          <label>
            Messages JSON
            <textarea
              rows={10}
              value={messages}
              onChange={(e) => setMessages(e.target.value)}
              spellCheck={false}
            />
          </label>
          <label>
            {draft.schema_profile === "json_schema_v1"
              ? "Input schema JSON"
              : "Variable schema JSON"}
            <textarea
              rows={8}
              value={
                draft.schema_profile === "json_schema_v1" ? schema : variables
              }
              onChange={(e) =>
                draft.schema_profile === "json_schema_v1"
                  ? setSchema(e.target.value)
                  : setVariables(e.target.value)
              }
              spellCheck={false}
            />
          </label>
          <More summary="Template metadata">
            <label>
              Description
              <input
                value={draft.description}
                maxLength={2048}
                onChange={(e) =>
                  setDraft({ ...draft, description: e.target.value })
                }
              />
            </label>
            {(rolesEnabled || roles) && (
              <label>
                Variable roles JSON (optional)
                <textarea
                  rows={3}
                  value={roles}
                  placeholder={'{"question": "query", "context": "context"}'}
                  onChange={(e) => setRoles(e.target.value)}
                  spellCheck={false}
                />
              </label>
            )}
          </More>

          {writable && (
            <button className="primary" type="submit">
              {busy ? "Saving…" : "Save draft revision"}
            </button>
          )}
        </fieldset>
        {error && (
          <p role="alert" className="insight-error">
            {error}
          </p>
        )}
      </form>
    </Modal>
  );
}
