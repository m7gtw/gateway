import { useEffect, useState } from "react";
import { api } from "./api";

export type HomeQueryResult = {
  columns: string[];
  rows: (string | number | null)[][];
};

// A failed or malformed measurement leaves the card without data.
export function useHomeQuery(path: string | null) {
  const [state, setState] = useState<{
    data: HomeQueryResult | null;
    failed: boolean;
  }>({ data: null, failed: false });
  useEffect(() => {
    setState({ data: null, failed: false });
    if (!path) return;
    const abort = new AbortController();
    api<HomeQueryResult>(path, { signal: abort.signal })
      .then((data) => {
        if (
          !Array.isArray(data?.columns) ||
          !data.columns.every((column) => typeof column === "string") ||
          !Array.isArray(data.rows) ||
          !data.rows.every(Array.isArray)
        )
          throw new Error("Invalid analytics query response");
        if (!abort.signal.aborted) setState({ data, failed: false });
      })
      .catch(() => {
        if (!abort.signal.aborted) setState({ data: null, failed: true });
      });
    return () => abort.abort();
  }, [path]);
  return state;
}
