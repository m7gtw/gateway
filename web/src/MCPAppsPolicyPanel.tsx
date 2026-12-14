import { useEffect, useState } from "react";
import { api, can, type Config } from "./api";
import "./mcpExecution.css";

// The MCP Apps content policy (mcp_execution.apps) at run time: the YAML
// block, overridden here as a whole and applied from the next request,
// with the source of each value.

type AppsPolicy = {
  max_resource_bytes: number;
  allowed_domains: string[];
  permissions: "strip" | "pass";
  composed_app_only_tools: "refuse" | "allow";
};
type AppsSettings = {
  version: number;
  apps: AppsPolicy;
  override: AppsPolicy | null;
  sources: Record<string, string>;
};

function Source({ of }: { of?: string }) {
  return of ? <small className="mcp-execution-note"> ({of})</small> : null;
}

export function MCPAppsPolicyPanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [settings, setSettings] = useState<AppsSettings | null>(null);
  const [draft, setDraft] = useState<AppsPolicy | null>(null);
  const [domains, setDomains] = useState("");
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [reload, setReload] = useState(0);
  const editable = can(config, "features:manage");
  useEffect(() => {
    const controller = new AbortController();
    api<AppsSettings>("/mcp/apps/settings", { signal: controller.signal })
      .then((s) => {
        setSettings(s);
        setDraft(structuredClone(s.apps));
        setDomains(s.apps.allowed_domains.join("\n"));
      })
      .catch((e: Error) => {
        if (!controller.signal.aborted) setMessage(e.message);
      });
    return () => controller.abort();
  }, [reload]);
  if (!settings || !draft)
    return message ? (
      <p className="error-banner" role="alert">
        {message}
      </p>
    ) : null;
  const save = (revert: boolean) => {
    setBusy(true);
    setMessage("");
    const apps = {
      ...draft,
      allowed_domains: domains
        .split("\n")
        .map((d) => d.trim())
        .filter(Boolean),
    };
    api<void>(
      "/mcp/apps/settings",
      {
        method: revert ? "DELETE" : "PUT",
        body: JSON.stringify(
          revert
            ? { version: settings.version }
            : { version: settings.version, apps },
        ),
      },
      csrf,
    )
      .then(() => {
        setMessage(
          revert
            ? "Reverted to the YAML mcp_execution.apps block."
            : "Saved; applies from the next request.",
        );
        setReload((n) => n + 1);
      })
      .catch((e: Error & { status?: number }) => {
        if (e.status !== 409) return setMessage(e.message);
        // Another change was saved first: the form shows it, never the
        // version this edit started from.
        setMessage(
          "The policy was changed elsewhere; the current settings are loaded. Review them and save again.",
        );
        setReload((n) => n + 1);
      })
      .finally(() => setBusy(false));
  };
  return (
    <form
      className="panel mcp-apps-policy"
      aria-label="MCP Apps content policy"
      onSubmit={(e) => {
        e.preventDefault();
        save(false);
      }}
    >
      <fieldset disabled={!editable || busy}>
        <legend>
          MCP Apps content policy{" "}
          <small>
            (
            {settings.override
              ? "console override"
              : "YAML mcp_execution.apps block"}
            ; applies from the next request)
          </small>
        </legend>
        <label>
          Largest document (bytes)
          <Source of={settings.sources.max_resource_bytes} />
          <input
            type="number"
            min={1024}
            max={2097152}
            value={draft.max_resource_bytes}
            onChange={(e) =>
              setDraft({ ...draft, max_resource_bytes: Number(e.target.value) })
            }
          />
        </label>
        <label>
          Allowed domains, one origin per line
          <Source of={settings.sources.allowed_domains} />
          <textarea
            rows={3}
            value={domains}
            onChange={(e) => setDomains(e.target.value)}
          />
        </label>
        <label>
          Browser permissions
          <Source of={settings.sources.permissions} />
          <select
            value={draft.permissions}
            onChange={(e) =>
              setDraft({
                ...draft,
                permissions: e.target.value as AppsPolicy["permissions"],
              })
            }
          >
            <option value="strip">strip</option>
            <option value="pass">pass</option>
          </select>
        </label>
        <label>
          App-only tools on /v1/mcp
          <Source of={settings.sources.composed_app_only_tools} />
          <select
            value={draft.composed_app_only_tools}
            onChange={(e) =>
              setDraft({
                ...draft,
                composed_app_only_tools: e.target
                  .value as AppsPolicy["composed_app_only_tools"],
              })
            }
          >
            <option value="refuse">refuse</option>
            <option value="allow">allow</option>
          </select>
        </label>
        <button type="submit">Save policy</button>
        {settings.override && (
          <button
            type="button"
            className="secondary"
            onClick={() => save(true)}
          >
            Revert to YAML
          </button>
        )}
      </fieldset>
      {!editable && (
        <p className="mcp-execution-note">
          Changing the policy needs features:manage.
        </p>
      )}
      {message && (
        <p className="mcp-execution-note" role="status">
          {message}
        </p>
      )}
    </form>
  );
}
