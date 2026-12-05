import { useState } from "react";
import { Check, Copy } from "lucide-react";
import { pythonLiteral } from "./playgroundParameters";
import { wireMessages, type PlaygroundMessage } from "./playgroundClient";
import type { PromptRef } from "./playgroundPrompts";
import { realtimeSnippet } from "./playgroundRealtimeCode";
import {
  dialectBody,
  dialects,
  messagesVersion,
  type Dialect,
} from "./playgroundDialects";
import {
  chatToolFields,
  type ToolChoice,
  type ToolSpec,
} from "./playgroundToolSpec";
import {
  decisionBody,
  decisionFormats,
  decisionHeaders,
  type DecisionFormat,
  type DecisionMedia,
  type DecisionQuestion,
} from "./playgroundDecisionClient";

type Language = "curl" | "python" | "typescript";

// jsText is a JSON string literal safe on a // comment line: U+2028 and
// U+2029 end a JavaScript comment, so they are escaped.
export function jsText(value: unknown): string {
  return JSON.stringify(value)
    .replace(/\u2028/g, "\\u2028")
    .replace(/\u2029/g, "\\u2029");
}

// shellQuotedProgram keeps a jq '...' program one shell word whatever the
// model name holds.
function shellQuotedProgram(call: string): string {
  const open = call.indexOf("'");
  const close = call.lastIndexOf("'");
  if (open < 0 || close <= open) return call;
  return (
    call.slice(0, open + 1) +
    shellQuoted(call.slice(open + 1, close)) +
    call.slice(close)
  );
}

// shellQuoted escapes text for a single-quoted shell word.
export function shellQuoted(text: string): string {
  return text.replace(/'/g, "'\\''");
}

// Playground "Get code": the same request the screen sends, ready to paste.
// The key never goes into the text; the example reads GATEWAY_KEY from the
// environment.
export function playgroundSnippet(
  language: Language,
  request: Parameters<typeof baseSnippet>[1] & {
    // Added guardrails and tags, and a vector-store search.
    headers?: Record<string, string>;
    vectorSearch?: { id: string; results: number } | null;
  },
) {
  let code = baseSnippet(language, request);
  const headers = Object.entries(request.headers ?? {});
  if (headers.length) {
    if (language === "curl") {
      const lines = code.split("\n");
      const at = lines
        .map((l) => l.includes("Bearer $GATEWAY_KEY"))
        .lastIndexOf(true);
      lines.splice(
        at + 1,
        0,
        ...headers.map(
          ([k, v]) => `  -H '${k}: ${v.replace(/'/g, "'\\''")}' \\`,
        ),
      );
      code = lines.join("\n");
    } else {
      const map = JSON.stringify(Object.fromEntries(headers));
      code = code
        .replace(
          /(api_key|auth_token)=os\.environ\["GATEWAY_KEY"\]\)/g,
          `$1=os.environ["GATEWAY_KEY"], default_headers=${map})`,
        )
        .replace(
          /(apiKey|authToken): process\.env\.GATEWAY_KEY \}/g,
          `$1: process.env.GATEWAY_KEY, defaultHeaders: ${map} }`,
        );
    }
  }
  if (request.vectorSearch) {
    const origin = request.baseURL.replace(/\/v1$/, "");
    const url = `${origin}/v1/vector_stores/${encodeURIComponent(request.vectorSearch.id)}/search`;
    const search = {
      query: request.prompt || "Hello",
      max_num_results: request.vectorSearch.results,
    };
    const intro =
      language === "curl"
        ? [
            "# 1. Search the vector store with the message:",
            `curl ${url} \\`,
            `  -H "Authorization: Bearer $GATEWAY_KEY" \\`,
            `  -H "Content-Type: application/json" \\`,
            `  -d '${JSON.stringify(search).replace(/'/g, "'\\''")}'`,
            "# 2. Add the passages found to the system message, then:",
          ]
        : language === "python"
          ? [
              "# 1. Search the vector store with the message (OpenAI SDK):",
              `# results = client.vector_stores.search(vector_store_id=${jsText(request.vectorSearch.id)}, query=${jsText(search.query)}, max_num_results=${search.max_num_results})`,
              "# 2. Add the passages found to the system message, then:",
            ]
          : [
              "// 1. Search the vector store with the message (OpenAI SDK):",
              `// const results = await client.vectorStores.search(${jsText(request.vectorSearch.id)}, { query: ${jsText(search.query)}, max_num_results: ${search.max_num_results} });`,
              "// 2. Add the passages found to the system message, then:",
            ];
    code = [...intro, code].join("\n");
  }
  return code;
}

function baseSnippet(
  language: Language,
  request: {
    baseURL: string;
    model: string;
    system: string;
    prompt: string;
    maxTokens: number;
    temperature: number | null;
    stream: boolean;
    // Validated optional wire fields (playground_parameters), set ones only.
    parameters?: Record<string, unknown>;
    // The conversation so far, so a tool-result turn shows as sent.
    history?: PlaygroundMessage[];
    tools?: ToolSpec[];
    toolChoice?: ToolChoice;
    // The API the request goes to.
    dialect?: Dialect;
    // A published prompt revision rendered before the call.
    promptRef?: PromptRef | null;
  },
) {
  if (request.promptRef)
    return promptSnippet(language, request.promptRef, request);
  if (request.dialect && request.dialect !== "chat")
    return dialectSnippet(language, { ...request, dialect: request.dialect });
  const parameters = {
    ...(request.parameters ?? {}),
    ...chatToolFields(request.tools ?? [], request.toolChoice ?? "auto"),
  };
  const history = request.history ?? [];
  const last = history[history.length - 1];
  const answering = last?.role === "tool" || Boolean(last?.toolCalls?.length);
  const messages = [
    ...(request.system ? [{ role: "system", content: request.system }] : []),
    ...wireMessages(
      // An attached image appears as a placeholder, never its bytes.
      history.map((m) =>
        m.image ? { ...m, image: "data:image/png;base64,<base64 image>" } : m,
      ),
    ),
    ...(answering && !request.prompt
      ? []
      : [{ role: "user", content: request.prompt || "Hello" }]),
  ];
  const body = {
    model: request.model,
    messages,
    max_completion_tokens: request.maxTokens,
    ...(request.temperature === null
      ? {}
      : { temperature: request.temperature }),
    ...parameters,
    ...(request.stream ? { stream: true } : {}),
  };
  if (language === "curl")
    return [
      `curl ${request.baseURL}/chat/completions \\`,
      `  -H "Authorization: Bearer $GATEWAY_KEY" \\`,
      `  -H "Content-Type: application/json" \\`,
      `  -d @- <<'JSON'`,
      JSON.stringify(body, null, 2),
      `JSON`,
    ].join("\n");
  const args = [
    `model=${JSON.stringify(request.model)}`,
    `messages=${JSON.stringify(messages, null, 4).replace(/\n/g, "\n    ")}`,
    `max_completion_tokens=${request.maxTokens}`,
    ...(request.temperature === null
      ? []
      : [`temperature=${request.temperature}`]),
    ...Object.entries(parameters).map(
      ([name, value]) => `${name}=${pythonLiteral(value, 4)}`,
    ),
    ...(request.stream ? ["stream=True"] : []),
  ];
  if (language === "python")
    return [
      "import os",
      "from openai import OpenAI",
      "",
      `client = OpenAI(base_url=${JSON.stringify(request.baseURL)}, api_key=os.environ["GATEWAY_KEY"])`,
      "response = client.chat.completions.create(",
      ...args.map((a) => `    ${a},`),
      ")",
      request.stream
        ? 'for chunk in response:\n    print(chunk.choices[0].delta.content or "", end="")'
        : "print(response.choices[0].message.content)",
    ].join("\n");
  return [
    'import OpenAI from "openai";',
    "",
    `const client = new OpenAI({ baseURL: ${JSON.stringify(request.baseURL)}, apiKey: process.env.GATEWAY_KEY });`,
    `const response = await client.chat.completions.create(${JSON.stringify(body, null, 2)});`,
    request.stream
      ? 'for await (const chunk of response) process.stdout.write(chunk.choices[0]?.delta?.content ?? "");'
      : "console.log(response.choices[0].message.content);",
  ].join("\n");
}

// promptSnippet: render a pinned published revision with its variables
// (POST /v1/prompts/{id}/render), then send its messages. The
// revision is asserted: a newer publication answers 409 instead of
// silently changing the prompt.
function promptSnippet(
  language: Language,
  ref: PromptRef,
  request: Parameters<typeof playgroundSnippet>[1],
) {
  const origin = request.baseURL.replace(/\/v1$/, "");
  const renderURL = `${origin}/v1/prompts/${encodeURIComponent(ref.id)}/render`;
  const renderBody = { revision: ref.revision, variables: ref.variables };
  const dialect = request.dialect ?? "chat";
  const max = request.maxTokens;
  if (language === "curl") {
    const call =
      dialect === "messages"
        ? `jq '{model: ${JSON.stringify(request.model)}, max_tokens: ${max}, system: ([.messages[] | select(.role == "system") | .content] | join("\\n\\n")), messages: [.messages[] | select(.role != "system")]}'`
        : dialect === "responses"
          ? `jq '{model: ${JSON.stringify(request.model)}, max_output_tokens: ${max}, store: false, input: .messages}'`
          : `jq '{model: ${JSON.stringify(request.model)}, max_completion_tokens: ${max}, store: false, messages: .messages}'`;
    const path = dialects.find((d) => d.id === dialect)!.path;
    return [
      `curl -s ${renderURL} \\`,
      `  -H "Authorization: Bearer $GATEWAY_KEY" \\`,
      `  -H "Content-Type: application/json" \\`,
      `  -d '${JSON.stringify(renderBody).replace(/'/g, "'\\''")}' \\`,
      `| ${shellQuotedProgram(call)} \\`,
      `| curl ${origin}${path} \\`,
      `  -H "Authorization: Bearer $GATEWAY_KEY" \\`,
      ...(dialect === "messages"
        ? [`  -H "anthropic-version: ${messagesVersion}" \\`]
        : []),
      `  -H "Content-Type: application/json" \\`,
      `  -d @-`,
    ].join("\n");
  }
  if (language === "python") {
    const head = [
      "import os",
      "import requests",
      dialect === "messages"
        ? "from anthropic import Anthropic"
        : "from openai import OpenAI",
      "",
      "rendered = requests.post(",
      `    ${JSON.stringify(renderURL)},`,
      '    headers={"Authorization": "Bearer " + os.environ["GATEWAY_KEY"]},',
      `    json=${pythonLiteral(renderBody, 4)},`,
      "    timeout=30,",
      ")",
      "rendered.raise_for_status()",
      'messages = rendered.json()["messages"]',
    ];
    const call =
      dialect === "messages"
        ? [
            `client = Anthropic(base_url=${JSON.stringify(origin)}, auth_token=os.environ["GATEWAY_KEY"])`,
            "message = client.messages.create(",
            `    model=${JSON.stringify(request.model)},`,
            `    max_tokens=${max},`,
            '    system="\\n\\n".join(m["content"] for m in messages if m["role"] == "system"),',
            '    messages=[m for m in messages if m["role"] != "system"],',
            ")",
            "print(message.content)",
          ]
        : dialect === "responses"
          ? [
              `client = OpenAI(base_url=${JSON.stringify(request.baseURL)}, api_key=os.environ["GATEWAY_KEY"])`,
              `response = client.responses.create(model=${JSON.stringify(request.model)}, input=messages, max_output_tokens=${max}, store=False)`,
              "print(response.output_text)",
            ]
          : [
              `client = OpenAI(base_url=${JSON.stringify(request.baseURL)}, api_key=os.environ["GATEWAY_KEY"])`,
              `response = client.chat.completions.create(model=${JSON.stringify(request.model)}, messages=messages, max_completion_tokens=${max}, store=False)`,
              "print(response.choices[0].message.content)",
            ];
    return [...head, ...call].join("\n");
  }
  const head = [
    dialect === "messages"
      ? 'import Anthropic from "@anthropic-ai/sdk";'
      : 'import OpenAI from "openai";',
    "",
    `const rendered = await fetch(${JSON.stringify(renderURL)}, {`,
    '  method: "POST",',
    '  headers: { Authorization: `Bearer ${process.env.GATEWAY_KEY}`, "Content-Type": "application/json" },',
    `  body: JSON.stringify(${JSON.stringify(renderBody)}),`,
    "});",
    "if (!rendered.ok) throw new Error(`HTTP ${rendered.status}`);",
    "const { messages } = await rendered.json();",
  ];
  const call =
    dialect === "messages"
      ? [
          `const client = new Anthropic({ baseURL: ${JSON.stringify(origin)}, authToken: process.env.GATEWAY_KEY });`,
          "const message = await client.messages.create({",
          `  model: ${JSON.stringify(request.model)},`,
          `  max_tokens: ${max},`,
          '  system: messages.filter((m) => m.role === "system").map((m) => m.content).join("\\n\\n"),',
          '  messages: messages.filter((m) => m.role !== "system"),',
          "});",
          "console.log(message.content);",
        ]
      : dialect === "responses"
        ? [
            `const client = new OpenAI({ baseURL: ${JSON.stringify(request.baseURL)}, apiKey: process.env.GATEWAY_KEY });`,
            `const response = await client.responses.create({ model: ${JSON.stringify(request.model)}, input: messages, max_output_tokens: ${max}, store: false });`,
            "console.log(response.output_text);",
          ]
        : [
            `const client = new OpenAI({ baseURL: ${JSON.stringify(request.baseURL)}, apiKey: process.env.GATEWAY_KEY });`,
            `const response = await client.chat.completions.create({ model: ${JSON.stringify(request.model)}, messages, max_completion_tokens: ${max}, store: false });`,
            "console.log(response.choices[0].message.content);",
          ];
  return [...head, ...call].join("\n");
}

// dialectSnippet: a Responses or Messages request, with the
// matching SDK pointed at the gateway.
function dialectSnippet(
  language: Language,
  request: Parameters<typeof playgroundSnippet>[1] & {
    dialect: Exclude<Dialect, "chat">;
  },
) {
  const history = (request.history ?? []).map((m) =>
    m.image ? { ...m, image: "data:image/png;base64,<base64 image>" } : m,
  );
  const last = history[history.length - 1];
  const answering = last?.role === "tool" || Boolean(last?.toolCalls?.length);
  const messages: PlaygroundMessage[] = [
    ...history,
    ...(answering && !request.prompt
      ? []
      : [{ role: "user" as const, content: request.prompt || "Hello" }]),
  ];
  const body = dialectBody(request.dialect, {
    model: request.model,
    system: request.system,
    messages,
    maxTokens: request.maxTokens,
    temperature: request.temperature,
    parameters: request.parameters,
    tools: request.tools,
    toolChoice: request.toolChoice,
    stream: request.stream,
  });
  const path = dialects.find((d) => d.id === request.dialect)!.path;
  const origin = request.baseURL.replace(/\/v1$/, "");
  const messagesAPI = request.dialect === "messages";
  if (language === "curl")
    return [
      `curl ${origin}${path} \\`,
      `  -H "Authorization: Bearer $GATEWAY_KEY" \\`,
      ...(messagesAPI
        ? [`  -H "anthropic-version: ${messagesVersion}" \\`]
        : []),
      `  -H "Content-Type: application/json" \\`,
      `  -d @- <<'JSON'`,
      JSON.stringify(body, null, 2),
      `JSON`,
    ].join("\n");
  const args = Object.entries(body).map(
    ([name, value]) => `${name}=${pythonLiteral(value, 4)}`,
  );
  if (language === "python")
    return messagesAPI
      ? [
          "import os",
          "from anthropic import Anthropic",
          "",
          `client = Anthropic(base_url=${JSON.stringify(origin)}, auth_token=os.environ["GATEWAY_KEY"])`,
          "message = client.messages.create(",
          ...args.map((a) => `    ${a},`),
          ")",
          request.stream
            ? "for event in message:\n    print(event)"
            : "print(message.content)",
        ].join("\n")
      : [
          "import os",
          "from openai import OpenAI",
          "",
          `client = OpenAI(base_url=${JSON.stringify(request.baseURL)}, api_key=os.environ["GATEWAY_KEY"])`,
          "response = client.responses.create(",
          ...args.map((a) => `    ${a},`),
          ")",
          request.stream
            ? "for event in response:\n    print(event)"
            : "print(response.output_text)",
        ].join("\n");
  return messagesAPI
    ? [
        'import Anthropic from "@anthropic-ai/sdk";',
        "",
        `const client = new Anthropic({ baseURL: ${JSON.stringify(origin)}, authToken: process.env.GATEWAY_KEY });`,
        `const message = await client.messages.create(${JSON.stringify(body, null, 2)});`,
        request.stream
          ? "for await (const event of message) console.log(event);"
          : "console.log(message.content);",
      ].join("\n")
    : [
        'import OpenAI from "openai";',
        "",
        `const client = new OpenAI({ baseURL: ${JSON.stringify(request.baseURL)}, apiKey: process.env.GATEWAY_KEY });`,
        `const response = await client.responses.create(${JSON.stringify(body, null, 2)});`,
        request.stream
          ? "for await (const event of response) console.log(event);"
          : "console.log(response.output_text);",
      ].join("\n");
}

// decisionSnippet: the Decisions tab request as plain HTTP, since
// decision routes are not part of the OpenAI chat SDK surface. An attached
// image appears as a placeholder, never its bytes.
export function decisionSnippet(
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
  const spec = decisionFormats.find((f) => f.id === request.format)!;
  const url = request.origin + spec.path;
  const body = decisionBody(
    request.format,
    request.model,
    request.input || "Text to decide about",
    request.questions,
    request.image,
    "<base64 file>",
  );
  const extra = Object.entries(
    decisionHeaders(request.format, request.image, request.questions),
  );
  if (language === "curl")
    return [
      `curl ${url} \\`,
      `  -H "Authorization: Bearer $GATEWAY_KEY" \\`,
      ...extra.map(([k, v]) => `  -H "${k}: ${v}" \\`),
      `  -H "Content-Type: application/json" \\`,
      `  -d @- <<'JSON'`,
      JSON.stringify(body, null, 2),
      `JSON`,
    ].join("\n");
  if (language === "python")
    return [
      "import os",
      "import requests",
      "",
      `response = requests.post(`,
      `    ${JSON.stringify(url)},`,
      `    headers={"Authorization": "Bearer " + os.environ["GATEWAY_KEY"]${extra.map(([k, v]) => `, ${JSON.stringify(k)}: ${JSON.stringify(v)}`).join("")}},`,
      `    json=${pythonLiteral(body, 4)},`,
      "    timeout=120,",
      ")",
      "response.raise_for_status()",
      'print(response.json()["answers"])',
    ].join("\n");
  return [
    `const response = await fetch(${JSON.stringify(url)}, {`,
    '  method: "POST",',
    "  headers: {",
    "    Authorization: `Bearer ${process.env.GATEWAY_KEY}`,",
    ...extra.map(([k, v]) => `    ${JSON.stringify(k)}: ${JSON.stringify(v)},`),
    '    "Content-Type": "application/json",',
    "  },",
    `  body: JSON.stringify(${JSON.stringify(body, null, 2).replace(/\n/g, "\n  ")}),`,
    "});",
    "if (!response.ok) throw new Error(`HTTP ${response.status}`);",
    "console.log((await response.json()).answers);",
  ].join("\n");
}

export function PlaygroundCode(
  props:
    | Parameters<typeof playgroundSnippet>[1]
    | { decision: Parameters<typeof decisionSnippet>[1] }
    | { realtime: { origin: string; model: string; voice: string } },
) {
  const [language, setLanguage] = useState<Language>("curl");
  const [copied, setCopied] = useState(false);
  const code =
    "realtime" in props
      ? realtimeSnippet(
          language,
          props.realtime.origin,
          props.realtime.model,
          props.realtime.voice,
        )
      : "decision" in props
        ? decisionSnippet(language, props.decision)
        : playgroundSnippet(language, props);
  return (
    <section className="panel playground-code" aria-label="Request code">
      <div className="playground-code-head">
        <div role="tablist" aria-label="Code language">
          {(
            [
              ["curl", "curl"],
              ["python", "Python"],
              ["typescript", "TypeScript"],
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
        <button
          type="button"
          className="identity-button"
          onClick={() => {
            void navigator.clipboard
              ?.writeText(code)
              .then(() => {
                setCopied(true);
                setTimeout(() => setCopied(false), 1500);
              })
              .catch(() => {});
          }}
        >
          {copied ? <Check size={14} /> : <Copy size={14} />}
          {copied ? "Copied" : "Copy code"}
        </button>
      </div>
      <pre>
        <code>{code}</code>
      </pre>
      <p className="muted">
        Set GATEWAY_KEY to a gateway key with access to this model. The key
        typed above is never placed in the code.
      </p>
    </section>
  );
}
