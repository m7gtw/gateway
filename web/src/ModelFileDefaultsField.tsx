import type { Model } from "./api";
import {
  documentLayers,
  filePageBounds,
  fileResolutions,
  fileSheetBounds,
  numberFromText,
  spreadsheetLayers,
  toggledLayer,
  visibleCellsPattern,
  withFileDefaults,
  type ModelFileDefaults,
} from "./modelFileDefaults.ts";
import { Help } from "./Help";

const layerLabels: Record<string, string> = {
  page_image: "Page image",
  page_text: "Page text",
  data: "Data",
  formulas: "Formulas",
  visual: "Visual",
};

// Alias-level default file slice and resolution on Gemini targets: a
// cost control, since the provider tokenizes and bills only the slice. Shown
// while the flag is on, or when a stored value would otherwise be invisible.
export function ModelFileDefaultsField({
  model,
  enabled,
  onChange,
}: {
  model: Model;
  enabled: boolean;
  onChange: (model: Model) => void;
}) {
  if (!enabled && !model.file_defaults) return null;
  const defaults = model.file_defaults || {};
  const change = (patch: ModelFileDefaults) =>
    onChange(withFileDefaults(model, { ...defaults, ...patch }));
  const numberField = (
    label: string,
    value: number | undefined,
    bounds: { min: number; max: number },
    patch: (n: number | undefined) => ModelFileDefaults,
  ) => (
    <label>
      {label}
      <input
        type="number"
        min={bounds.min}
        max={bounds.max}
        step={1}
        value={value ?? ""}
        placeholder="Not set"
        onChange={(e) => change(patch(numberFromText(e.target.value)))}
      />
    </label>
  );
  return (
    <fieldset className="target-routing" aria-label="File defaults">
      <legend>
        File defaults
        <Help>
          On Gemini targets, the slice and media resolution a file part gets
          when the request names none. The provider tokenizes and bills only the
          slice. A value the request names always wins.
        </Help>
      </legend>
      {!enabled && (
        <small>
          {"File defaults disabled; the values are stored but not applied"}
        </small>
      )}
      <label>
        Resolution
        <select
          value={defaults.resolution || ""}
          onChange={(e) =>
            change({
              resolution: (e.target.value ||
                undefined) as ModelFileDefaults["resolution"],
            })
          }
        >
          <option value="">Not set</option>
          {fileResolutions.map((r) => (
            <option key={r} value={r}>
              {r[0].toUpperCase() + r.slice(1)}
            </option>
          ))}
        </select>
      </label>
      {numberField("First page", defaults.start_page, filePageBounds, (n) => ({
        start_page: n,
      }))}
      {numberField("Last page", defaults.end_page, filePageBounds, (n) => ({
        end_page: n,
      }))}
      <fieldset className="target-routing" aria-label="Document layers">
        <legend>Document layers</legend>
        {documentLayers.map((layer) => (
          <label key={layer}>
            <input
              type="checkbox"
              checked={Boolean(defaults.document_layers?.includes(layer))}
              onChange={(e) =>
                change({
                  document_layers: toggledLayer(
                    documentLayers,
                    defaults.document_layers,
                    layer,
                    e.target.checked,
                  ),
                })
              }
            />
            {layerLabels[layer]}
          </label>
        ))}
      </fieldset>
      {numberField("Sheet", defaults.sheet_index, fileSheetBounds, (n) => ({
        sheet_index: n,
      }))}
      <label>
        Visible cells
        <input
          value={defaults.visible_cells ?? ""}
          placeholder="A1:F200"
          pattern={visibleCellsPattern.source.slice(1, -1)}
          onChange={(e) => change({ visible_cells: e.target.value })}
        />
      </label>
      <fieldset className="target-routing" aria-label="Spreadsheet layers">
        <legend>Spreadsheet layers</legend>
        {spreadsheetLayers.map((layer) => (
          <label key={layer}>
            <input
              type="checkbox"
              checked={Boolean(defaults.spreadsheet_layers?.includes(layer))}
              onChange={(e) =>
                change({
                  spreadsheet_layers: toggledLayer(
                    spreadsheetLayers,
                    defaults.spreadsheet_layers,
                    layer,
                    e.target.checked,
                  ),
                })
              }
            />
            {layerLabels[layer]}
          </label>
        ))}
      </fieldset>
    </fieldset>
  );
}
