import { appendUsageTagQuery } from "./usageTags";
import { useState } from "react";
import { Download } from "lucide-react";
import type { Report } from "./api";

export function AnalyticsExport({
  report,
  principal,
  model,
  team,
  organization = "",
  provider = "",
  keyID = "",
  operation = "",
  tags = "",
  tagDimension = "",
  disabled,
}: {
  report: Report | null;
  principal: string;
  model: string;
  team: string;
  // An organization administrator's own organization, exported whole when
  // no team is chosen.
  organization?: string;
  provider?: string;
  keyID?: string;
  operation?: string;
  tags?: string;
  tagDimension?: string;
  disabled?: boolean;
}) {
  const [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  async function download() {
    if (!report) return;
    setBusy(true);
    setError("");
    try {
      const query = new URLSearchParams({ from: report.from, to: report.to });
      for (const [key, value] of Object.entries({
        principal,
        model,
        team,
        provider,
        key_id: keyID,
        operation,
      }))
        if (value) query.set(key, value);
      if (!team && organization) query.set("organization", organization);
      appendUsageTagQuery(query, tags, tagDimension);
      const result = await fetch(`/api/v1/admin/analytics/export?${query}`, {
        credentials: "same-origin",
        cache: "no-store",
        redirect: "error",
      });
      if (
        !result.ok ||
        !result.headers.get("content-type")?.startsWith("text/csv")
      )
        throw new Error("Analytics summary export unavailable");
      const blob = await result.blob();
      if (blob.size > 2 << 20)
        throw new Error("Analytics summary exceeds export limit");
      const url = URL.createObjectURL(blob),
        link = document.createElement("a");
      link.href = url;
      link.download = "m7gtw-analytics-summary.csv";
      link.click();
      URL.revokeObjectURL(url);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="analytics-export">
      <button
        className="identity-button"
        disabled={busy || disabled || !report}
        onClick={() => void download()}
      >
        <Download size={14} />
        {busy ? "Exporting…" : "Export summary CSV"}
      </button>
      {error && <p role="alert">{error}</p>}
    </div>
  );
}
