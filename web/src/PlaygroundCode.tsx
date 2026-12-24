import { useState } from "react";
import { Check, Copy } from "lucide-react";
import { pythonLiteral } from "./playgroundParameters";
import { realtimeSnippet } from "./playgroundRealtimeCode";
import { dialects, messagesVersion, type Dialect } from "./playgroundDialects";
import {
  decisionBody,
  decisionFormats,
  decisionHeaders,
  type DecisionFormat,
  type DecisionMedia,
  type DecisionQuestion,
} from "./playgroundDecisionClient";

type Language = "curl" | "python" | "typescript";

export function shellQuoted(text: string): string {
  return text.replace(/'/g, "'\\''");
}

type HTTPCodeRequest = {
  url: string;
  body: Record<string, unknown>;
  headers?: Record<string, string>;
  file?: boolean;
  audio?: string;
  idempotent?: boolean;
};

function httpSnippet(
  language: Language,
  { url, body, headers, file, audio, idempotent }: HTTPCodeRequest,
) {
  const output = audio ? `speech.${audio}` : "";
  if (language === "curl")
    return [
      `curl '${shellQuoted(url)}' \\`,
      '  -H "Authorization: Bearer $GATEWAY_KEY" \\',
      ...(idempotent
        ? ['  -H "Idempotency-Key: $(openssl rand -hex 16)" \\']
        : []),
      ...Object.entries(headers ?? {}).map(
        ([key, value]) => `  -H '${shellQuoted(key + ": " + value)}' \\`,
      ),
      ...(file
        ? [
            `  --form-string 'model=${shellQuoted(String(body.model))}' \\`,
            "  -F 'file=@audio.wav'",
          ]
        : [
            '  -H "Content-Type: application/json" \\',
            `  ${output ? `-o ${output} ` : ""}-d @- <<'JSON'`,
            JSON.stringify(body, null, 2),
            "JSON",
          ]),
    ].join("\n");
  if (language === "python") {
    const extra = Object.entries(headers ?? {})
      .map(
        ([key, value]) => `, ${JSON.stringify(key)}: ${JSON.stringify(value)}`,
      )
      .join("");
    return [
      "import os",
      "import requests",
      ...(idempotent ? ["from uuid import uuid4"] : []),
      ...(file ? ['with open("audio.wav", "rb") as audio:'] : []),
      ...[
        "response = requests.post(",
        `    ${JSON.stringify(url)},`,
        `    headers={"Authorization": "Bearer " + os.environ["GATEWAY_KEY"]${extra}${idempotent ? ', "Idempotency-Key": uuid4().hex' : ""}},`,
        ...(file
          ? [
              `    data=${pythonLiteral(body, 4)},`,
              '    files={"file": audio},',
            ]
          : [`    json=${pythonLiteral(body, 4)},`]),
        "    timeout=120,",
        ")",
      ].map((line) => (file ? "    " + line : line)),
      "response.raise_for_status()",
      ...(output
        ? [
            `with open("${output}", "wb") as output:`,
            "    output.write(response.content)",
          ]
        : ["print(response.text)"]),
    ].join("\n");
  }
  return [
    ...(file ? ['import { readFile } from "node:fs/promises";'] : []),
    ...(output ? ['import { writeFile } from "node:fs/promises";'] : []),
    ...(file
      ? [
          "const form = new FormData();",
          `form.set("model", ${JSON.stringify(body.model)});`,
          'form.set("file", new Blob([await readFile("audio.wav")], { type: "audio/wav" }), "audio.wav");',
        ]
      : []),
    `const response = await fetch(${JSON.stringify(url)}, {`,
    '  method: "POST",',
    "  headers: {",
    "    Authorization: `Bearer ${process.env.GATEWAY_KEY}`,",
    ...(idempotent ? ['    "Idempotency-Key": crypto.randomUUID(),'] : []),
    ...Object.entries(headers ?? {}).map(
      ([key, value]) => `    ${JSON.stringify(key)}: ${JSON.stringify(value)},`,
    ),
    ...(file ? [] : ['    "Content-Type": "application/json",']),
    "  },",
    file
      ? "  body: form,"
      : `  body: JSON.stringify(${JSON.stringify(body, null, 2)}),`,
    "});",
    "if (!response.ok) throw new Error(`HTTP ${response.status}`);",
    output
      ? `await writeFile("${output}", Buffer.from(await response.arrayBuffer()));`
      : "console.log(await response.text());",
  ].join("\n");
}

export type ChatCodeRequest = {
  baseURL: string;
  model: string;
  prompt: string;
  dialect?: Dialect;
};

function playgroundSnippet(language: Language, request: ChatCodeRequest) {
  const { baseURL, model, dialect = "chat" } = request;
  const prompt = request.prompt || "Hello";
  const origin = baseURL.replace(/\/v1$/, "");
  const path = dialects.find((entry) => entry.id === dialect)!.path;
  const anthropic = dialect === "messages";
  const messages = [{ role: "user", content: prompt }];
  const body =
    dialect === "responses"
      ? { model, input: prompt, store: false }
      : anthropic
        ? { model, messages, max_tokens: 128 }
        : { model, messages };
  if (language === "curl")
    return httpSnippet(language, {
      url: origin + path,
      body,
      headers: anthropic ? { "anthropic-version": messagesVersion } : undefined,
    });

  const method =
    dialect === "responses"
      ? "responses"
      : anthropic
        ? "messages"
        : "chat.completions";
  if (language === "python")
    return [
      "import os",
      anthropic
        ? "from anthropic import Anthropic"
        : "from openai import OpenAI",
      anthropic
        ? `client = Anthropic(base_url=${JSON.stringify(origin)}, auth_token=os.environ["GATEWAY_KEY"])`
        : `client = OpenAI(base_url=${JSON.stringify(baseURL)}, api_key=os.environ["GATEWAY_KEY"])`,
      `response = client.${method}.create(`,
      ...Object.entries(body).map(
        ([key, value]) => `    ${key}=${pythonLiteral(value, 4)},`,
      ),
      ")",
      "print(response)",
    ].join("\n");

  return [
    anthropic
      ? 'import Anthropic from "@anthropic-ai/sdk";'
      : 'import OpenAI from "openai";',
    anthropic
      ? `const client = new Anthropic({ baseURL: ${JSON.stringify(origin)}, authToken: process.env.GATEWAY_KEY });`
      : `const client = new OpenAI({ baseURL: ${JSON.stringify(baseURL)}, apiKey: process.env.GATEWAY_KEY });`,
    `const response = await client.${method}.create(${JSON.stringify(body, null, 2)});`,
    "console.log(response);",
  ].join("\n");
}

function decisionSnippet(
  language: Language,
  request: {
    origin: string;
    format: DecisionFormat;
    model: string;
    input: string;
    questions: DecisionQuestion[];
    image: string | DecisionMedia[];
  },
) {
  const { format, model, input, questions, image } = request;
  return httpSnippet(language, {
    url:
      request.origin +
      decisionFormats.find((entry) => entry.id === format)!.path,
    body: decisionBody(
      format,
      model,
      input || "Text to decide about",
      questions,
      image,
      "<base64 file>",
    ),
    headers: decisionHeaders(format, image, questions),
  });
}

export function PlaygroundCode(
  props:
    | ChatCodeRequest
    | { http: HTTPCodeRequest }
    | { decision: Parameters<typeof decisionSnippet>[1] }
    | { realtime: { origin: string; model: string } }
    | { curl: string },
) {
  const [language, setLanguage] = useState<Language>("curl");
  const [copiedCode, setCopiedCode] = useState("");
  const code =
    "curl" in props
      ? props.curl
      : "realtime" in props
        ? realtimeSnippet(
            language,
            props.realtime.origin,
            props.realtime.model,
            "",
          )
        : "decision" in props
          ? decisionSnippet(language, props.decision)
          : "http" in props
            ? httpSnippet(language, props.http)
            : playgroundSnippet(language, props);
  const copied = copiedCode === code;
  return (
    <section className="playground-code" aria-label="Request code">
      <div className="playground-code-head">
        {"curl" in props ? (
          <span>curl</span>
        ) : (
          <div role="tablist" aria-label="Code language">
            {(
              [
                ["curl", "curl"],
                ["python", "Python"],
                ["typescript", "JavaScript"],
              ] as [Language, string][]
            ).map(([id, label]) => (
              <button
                key={id}
                role="tab"
                type="button"
                aria-selected={language === id}
                className={language === id ? "active" : ""}
                onClick={() => setLanguage(id)}
              >
                {label}
              </button>
            ))}
          </div>
        )}
        <button
          type="button"
          className="identity-button copy-icon-button"
          aria-label={copied ? "Copied" : "Copy code"}
          title={copied ? "Copied" : "Copy code"}
          onClick={() => {
            void navigator.clipboard
              ?.writeText(code)
              .then(() => {
                setCopiedCode(code);
                if (!("curl" in props))
                  setTimeout(
                    () =>
                      setCopiedCode((current) =>
                        current === code ? "" : current,
                      ),
                    1500,
                  );
              })
              .catch(() => {});
          }}
        >
          {copied ? (
            <Check size={14} aria-hidden="true" />
          ) : (
            <Copy size={14} aria-hidden="true" />
          )}
        </button>
      </div>
      <pre>
        <code>{code}</code>
      </pre>
      {!("curl" in props) && (
        <p className="muted">
          Set GATEWAY_KEY to a gateway key with access to this model.
        </p>
      )}
    </section>
  );
}
