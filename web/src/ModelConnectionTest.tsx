import { useEffect, useRef, useState } from "react";
import type { ReactNode } from "react";
import { api, can, type Config, type Model } from "./api";
import { testCallMarker } from "./testCallHint";

type ModelTest = {
  ok: boolean;
  status: number;
  latency_ms: number;
  provider?: string;
  upstream_model?: string;
  error_code?: string;
  error?: string;
  request_id: string;
  target_index?: number;
  attempts?: {
    number: number;
    provider: string;
    upstream_model: string;
    status: number;
    failed: boolean;
  }[];
  attempts_truncated?: boolean;
};

export type ModelTestResult =
  ModelTest | "running" | { failed: string; status?: number };

export async function runModelTest(
  id: string,
  csrf: string,
  signal?: AbortSignal,
  targetIndex?: number,
): Promise<Exclude<ModelTestResult, "running">> {
  const query = targetIndex === undefined ? "" : `?target_index=${targetIndex}`;
  try {
    const mark = testCallMarker();
    const result = await api<ModelTest>(
      `/models/${encodeURIComponent(id)}/test${query}`,
      { method: "POST", signal },
      csrf,
    );
    if (!signal?.aborted) mark(result.request_id);
    return result;
  } catch (e) {
    const error = e as Error & { status?: number };
    return { failed: error.message, status: error.status };
  }
}

export function modelTestAvailable(config: Config | null, model: Model) {
  if (
    !config ||
    config.features.model_test === false ||
    !can(config, "models:manage") ||
    model.id.endsWith("/*")
  )
    return false;
  if (
    ((model.alias_of || model.follows) && !config.features.model_aliases) ||
    (model.follows &&
      (!config.features.model_follows || !model.follow_resolution?.serving))
  )
    return false;
  const canonicalID = model.alias_of || model.follow_resolution?.model;
  const canonical = canonicalID
    ? config.models.find((m) => m.id === canonicalID)
    : model.follows
      ? undefined
      : model;
  return (
    !!canonical &&
    (!canonicalID || !canonical.disabled) &&
    (!canonical.capabilities?.length ||
      canonical.capabilities.includes("chat") ||
      canonical.capabilities.includes("embeddings"))
  );
}

export function ModelTestLine({ result }: { result?: ModelTestResult }) {
  if (!result || result === "running") return null;
  if ("failed" in result)
    return (
      <p className="model-test bad" role="alert">
        {result.failed}
      </p>
    );
  return (
    <p
      className={"model-test " + (result.ok ? "good" : "bad")}
      role="status"
      title={`Request ${result.request_id}`}
    >
      {result.ok
        ? `Connected · ${result.latency_ms} ms · ${result.provider || "?"}${result.upstream_model ? ` · ${result.upstream_model}` : ""}`
        : `Failed · ${result.status} ${result.error_code || ""} · ${result.error || ""}`}
    </p>
  );
}

export function TestSavedModel({
  id,
  csrf,
  disabled,
  initialResult,
  children,
}: {
  id: string;
  csrf: string;
  disabled: boolean;
  initialResult?: ModelTestResult;
  children?: (result?: ModelTestResult) => ReactNode;
}) {
  const [result, setResult] = useState(initialResult);
  const active = useRef<AbortController | null>(null);
  useEffect(() => () => active.current?.abort(), []);
  async function test() {
    const abort = new AbortController();
    active.current = abort;
    setResult("running");
    const next = await runModelTest(id, csrf, abort.signal);
    if (!abort.signal.aborted) setResult(next);
  }

  if (disabled)
    return (
      <>
        {children?.()}
        <small>Enable this alias to test it.</small>
      </>
    );
  return (
    <>
      {children?.(result)}
      <button
        type="button"
        className="text-button"
        aria-label={`Test ${id}`}
        disabled={result === "running"}
        onClick={() => void test()}
      >
        {result === "running" ? "Testing…" : "Test it"}
      </button>
      <ModelTestLine result={result} />
    </>
  );
}
