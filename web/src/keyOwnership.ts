import { useEffect, useState } from "react";
import { api } from "./api";

export type Project = {
  id: string;
  name: string;
  team_id: string;
  organization_id: string;
  source: "yaml" | "console";
  version: number;
  disabled: boolean;
};

export function useKeyLookup<T>(path: string, scope: string) {
  const [result, setResult] = useState<{
    path: string;
    scope: string;
    data?: T;
    error?: string;
  }>();
  useEffect(() => {
    setResult(undefined);
    if (!path) return;
    const controller = new AbortController();
    void api<T>(path, { signal: controller.signal })
      .then((data) => {
        if (!controller.signal.aborted) setResult({ path, scope, data });
      })
      .catch((e: Error) => {
        if (!controller.signal.aborted)
          setResult({ path, scope, error: e.message });
      });
    return () => controller.abort();
  }, [path, scope]);
  return result?.path === path && result.scope === scope ? result : undefined;
}
