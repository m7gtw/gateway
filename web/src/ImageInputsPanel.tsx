import { useEffect, useState } from "react";
import { api, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";

// Image input translation per target and the server-side download
// bounds, read-only (YAML image_inputs.download).
export type ImageInputsStatus = {
  image_input_translation: boolean;
  image_url_download: boolean;
  // The image_inputs block under its own name.
  image_inputs: {
    download: {
      max_bytes: number;
      timeout: string;
      max_redirects: number;
      max_images: number;
    };
    reference_prefixes: string[];
  };
  references: Record<string, string>;
};

export function validImageInputsStatus(v: unknown): v is ImageInputsStatus {
  const s = v as ImageInputsStatus;
  return (
    !!s &&
    typeof s.image_input_translation === "boolean" &&
    typeof s.image_url_download === "boolean" &&
    !!s.image_inputs?.download &&
    Array.isArray(s.image_inputs.reference_prefixes) &&
    Number.isSafeInteger(s.image_inputs.download.max_bytes) &&
    typeof s.image_inputs.download.timeout === "string" &&
    Number.isSafeInteger(s.image_inputs.download.max_redirects) &&
    Number.isSafeInteger(s.image_inputs.download.max_images) &&
    !!s.references &&
    typeof s.references === "object"
  );
}

export function ImageInputsPanel({ config }: { config: Config }) {
  const [data, setData] = useState<ImageInputsStatus | null>(null);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [revision, setRevision] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    let active = true;
    setLoading(true);
    setError("");
    void api<unknown>("/image-inputs", { signal: controller.signal })
      .then((v) => {
        if (!active) return;
        if (!validImageInputsStatus(v)) {
          setData(null);
          setError("unexpected answer");
          return;
        }
        setData(v);
      })
      .catch((e: Error) => {
        if (active) {
          setData(null);
          setError(e.message);
        }
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
      controller.abort();
    };
  }, [config.version, revision]);
  return (
    <InsightPanel
      title="Image inputs"
      description="How image parts reach each provider family: data URLs become the provider's bytes, references the provider fetches pass through, and any other URL to a target that needs bytes is refused unless the gateway downloads it. Settings are YAML (image_inputs.download)."
      action="Refresh image inputs"
      loading={loading}
      onRefresh={() => setRevision((v) => v + 1)}
    >
      {error && <p role="alert">Image inputs unavailable: {error}</p>}
      {data && (
        <div className="settings-list">
          <div className="setting-row">
            <div>
              <strong>Provider references</strong>
              {Object.entries(data.references)
                .sort(([a], [b]) => a.localeCompare(b))
                .map(([family, ref]) => (
                  <small key={family}>
                    {family}: {ref}
                  </small>
                ))}
              <small>
                {data.image_inputs.reference_prefixes.length
                  ? `Approved storage prefixes: ${data.image_inputs.reference_prefixes.join(", ")}`
                  : "No storage prefix approved: gs:// and s3:// references are refused."}
              </small>
              {!data.image_input_translation && (
                <small>
                  image_input_translation is off: only data URLs are sent.
                </small>
              )}
            </div>
          </div>
          <div className="setting-row">
            <div>
              <strong>
                Server-side download {data.image_url_download ? "on" : "off"}
              </strong>
              <small>
                {data.image_url_download
                  ? "https URLs for Gemini and Bedrock are downloaded with public, pinned addresses and redirects checked again."
                  : "URLs a target cannot fetch are refused with 400 image_url_requires_download."}
              </small>
              <small>
                At most {data.image_inputs.download.max_bytes} bytes per image,{" "}
                {data.image_inputs.download.max_images} images per request,{" "}
                {data.image_inputs.download.max_redirects} redirects,{" "}
                {data.image_inputs.download.timeout} per image
              </small>
            </div>
          </div>
        </div>
      )}
    </InsightPanel>
  );
}
