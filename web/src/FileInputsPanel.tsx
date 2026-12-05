import { useEffect, useState } from "react";
import { api, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import { fileDefaultsSummary } from "./modelFileDefaults.ts";
import { validFileInputsStatus, type FileInputsStatus } from "./fileInputs.ts";

const flagRows: [
  "gemini_file_inputs" | "gemini_file_defaults" | "gemini_interactions",
  string,
  string,
  string,
][] = [
  [
    "gemini_file_inputs",
    "File parts on the translated routes",
    "File parts of Chat Completions and Responses requests map to the provider's own part, with the page range, sheet, layers and resolution the request names.",
    "File parts of Chat Completions and Responses requests keep their earlier handling; a slice or resolution is not translated.",
  ],
  [
    "gemini_file_defaults",
    "Default slice per alias",
    "An alias's file defaults fill the file parts that name no slice or resolution.",
    "Stored file defaults are not applied.",
  ],
  [
    "gemini_interactions",
    "Interactions API",
    "POST /v1beta/interactions and /v1/interactions pass through to aliases with the interactions capability.",
    "The Interactions routes answer 404.",
  ],
];

export function FileInputsPanel({ config }: { config: Config }) {
  const [data, setData] = useState<FileInputsStatus | null>(null);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [revision, setRevision] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    let active = true;
    setLoading(true);
    setError("");
    void api<unknown>("/file-inputs", { signal: controller.signal })
      .then((v) => {
        if (!active) return;
        if (!validFileInputsStatus(v)) {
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
      title="File inputs"
      description="How documents, spreadsheets and other files reach Gemini targets: the slice and resolution a request names, the default an alias sets when it names none, and the references a target may read itself. Settings are YAML (file_inputs); the defaults are edited on each model."
      action="Refresh file inputs"
      loading={loading}
      onRefresh={() => setRevision((v) => v + 1)}
    >
      {error && <p role="alert">File inputs unavailable: {error}</p>}
      {data && (
        <>
          <div className="settings-list">
            {flagRows.map(([flag, title, on, off]) => (
              <div className="setting-row" key={flag}>
                <div>
                  <strong>
                    {title} {data[flag] ? "on" : "off"}
                  </strong>
                  <small>{data[flag] ? on : off}</small>
                </div>
              </div>
            ))}
            <div className="setting-row">
              <div>
                <strong>File references</strong>
                <small>
                  {data.file_inputs.reference_prefixes.length
                    ? `Approved reference prefixes: ${data.file_inputs.reference_prefixes.join(", ")}`
                    : "No reference prefix approved: files are sent inline."}
                </small>
                {!data.files_api_references && (
                  <small>
                    Organizations share the provider project: Files API URIs are
                    refused whatever the prefixes say.
                  </small>
                )}
              </div>
            </div>
            <div className="setting-row">
              <div>
                <strong>Budget reservation</strong>
                <small>
                  {data.file_inputs.page_tokens} input tokens reserved per page
                  of an inline PDF with a closed page range that names the
                  page_image layer alone, at medium resolution; low reserves
                  half, high twice.
                </small>
              </div>
            </div>
          </div>
          {data.aliases.length ? (
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>Model</th>
                    <th>File defaults</th>
                  </tr>
                </thead>
                <tbody>
                  {data.aliases.map((alias) => (
                    <tr key={alias.id}>
                      <td>{alias.id}</td>
                      <td>{fileDefaultsSummary(alias.file_defaults)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <p className="table-note">No model sets file defaults.</p>
          )}
        </>
      )}
    </InsightPanel>
  );
}
