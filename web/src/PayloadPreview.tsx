import { useState } from "react";
import { Help } from "./Help";
import type { ProviderNetwork } from "./api";
import "./payloadPreview.css";

const redacted = "••••";
type SaveBody = {
  model?: object;
  provider?: object;
  secret?: string;
  credential_secrets?: Record<string, string>;
};
type JSONValue =
  | null
  | string
  | number
  | boolean
  | JSONValue[]
  | {
      [key: string]: JSONValue;
    };

function yamlLines(value: JSONValue, indent = ""): string[] {
  if (Array.isArray(value) && value.length) {
    return value.flatMap((item) => {
      const [first, ...rest] = yamlLines(item, indent + "  ");
      return [indent + "- " + first.trimStart(), ...rest];
    });
  }
  if (value && typeof value === "object" && Object.keys(value).length) {
    return Object.entries(value).flatMap(([key, item]) => {
      const name =
        /^[a-zA-Z_][a-zA-Z0-9_-]*$/.test(key) &&
        !/^(true|false|null|yes|no|on|off|y|n)$/i.test(key)
          ? key
          : JSON.stringify(key);
      const lines = yamlLines(item, indent + "  ");
      return item !== null &&
        typeof item === "object" &&
        Object.keys(item).length
        ? [indent + name + ":", ...lines]
        : [indent + name + ": " + lines[0].trimStart()];
    });
  }
  return [indent + JSON.stringify(value)];
}

function previewText(
  body: SaveBody,
  staticCredential: boolean,
  retainedNetwork?: ProviderNetwork | null,
) {
  const secrets = [body.secret, ...Object.values(body.credential_secrets ?? {})]
    .filter((value): value is string => !!value)
    .sort((a, b) => b.length - a.length);
  const provider = body.provider as
    | {
        auth?: { header?: string };
      }
    | undefined;
  const authHeader = provider?.auth?.header?.toLowerCase();
  function redact(name: string, value: unknown) {
    if (typeof value !== "string" || value === "") return value;
    const field = name.toLowerCase().replace(/-/g, "_");
    if (
      name.toLowerCase() === authHeader ||
      /(?:^|_)(?:api_key|apikey|secret|secret_value|password|token|authorization|cookie)$/.test(
        field,
      )
    )
      return redacted;
    let safe = value;
    for (const secret of secrets) {
      if (value === secret) return redacted;
      if (secret.length >= 8) safe = safe.replaceAll(secret, redacted);
    }
    return safe
      .replace(/(\b[a-z][a-z0-9+.-]*:\/\/)[^\s/@]+@/gi, "$1" + redacted + "@")
      .replace(
        /([?&](?:key|api[_-]?key|access_token|token|sig|signature|password|secret)=)[^&#\s]+/gi,
        "$1" + redacted,
      )
      .replace(/\bBearer\s+[A-Za-z0-9._~+\/=-]+/gi, "Bearer " + redacted);
  }
  const api = JSON.stringify(
    {
      ...body,
      ...(body.credential_secrets && {
        credential_secrets: Object.fromEntries(
          Object.keys(body.credential_secrets).map((id) => [id, redacted]),
        ),
      }),
    },
    redact,
    2,
  );
  // Build YAML from the redacted JSON so both panes show the same wire fields.
  const safe = JSON.parse(api) as {
    model?: JSONValue;
    provider?: {
      [key: string]: JSONValue | undefined;
      credentials?: { [key: string]: JSONValue }[];
    };
  };
  if (
    safe.provider &&
    retainedNetwork &&
    !Object.hasOwn(safe.provider, "network")
  ) {
    safe.provider.network = JSON.parse(
      JSON.stringify(retainedNetwork, redact),
    ) as JSONValue;
  }
  const item = safe.provider ?? safe.model ?? {};
  if (safe.provider?.credentials?.length) {
    for (const entry of safe.provider.credentials) entry.api_key_env = redacted;
  } else if (safe.provider && staticCredential) {
    safe.provider.api_key_env = redacted;
  }
  return {
    api,
    yaml: yamlLines({
      [safe.provider ? "providers" : "models"]: [item as JSONValue],
    }).join("\n"),
  };
}

export function PayloadPreview({
  build,
  staticCredential = false,
  retainedNetwork,
}: {
  build: () => SaveBody;
  staticCredential?: boolean;
  retainedNetwork?: ProviderNetwork | null;
}) {
  const [copy, setCopy] = useState("");
  let preview: ReturnType<typeof previewText>;
  try {
    preview = previewText(build(), staticCredential, retainedNetwork);
  } catch (cause) {
    return <p role="status">Preview unavailable. {(cause as Error).message}</p>;
  }
  return (
    <section className="payload-preview" aria-label="Save payload preview">
      {(["api", "yaml"] as const).map((format) => {
        const label =
          format === "api" ? "API request body" : "YAML configuration";
        return (
          <div key={format}>
            <div className="payload-preview-heading">
              <strong>{label}</strong>
              {format === "yaml" && (
                <Help>
                  Replace any masked api_key_env placeholder with the name of
                  your secret environment variable.
                </Help>
              )}
              <button
                className="text-button"
                type="button"
                aria-label={`Copy ${label}`}
                onClick={async () => {
                  try {
                    await navigator.clipboard.writeText(preview[format]);
                    setCopy(`${label} copied.`);
                  } catch {
                    setCopy(
                      "Clipboard unavailable. Select the preview text to copy it.",
                    );
                  }
                }}
              >
                Copy
              </button>
            </div>
            <pre aria-label={label}>
              <code>{preview[format]}</code>
            </pre>
          </div>
        );
      })}
      {copy && <span role="status">{copy}</span>}
    </section>
  );
}
