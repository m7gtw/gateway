import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api } from "./api";
import { isPromptVersion } from "./promptReadGuards";
import {
  promptGuard,
  promptPath,
  promptRenderBody,
  type PromptEntry,
  type PromptMessage,
  type PromptDefinition,
  type PromptVersion,
} from "./promptRegistry";
export function PromptRenderer({
  entry,
  csrf,
  enabled,
  typedEnabled,
}: {
  entry: PromptEntry;
  csrf: string;
  enabled: boolean;
  typedEnabled: boolean;
}) {
  const [profile, setProfile] = useState<
    PromptDefinition["schema_profile"] | null
  >(null);
  const [variables, setVariables] = useState("{}");
  const [result, setResult] = useState<{
    revision: number;
    messages: PromptMessage[];
  } | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const request = useRef<AbortController | null>(null);
  useEffect(() => {
    request.current?.abort();
    setBusy(false);
    setResult(null);
    setError("");
    setVariables("{}");
    setProfile(null);
    if (
      !enabled ||
      entry.published_revision === null ||
      !entry.owner_active ||
      entry.disabled ||
      entry.deleted ||
      entry.base_changed
    )
      return;
    const controller = new AbortController();
    request.current = controller;
    void api<PromptVersion>(
      promptPath(entry.id, entry.team, `/versions/${entry.published_revision}`),
      { signal: controller.signal },
    )
      .then((value) => {
        if (controller.signal.aborted) return;
        if (
          !isPromptVersion(
            value,
            entry.id,
            entry.team,
            entry.published_revision!,
          )
        )
          throw new Error("Published prompt profile unavailable.");
        if (value.prompt.schema_profile === "json_schema_v1" && !typedEnabled)
          throw new Error("The prompt_json_schema feature is disabled.");
        setProfile(value.prompt.schema_profile);
      })
      .catch((cause) => {
        if (!controller.signal.aborted) setError(cause.message);
      });
    return () => controller.abort();
  }, [
    entry.id,
    entry.team,
    entry.version,
    entry.published_revision,
    entry.owner_active,
    entry.disabled,
    entry.deleted,
    entry.base_changed,
    enabled,
    typedEnabled,
  ]);
  useEffect(() => () => request.current?.abort(), []);
  const available =
    enabled &&
    profile !== null &&
    entry.published_revision !== null &&
    entry.owner_active &&
    !entry.disabled &&
    !entry.deleted &&
    !entry.base_changed;
  return (
    <section
      className="panel prompt-renderer"
      aria-label="Local prompt preview"
    >
      <h2 aria-label="Local published preview">
        Local published preview
        <Help>
          This renders text inside the gateway. It sends no inference request.
          Values and rendered messages are not persisted.
        </Help>
      </h2>

      {!available ? (
        <p>
          {enabled
            ? "Publish an enabled revision with an active owner and current YAML base before previewing."
            : "The prompt_render feature is disabled."}
        </p>
      ) : (
        <form
          onSubmit={(event) => {
            event.preventDefault();
            setError("");
            setResult(null);
            let body: string;
            try {
              body = promptRenderBody(promptGuard(entry), variables, profile!);
            } catch (cause) {
              setError((cause as Error).message);
              return;
            }
            request.current?.abort();
            const controller = new AbortController();
            request.current = controller;
            setBusy(true);
            void api<{ revision: number; messages: PromptMessage[] }>(
              promptPath(entry.id, entry.team, "/render"),
              {
                method: "POST",
                signal: controller.signal,
                body,
              },
              csrf,
            )
              .then((value) => {
                if (!controller.signal.aborted) setResult(value);
              })
              .catch((cause) => {
                if (!controller.signal.aborted) setError(cause.message);
              })
              .finally(() => {
                if (!controller.signal.aborted) setBusy(false);
              });
          }}
        >
          <label>
            Preview variables JSON · {profile}
            <textarea
              rows={5}
              value={variables}
              onChange={(e) => setVariables(e.target.value)}
              spellCheck={false}
              maxLength={131072}
            />
          </label>
          <button className="primary" disabled={busy} type="submit">
            {busy ? "Rendering…" : "Render published prompt"}
          </button>
        </form>
      )}
      {error && (
        <p role="alert" className="insight-error">
          {error}
        </p>
      )}
      {result && (
        <div className="prompt-preview-result">
          <h3>Rendered revision {result.revision}</h3>
          {result.messages.map((message, i) => (
            <div key={i}>
              <strong>{message.role}</strong>
              <pre>{message.content}</pre>
            </div>
          ))}
        </div>
      )}
    </section>
  );
}
