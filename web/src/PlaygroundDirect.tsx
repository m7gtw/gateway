import { useEffect, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { PlaygroundCode } from "./PlaygroundCode";
import type { TraceSelection } from "./PlaygroundTrace";
import type { EndpointComposerProps } from "./PlaygroundEndpoints";
import { MediaResultView } from "./PlaygroundMedia";
import { inferenceTarget } from "./playgroundAuth";
import {
  mediaImages,
  mediaResponse,
  readMediaJSON,
} from "./playgroundMediaClient";
import { readBounded } from "./playgroundBearer";
import { optionHeaders } from "./playgroundOptionsWire";
import {
  PlaygroundError,
  playgroundLimits,
  playgroundTraceparent,
} from "./playgroundProtocol";
import { readSSE } from "./playgroundSSE";
import { shellQuote } from "./consoleCurl";
import { testCallMarker } from "./testCallHint";
import {
  toolArguments,
  toolFields,
  type ToolSchema,
} from "./playgroundToolForm";

type RequestOptions = {
  method?: "GET" | "POST";
  body?: Record<string, unknown> | Blob;
  headers?: Record<string, string>;
};

function randomHex(bytes: number) {
  return Array.from(crypto.getRandomValues(new Uint8Array(bytes)), (b) =>
    b.toString(16).padStart(2, "0"),
  ).join("");
}

class DirectError extends PlaygroundError {
  constructor(
    message: string,
    readonly connect = false,
  ) {
    super(message);
  }
}

function useDirectRequest(props: EndpointComposerProps) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [connect, setConnect] = useState(false);
  const active = useRef<AbortController | null>(null);
  useEffect(
    () => () => {
      active.current?.abort();
      active.current = null;
    },
    [],
  );
  async function run(
    path: string,
    options: RequestOptions,
    receive: (response: Response, signal: AbortSignal) => Promise<void>,
  ) {
    if (active.current || !props.gatewayKey) return;
    const controller = new AbortController();
    active.current = controller;
    const { signal } = controller;
    const timer = window.setTimeout(
      () => controller.abort(),
      playgroundLimits.timeoutMS,
    );
    const requestID = `playground-${crypto.randomUUID()}`;
    const started = performance.now();
    const model = props.selection.target?.id ?? props.selection.alias;
    let trace: TraceSelection = { requestID, model };
    setError("");
    setConnect(false);
    setBusy(true);
    props.onBusy(true);
    props.onTrace(trace);
    try {
      const target = inferenceTarget(path, props.gatewayKey);
      const body = options.body;
      const mark = testCallMarker();
      mark(requestID);
      const response = await fetch(target.url, {
        method: options.method ?? "POST",
        credentials: target.credentials,
        cache: "no-store",
        redirect: "error",
        referrerPolicy: "no-referrer",
        signal,
        headers: {
          ...optionHeaders(props.requestHeaders),
          ...target.headers,
          ...options.headers,
          ...(body && !(body instanceof Blob)
            ? { "Content-Type": "application/json" }
            : {}),
          "X-Request-Id": requestID,
          traceparent: playgroundTraceparent(),
        },
        body: body instanceof Blob ? body : body && JSON.stringify(body),
      });
      signal.throwIfAborted();
      trace = { ...mediaResponse(response, requestID), model };
      // The gateway answers with its own X-Request-Id; fall back to ours.
      mark(trace.requestID ?? requestID, requestID);
      props.onTrace(trace);
      if (!response.ok) {
        if (response.status === 401 && /\/mcp\/servers\//.test(path)) {
          // The gateway's fixed code is the only error-body field consumed.
          const raw = await readBounded(response, 8192);
          try {
            const value = JSON.parse(new TextDecoder().decode(raw));
            if (value?.error?.code === "mcp_auth_required")
              throw new DirectError(
                "Connect your account to use this MCP server.",
                true,
              );
          } catch (error) {
            if (error instanceof DirectError) throw error;
          }
        } else {
          await response.body?.cancel();
        }
        throw new DirectError(
          `The gateway refused the request (HTTP ${response.status}). See Trace for its request ID.`,
        );
      }
      await receive(response, signal);
      signal.throwIfAborted();
    } catch (failure) {
      if (active.current !== controller) return;
      setError(
        signal.aborted
          ? "The request was cancelled or timed out."
          : failure instanceof PlaygroundError
            ? failure.message
            : "The response could not be read.",
      );
      setConnect(
        !signal.aborted && failure instanceof DirectError && failure.connect,
      );
    } finally {
      window.clearTimeout(timer);
      if (active.current === controller) {
        active.current = null;
        setBusy(false);
        props.onBusy(false);
        props.onTrace({
          ...trace,
          elapsed: Math.round(performance.now() - started),
        });
      }
    }
  }
  return {
    busy,
    error,
    connect,
    setError,
    run,
    stop: () => active.current?.abort(),
  };
}

function DirectComposer({
  props,
  state,
  ready,
  submit,
  children,
  code,
  result,
  action = "Send",
}: {
  props: EndpointComposerProps;
  state: ReturnType<typeof useDirectRequest>;
  ready: boolean;
  submit: () => void;
  children: ReactNode;
  code: string;
  result?: ReactNode;
  action?: string;
}) {
  return (
    <div className="playground-mode-stack">
      {result}
      <form
        className="playground-composer"
        onSubmit={(event) => {
          event.preventDefault();
          if (ready && !state.busy) submit();
        }}
      >
        <fieldset className="playground-media-form" disabled={state.busy}>
          {children}
        </fieldset>
        {state.error && (
          <p className="form-error" role="alert">
            {state.error}
          </p>
        )}
        {state.connect && props.selection.target && (
          <a
            href={`#mcp-connect=${encodeURIComponent(props.selection.target.id)}`}
          >
            Open MCP connections
          </a>
        )}
        {props.toolbar({
          actions: state.busy ? (
            <button
              className="identity-button"
              type="button"
              onClick={state.stop}
            >
              Stop
            </button>
          ) : (
            <button
              className="identity-button primary"
              type="submit"
              disabled={!ready || !props.gatewayKey}
            >
              {action}
            </button>
          ),
        })}
      </form>
      {props.codeHost &&
        createPortal(<PlaygroundCode curl={code} />, props.codeHost)}
    </div>
  );
}

export function directCurl(
  path: string,
  body?: object,
  headers: string[] = [],
  method?: string,
) {
  return [
    `curl${method ? ` -X ${method}` : ""} ${shellQuote(window.location.origin + path)}`,
    '  -H "Authorization: Bearer $GATEWAY_KEY"',
    ...headers,
    ...(body
      ? [
          "  -H 'Content-Type: application/json'",
          `  -d ${shellQuote(JSON.stringify(body, null, 2))}`,
        ]
      : []),
  ].join(" \\\n");
}

const imageFormats: Record<string, string> = {
  "image/png": "png",
  "image/jpeg": "jpg",
  "image/webp": "webp",
};

export function PlaygroundImageEdits(props: EndpointComposerProps) {
  const path = "/v1/images/edits";
  const state = useDirectRequest(props);
  const [prompt, setPrompt] = useState("");
  const [files, setFiles] = useState<File[]>([]);
  const [mask, setMask] = useState<File>();
  const [result, setResult] = useState<ReturnType<typeof mediaImages>>();
  const model = props.selection.alias;
  const limit = props.selection.image_edit_bytes;
  const attachments = mask ? [...files, mask] : files;
  const valid =
    files.length > 0 &&
    files.length <= 16 &&
    attachments.every(
      (file) => file.size > 0 && Object.hasOwn(imageFormats, file.type),
    ) &&
    (!mask || mask.type === "image/png");
  const withinLimit =
    !limit || attachments.reduce((total, file) => total + file.size, 0) < limit;
  function submit() {
    const boundary = `playground-${randomHex(16)}`;
    const parts: BlobPart[] = [
      `--${boundary}\r\nContent-Disposition: form-data; name="model"\r\n\r\n${model}\r\n`,
      `--${boundary}\r\nContent-Disposition: form-data; name="prompt"\r\n\r\n${prompt.trim()}\r\n`,
    ];
    for (const [index, file] of attachments.entries()) {
      const field =
        index === files.length
          ? "mask"
          : files.length === 1
            ? "image"
            : "image[]";
      parts.push(
        `--${boundary}\r\nContent-Disposition: form-data; name="${field}"; filename="${index + 1}.${imageFormats[file.type]}"\r\nContent-Type: ${file.type}\r\n\r\n`,
        file,
        "\r\n",
      );
    }
    parts.push(`--${boundary}--\r\n`);
    const body = new Blob(parts, {
      type: `multipart/form-data; boundary=${boundary}`,
    });
    if (limit && body.size > limit) {
      state.setError(
        "The images and multipart fields exceed this alias's request limit.",
      );
      return;
    }
    setResult(undefined);
    void state.run(path, { body }, async (response, signal) => {
      const images = mediaImages(await readMediaJSON(response));
      signal.throwIfAborted();
      setResult(images);
    });
  }
  const code = directCurl(path, undefined, [
    `  --form-string ${shellQuote("model=" + model)}`,
    `  --form-string ${shellQuote("prompt=" + (prompt || "Describe the edit"))}`,
    ...(files.length > 1
      ? files.map((_, index) => `  -F 'image[]=@image-${index + 1}.png'`)
      : ["  -F 'image=@image.png'"]),
    ...(mask ? ["  -F 'mask=@mask.png'"] : []),
  ]);
  return (
    <DirectComposer
      props={props}
      state={state}
      submit={submit}
      ready={valid && withinLimit && !!prompt.trim()}
      code={code}
      action="Edit images"
      result={
        result && (
          <MediaResultView
            result={{ status: 200, requestID: "", images: result }}
            audioURL=""
            speechFormat=""
            canRefresh={false}
            refresh={() => {}}
            downloadImages
          />
        )
      }
    >
      <label>
        Describe the edit
        <textarea
          value={prompt}
          maxLength={32000}
          onChange={(event) => setPrompt(event.target.value)}
        />
      </label>
      <label>
        Images
        <input
          type="file"
          multiple
          accept="image/png,image/jpeg,image/webp"
          onChange={(event) => setFiles(Array.from(event.target.files ?? []))}
        />
      </label>
      {props.selection.image_edit_mask && (
        <label>
          Mask (optional PNG)
          <input
            type="file"
            accept="image/png"
            onChange={(event) => setMask(event.target.files?.[0])}
          />
        </label>
      )}
      {limit && (
        <small>
          Up to 16 images. Request limit {limit / (1 << 20)} MiB, including
          uploads and form fields.
        </small>
      )}
      {files.length > 0 && !valid && (
        <p role="alert">
          Choose 1–16 PNG, JPEG or WebP images and a PNG mask if needed.
        </p>
      )}
      {!withinLimit && (
        <p role="alert">The files exceed this alias’s request limit.</p>
      )}
    </DirectComposer>
  );
}

type AgentCard = {
  name?: string;
  description?: string;
  protocolVersion?: string;
  supportedInterfaces?: { protocolVersion?: string }[];
  capabilities?: { streaming?: boolean };
  skills?: { id: string; name: string }[];
};

function JSONResult({ label, value }: { label: string; value: unknown }) {
  return (
    <section className="playground-media-result" aria-label={label}>
      <h3>{label}</h3>
      <pre className="playground-media-json">
        {JSON.stringify(value, null, 2)}
      </pre>
    </section>
  );
}

function blocks(value: unknown, depth = 0): string[] {
  if (!value || typeof value !== "object" || depth > 7) return [];
  if (Array.isArray(value))
    return value.flatMap((item) => blocks(item, depth + 1));
  const block = value as Record<string, unknown>;
  if (typeof block.text === "string") return [block.text];
  const children = [
    "parts",
    "content",
    "message",
    "outputs",
    "steps",
    "history",
    "artifact",
    "artifacts",
    "artifactUpdate",
    "statusUpdate",
    "status",
    "task",
  ];
  return children.flatMap((name) => blocks(block[name], depth + 1));
}

function StructuredResult({ label, value }: { label: string; value: unknown }) {
  const text = blocks(value);
  if (!text.length) return <JSONResult label={label} value={value} />;
  return (
    <section className="playground-media-result" aria-label={label}>
      <h3>{label}</h3>
      {text.map((part, index) => (
        <pre key={index} className="playground-media-json">
          {part}
        </pre>
      ))}
      <details>
        <summary>Result JSON</summary>
        <pre className="playground-media-json">
          {JSON.stringify(value, null, 2)}
        </pre>
      </details>
    </section>
  );
}

export function PlaygroundA2A(props: EndpointComposerProps) {
  const state = useDirectRequest(props);
  const agent = props.selection.target!;
  const path = "/a2a/" + encodeURIComponent(agent.id);
  const [card, setCard] = useState<AgentCard>();
  const [text, setText] = useState("");
  const [results, setResults] = useState<unknown[]>([]);
  const version =
    card?.supportedInterfaces?.[0]?.protocolVersion ?? card?.protocolVersion;
  const modern = !!card?.supportedInterfaces || version?.startsWith("1.");
  const streaming = card?.capabilities?.streaming === true;
  const method = modern
    ? streaming
      ? "SendStreamingMessage"
      : "SendMessage"
    : streaming
      ? "message/stream"
      : "message/send";
  function payload(id: string, text: string) {
    return {
      jsonrpc: "2.0",
      id,
      method,
      params: {
        message: {
          messageId: id,
          role: modern ? "ROLE_USER" : "user",
          parts: [modern ? { text } : { kind: "text", text }],
          ...(!modern ? { kind: "message" } : {}),
        },
      },
    };
  }
  const headers: Record<string, string> = {
    Accept: streaming
      ? "application/json, text/event-stream"
      : "application/json",
    ...(version && /^\d+\.\d+(?:\.\d+)?$/.test(version)
      ? { "A2A-Version": version }
      : {}),
  };
  function cardRequest() {
    void state.run(
      path + "/.well-known/agent-card.json",
      { method: "GET" },
      async (response, signal) => {
        const value = await readMediaJSON(response);
        signal.throwIfAborted();
        setCard({
          name: typeof value.name === "string" ? value.name : undefined,
          description:
            typeof value.description === "string"
              ? value.description
              : undefined,
          protocolVersion:
            typeof value.protocolVersion === "string"
              ? value.protocolVersion
              : undefined,
          supportedInterfaces: Array.isArray(value.supportedInterfaces)
            ? value.supportedInterfaces.filter(
                (item) => typeof item?.protocolVersion === "string",
              )
            : undefined,
          capabilities: { streaming: value.capabilities?.streaming === true },
          skills: Array.isArray(value.skills)
            ? value.skills.filter((skill) => typeof skill?.name === "string")
            : undefined,
        });
      },
    );
  }
  function submit() {
    const id = crypto.randomUUID();
    setResults([]);
    void state.run(
      path,
      { body: payload(id, text.trim()), headers },
      async (response, signal) => {
        function receive(value: Record<string, unknown>) {
          if (
            value.id !== id ||
            (!Object.hasOwn(value, "result") && !value.error)
          )
            throw new DirectError(
              "The agent returned an unmatched JSON-RPC response.",
            );
          if (value.error) {
            const code = (value.error as { code?: number }).code;
            throw new DirectError(
              `The agent returned a JSON-RPC error${Number.isInteger(code) ? ` (${code})` : ""}.`,
            );
          }
          setResults((previous) => [...previous, value.result]);
        }
        if (
          response.headers.get("Content-Type")?.startsWith("text/event-stream")
        ) {
          await readSSE(
            response,
            signal,
            (_name, data) => {
              if (data === "[DONE]") return true;
              receive(JSON.parse(data));
              return false;
            },
            true,
          );
        } else {
          const value = await readMediaJSON(response);
          signal.throwIfAborted();
          receive(value);
        }
      },
    );
  }
  return (
    <DirectComposer
      props={props}
      state={state}
      submit={card ? submit : cardRequest}
      ready={card ? !!text.trim() : true}
      action={card ? "Send message" : "Load agent card"}
      code={directCurl(
        path,
        payload("request-1", text || "Hello"),
        Object.entries(headers).map(
          ([key, value]) => `  -H ${shellQuote(key + ": " + value)}`,
        ),
      )}
      result={
        results.length > 0 && (
          <StructuredResult
            label="Agent task, messages and artifacts"
            value={results.length === 1 ? results[0] : results}
          />
        )
      }
    >
      <p>
        <strong>{card?.name ?? agent.name}</strong>
        {(card?.description ?? agent.description) && (
          <span> · {card?.description ?? agent.description}</span>
        )}
      </p>
      {card && (
        <p>
          {streaming ? "Streaming available" : "Single response"}
          {version && ` · A2A ${version}`}
        </p>
      )}
      {!!card?.skills?.length && (
        <ul>
          {card.skills.map((skill, index) => (
            <li key={index}>{skill.name}</li>
          ))}
        </ul>
      )}
      <label>
        Agent message
        <textarea
          value={text}
          maxLength={8000}
          onChange={(event) => setText(event.target.value)}
        />
      </label>
    </DirectComposer>
  );
}

export function PlaygroundInteractions(props: EndpointComposerProps) {
  const path = "/v1beta/interactions";
  const state = useDirectRequest(props);
  const [text, setText] = useState("");
  const [previous, setPrevious] = useState("");
  const [value, setValue] = useState<Record<string, unknown>>();
  const [backgroundResult, setBackgroundResult] = useState(false);
  const [background, setBackground] = useState(false);
  const model = props.selection.alias;
  const id =
    typeof value?.id === "string" && /^int_gw1\.[\w.-]+$/.test(value.id)
      ? value.id
      : "";
  function body(input: string) {
    return {
      model,
      input,
      ...(previous.trim() ? { previous_interaction_id: previous.trim() } : {}),
      ...(background ? { background: true } : {}),
      ...(!previous.trim() &&
      !background &&
      !props.selection.interaction_background
        ? { store: false }
        : {}),
    };
  }
  function submit(op: "create" | "get" | "cancel") {
    const url =
      op === "create"
        ? path
        : `${path}/${encodeURIComponent(id)}${op === "cancel" ? "/cancel" : ""}`;
    if (op === "create") setValue(undefined);
    void state.run(
      url,
      {
        method: op === "get" ? "GET" : "POST",
        body: op === "create" ? body(text.trim()) : undefined,
      },
      async (response, signal) => {
        const result = await readMediaJSON(response);
        signal.throwIfAborted();
        if (op === "create") setBackgroundResult(background);
        setValue((previous) =>
          op === "create" ? result : { ...previous, ...result },
        );
      },
    );
  }
  const pending =
    value?.status === "in_progress" ||
    value?.status === "queued" ||
    value?.status === "pending";
  return (
    <DirectComposer
      props={props}
      state={state}
      submit={() => submit("create")}
      ready={!!text.trim()}
      code={[
        directCurl(path, body(text || "Summarize this topic")),
        ...(id && (backgroundResult || pending)
          ? [
              directCurl(`${path}/${id}`),
              directCurl(`${path}/${id}/cancel`, undefined, [], "POST"),
            ]
          : []),
      ].join("\n\n")}
      action="Create interaction"
      result={
        value && <StructuredResult label="Interaction result" value={value} />
      }
    >
      <label>
        Interaction input
        <textarea
          value={text}
          maxLength={8000}
          onChange={(event) => setText(event.target.value)}
        />
      </label>
      <label>
        Previous interaction ID (optional)
        <input
          value={previous}
          maxLength={4096}
          onChange={(event) => setPrevious(event.target.value)}
        />
      </label>
      {props.selection.interaction_background && (
        <label>
          <input
            type="checkbox"
            checked={background}
            onChange={(event) => setBackground(event.target.checked)}
          />{" "}
          Run in background
        </label>
      )}
      {id && (
        <div className="playground-media-actions">
          <button
            className="identity-button"
            type="button"
            onClick={() => setPrevious(id)}
          >
            Continue this interaction
          </button>
          {(backgroundResult || pending) && (
            <>
              <button
                className="identity-button"
                type="button"
                onClick={() => submit("get")}
              >
                Get interaction
              </button>
              <button
                className="identity-button"
                type="button"
                disabled={!pending}
                onClick={() => submit("cancel")}
              >
                Cancel interaction
              </button>
            </>
          )}
        </div>
      )}
    </DirectComposer>
  );
}

type MCPTool = { name: string; description?: string; inputSchema?: ToolSchema };
type MCPResult = {
  isError?: boolean;
  content?: {
    type?: string;
    text?: string;
    mimeType?: string;
    data?: string;
  }[];
  structuredContent?: unknown;
};

function MCPResultView({ result }: { result: MCPResult }) {
  return (
    <section className="playground-media-result" aria-label="Tool result">
      {result.isError && (
        <p className="form-error" role="alert">
          The tool returned an error.
        </p>
      )}
      {Array.isArray(result.content) &&
        result.content.map((block, index) => {
          if (block?.type === "text" && typeof block.text === "string")
            return (
              <pre key={index} className="playground-media-json">
                {block.text}
              </pre>
            );
          if (block?.type === "image") {
            if (
              block.mimeType &&
              Object.hasOwn(imageFormats, block.mimeType) &&
              typeof block.data === "string" &&
              /^[A-Za-z0-9+/]+=*$/.test(block.data)
            )
              return (
                <img
                  key={index}
                  src={`data:${block.mimeType};base64,${block.data}`}
                  alt={`Tool image ${index + 1}`}
                />
              );
            return <p key={index}>Unsupported image format</p>;
          }
          return <JSONResult key={index} label="Tool content" value={block} />;
        })}
      {result.structuredContent !== undefined && (
        <JSONResult
          label="Structured tool result"
          value={result.structuredContent}
        />
      )}
    </section>
  );
}

export function PlaygroundMCP(props: EndpointComposerProps) {
  const state = useDirectRequest(props);
  const path =
    "/v1/mcp/servers/" +
    encodeURIComponent(props.selection.target!.id) +
    "/tools";
  const [tools, setTools] = useState<MCPTool[]>();
  const [name, setName] = useState("");
  const [values, setValues] = useState<Record<string, string>>({});
  const [raw, setRaw] = useState("{}");
  const [result, setResult] = useState<MCPResult>();
  const tool = tools?.find((entry) => entry.name === name);
  const fields = toolFields(tool?.inputSchema);
  function argumentsForTool() {
    return toolArguments(fields, values, raw);
  }
  function list() {
    setResult(undefined);
    void state.run(path, { method: "GET" }, async (response, signal) => {
      const answer = await readMediaJSON(response);
      signal.throwIfAborted();
      if (!Array.isArray(answer.data))
        throw new DirectError("The gateway did not return a tool list.");
      const choices = answer.data.filter(
        (entry): entry is MCPTool => typeof entry?.name === "string",
      );
      setTools(choices);
      choose(choices[0]?.name ?? "");
    });
  }
  function choose(name: string) {
    setName(name);
    setValues({});
    setRaw("{}");
    setResult(undefined);
  }
  function call() {
    if (!tool) return;
    let args: Record<string, unknown>;
    try {
      args = argumentsForTool();
    } catch (error) {
      state.setError((error as Error).message);
      return;
    }
    setResult(undefined);
    void state.run(
      path + "/call",
      { body: { name: tool.name, arguments: args } },
      async (response, signal) => {
        const answer = await readMediaJSON(response);
        signal.throwIfAborted();
        if (!answer.result || typeof answer.result !== "object")
          throw new DirectError("The gateway did not return a tool result.");
        setResult(answer.result);
      },
    );
  }
  let args = {};
  try {
    args = argumentsForTool();
  } catch {
    /* Show an empty example until the form is valid. */
  }
  return (
    <DirectComposer
      props={props}
      state={state}
      submit={tools?.length ? call : list}
      ready={!tools?.length || !!tool}
      code={[
        directCurl(path),
        directCurl(path + "/call", {
          name: name || "tool_name",
          arguments: args,
        }),
      ].join("\n\n")}
      action={tools?.length ? "Call tool" : "List tools"}
      result={result && <MCPResultView result={result} />}
    >
      {tools?.length === 0 && (
        <p>No callable tools are available on this server.</p>
      )}
      {!!tools?.length && (
        <label>
          Tool
          <select value={name} onChange={(event) => choose(event.target.value)}>
            {tools.map((entry) => (
              <option key={entry.name} value={entry.name}>
                {entry.name}
              </option>
            ))}
          </select>
        </label>
      )}
      {tool?.description && <p>{tool.description}</p>}
      {tool && !fields.length && (
        <label>
          Arguments (JSON)
          <textarea
            value={raw}
            onChange={(event) => setRaw(event.target.value)}
          />
        </label>
      )}
      {fields.map((field) => {
        const value = Object.hasOwn(values, field.name)
          ? values[field.name]
          : "";
        const update = (value: string) =>
          setValues((previous) => ({ ...previous, [field.name]: value }));
        const label = field.label + (field.required ? " (required)" : "");
        const attrs = { value, required: field.required, "aria-label": label };
        return (
          <label key={field.name} title={field.description}>
            {label}
            {field.kind === "boolean" || field.kind === "enum" ? (
              <select
                {...attrs}
                onChange={(event) => update(event.target.value)}
              >
                <option value="">
                  {field.kind === "boolean" && !field.required
                    ? "Unset"
                    : "Choose…"}
                </option>
                {field.kind === "boolean" ? (
                  <>
                    <option value="true">True</option>
                    <option value="false">False</option>
                  </>
                ) : (
                  field.options?.map((option, index) => (
                    <option value={index} key={index}>
                      {typeof option === "string"
                        ? option
                        : JSON.stringify(option)}
                    </option>
                  ))
                )}
              </select>
            ) : field.kind === "integer" ||
              field.kind === "number" ||
              field.kind === "string" ? (
              <input
                {...attrs}
                type={field.kind === "string" ? "text" : "number"}
                step={field.kind === "number" ? "any" : undefined}
                onChange={(event) => update(event.target.value)}
              />
            ) : (
              <textarea
                {...attrs}
                placeholder={field.kind === "array" ? "[]" : "{}"}
                onChange={(event) => update(event.target.value)}
              />
            )}
          </label>
        );
      })}
    </DirectComposer>
  );
}
