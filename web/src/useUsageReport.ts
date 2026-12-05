import { featureAvailable, featureAccessKey } from "./featureAccess";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config, type Report } from "./api";
import {
  analyticsQuery,
  dropMergedP95,
  type AnalyticsFilters,
} from "./analyticsQuery";

// Every request owns its abort controller. A previous selection can never
// replace the current selection, even when its server finishes later.
export function useUsageReport(
  config: Config | null,
  filters: AnalyticsFilters,
) {
  const [report, setReport] = useState<Report | null>(null);
  const [loading, setLoading] = useState(false),
    [error, setError] = useState("");
  // The server's error code of the last failure ("entitlement_forbidden"
  // when the feature plans close the read of a whole organization).
  const [errorCode, setErrorCode] = useState("");
  const [refresh, setRefresh] = useState(0);
  const selection = JSON.stringify([
    filters,
    config?.features.usage_tags,
    featureAccessKey(config),
  ]);
  const previous = useRef("");
  useEffect(() => {
    if (
      !featureAvailable(config, "usage_analytics") ||
      !can(config, "analytics:read")
    ) {
      setReport(null);
      return;
    }
    const controller = new AbortController();
    if (selection !== previous.current) setReport(null);
    previous.current = selection;
    setLoading(true);
    setError("");
    setErrorCode("");
    try {
      void api<Report>("/analytics?" + analyticsQuery(filters), {
        signal: controller.signal,
      })
        .then((value) => {
          if (controller.signal.aborted) return;
          if (
            !value?.summary ||
            !Array.isArray(value.timeline) ||
            ![
              "requests",
              "success",
              "errors",
              "average_latency_ms",
              "p95_latency_ms",
              "input_tokens",
              "output_tokens",
              "token_reports",
            ].every((key) => {
              const n = value.summary[key as keyof Report["summary"]];
              return typeof n === "number" && Number.isFinite(n) && n >= 0;
            }) ||
            ![
              "by_model",
              "by_provider",
              "by_principal",
              "by_team",
              "by_key",
              "by_operation",
              "recent",
            ].every((key) => Array.isArray(value[key as keyof Report])) ||
            !Number.isFinite(new Date(value.from).getTime()) ||
            !Number.isFinite(new Date(value.to).getTime())
          )
            throw new Error("Invalid analytics response");
          setReport(dropMergedP95(value));
        })
        .catch((cause: Error) => {
          if (!controller.signal.aborted) {
            setErrorCode(
              (cause as { body?: { error?: { code?: string } } }).body?.error
                ?.code || "",
            );
            setError(cause.message);
            setReport(null);
          }
        })
        .finally(() => {
          if (!controller.signal.aborted) setLoading(false);
        });
    } catch (cause) {
      setError((cause as Error).message);
      setReport(null);
      setLoading(false);
    }
    return () => controller.abort();
  }, [
    selection,
    refresh,
    config?.features.usage_analytics,
    config?.features.usage_tags,
    config?.permissions.join(","),
  ]);
  return {
    report: selection === previous.current ? report : null,
    loading,
    error: selection === previous.current ? error : "",
    errorCode: selection === previous.current ? errorCode : "",
    reload: () => setRefresh((v) => v + 1),
  };
}
