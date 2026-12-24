import test from "node:test";
import assert from "node:assert/strict";
import {
  documentLayers,
  fileDefaultsProblem,
  fileDefaultsSummary,
  numberFromText,
  spreadsheetLayers,
  toggledLayer,
  withFileDefaults,
} from "../src/modelFileDefaults.ts";
import { validFileInputsStatus } from "../src/fileInputs.ts";
import { endpoints } from "../src/endpointCatalog.ts";
import { endpointState } from "../src/endpointReference.ts";

const alias = { id: "docs", capabilities: ["generate_content"], targets: [] };

test("an untouched alias saves without a file_defaults block", () => {
  assert.equal("file_defaults" in withFileDefaults(alias, {}), false);
  assert.equal(
    "file_defaults" in
      withFileDefaults(alias, {
        resolution: undefined,
        start_page: undefined,
        end_page: Number.NaN,
        document_layers: [],
        sheet_index: undefined,
        visible_cells: "  ",
        spreadsheet_layers: [],
      }),
    false,
  );
  assert.deepEqual(
    withFileDefaults(alias, {
      resolution: "low",
      start_page: 1,
      end_page: 5,
      document_layers: ["page_text"],
      sheet_index: 2,
      visible_cells: " A1:F200 ",
      spreadsheet_layers: ["data", "visual"],
    }).file_defaults,
    {
      resolution: "low",
      start_page: 1,
      end_page: 5,
      document_layers: ["page_text"],
      sheet_index: 2,
      visible_cells: "A1:F200",
      spreadsheet_layers: ["data", "visual"],
    },
  );
  // Clearing the last setting removes the block again.
  const stored = withFileDefaults(alias, { resolution: "high" });
  assert.equal(
    "file_defaults" in withFileDefaults(stored, { resolution: undefined }),
    false,
  );
});

test("layers keep the documented order and number fields read empty as unset", () => {
  assert.deepEqual(toggledLayer(spreadsheetLayers, ["visual"], "data", true), [
    "data",
    "visual",
  ]);
  assert.deepEqual(
    toggledLayer(
      documentLayers,
      ["page_image", "page_text"],
      "page_image",
      false,
    ),
    ["page_text"],
  );
  assert.deepEqual(
    toggledLayer(documentLayers, undefined, "page_text", false),
    [],
  );
  assert.equal(numberFromText(""), undefined);
  assert.equal(numberFromText(" "), undefined);
  assert.equal(numberFromText("12"), 12);
});

test("the form refuses what the server would", () => {
  const withDefaults = (file_defaults, extra = {}) => ({
    ...alias,
    ...extra,
    file_defaults,
  });
  assert.equal(fileDefaultsProblem(alias), "");
  assert.equal(
    fileDefaultsProblem(
      withDefaults({
        resolution: "medium",
        start_page: 1,
        end_page: 2000,
        document_layers: ["page_image", "page_text"],
        sheet_index: 10000,
        visible_cells: "AB12",
        spreadsheet_layers: ["data", "formulas", "visual"],
      }),
    ),
    "",
  );
  assert.equal(
    fileDefaultsProblem(withDefaults({ start_page: 3, end_page: 3 })),
    "",
  );
  assert.match(fileDefaultsProblem(withDefaults({})), /at least one/);
  assert.match(
    fileDefaultsProblem(withDefaults({ resolution: "ultra" })),
    /low, medium or high/,
  );
  assert.match(
    fileDefaultsProblem(withDefaults({ start_page: 0 })),
    /First page/,
  );
  assert.match(
    fileDefaultsProblem(withDefaults({ start_page: 1.5 })),
    /First page/,
  );
  assert.match(
    fileDefaultsProblem(withDefaults({ end_page: 2001 })),
    /Last page/,
  );
  assert.match(
    fileDefaultsProblem(withDefaults({ start_page: 5, end_page: 4 })),
    /cannot be before/,
  );
  assert.match(
    fileDefaultsProblem(
      withDefaults({ document_layers: ["page_text", "page_text"] }),
    ),
    /each layer once/,
  );
  assert.match(
    fileDefaultsProblem(withDefaults({ document_layers: ["data"] })),
    /page_image or page_text/,
  );
  assert.match(
    fileDefaultsProblem(withDefaults({ spreadsheet_layers: ["page_text"] })),
    /Spreadsheet layers/,
  );
  assert.match(
    fileDefaultsProblem(withDefaults({ sheet_index: 10001 })),
    /Sheet/,
  );
  for (const cells of [
    "A0",
    "ABCD1",
    "A1:",
    "A1:B",
    "1A",
    "A1;B2",
    "A12345678",
  ])
    assert.match(
      fileDefaultsProblem(withDefaults({ visible_cells: cells })),
      /Visible cells/,
      cells,
    );
  for (const cells of ["A1", "zz9", "A1:F200", "AAA1234567:ZZZ9"])
    assert.equal(
      fileDefaultsProblem(withDefaults({ visible_cells: cells })),
      "",
      cells,
    );
  assert.match(
    fileDefaultsProblem(
      withDefaults({ resolution: "low" }, { auto_route: {} }),
    ),
    /auto route/,
  );
  assert.match(
    fileDefaultsProblem(
      withDefaults({ resolution: "low" }, { alias_of: "other" }),
    ),
    /alias of another model/,
  );
});

test("a stored default reads as one line", () => {
  assert.equal(
    fileDefaultsSummary({
      resolution: "low",
      start_page: 1,
      end_page: 5,
      document_layers: ["page_text"],
      sheet_index: 2,
      visible_cells: "A1:F200",
      spreadsheet_layers: ["data", "visual"],
    }),
    "low resolution · pages 1-5 · document layers page_text · sheet 2 · cells A1:F200 · spreadsheet layers data, visual",
  );
  assert.equal(fileDefaultsSummary({ start_page: 3 }), "from page 3");
  assert.equal(fileDefaultsSummary({ end_page: 9 }), "up to page 9");
});

test("the file inputs answer is checked before it is shown", () => {
  const status = {
    gemini_file_inputs: true,
    gemini_file_defaults: false,
    gemini_interactions: true,
    file_inputs: { reference_prefixes: ["gs://docs/"], page_tokens: 560 },
    files_api_references: true,
    aliases: [{ id: "docs", file_defaults: { resolution: "low" } }],
  };
  assert.equal(validFileInputsStatus(status), true);
  assert.equal(validFileInputsStatus({ ...status, aliases: [] }), true);
  assert.equal(validFileInputsStatus(null), false);
  assert.equal(
    validFileInputsStatus({ ...status, gemini_interactions: "yes" }),
    false,
  );
  assert.equal(
    validFileInputsStatus({
      ...status,
      file_inputs: { reference_prefixes: [1], page_tokens: 560 },
    }),
    false,
  );
  assert.equal(
    validFileInputsStatus({
      ...status,
      file_inputs: { reference_prefixes: [], page_tokens: "560" },
    }),
    false,
  );
  assert.equal(
    validFileInputsStatus({ ...status, files_api_references: undefined }),
    false,
  );
  assert.equal(
    validFileInputsStatus({ ...status, aliases: [{ id: "docs" }] }),
    false,
  );
});

test("the Interactions routes and the file inputs view follow their flags", () => {
  const interactions = endpoints.filter((e) =>
    e.path.includes("/interactions"),
  );
  assert.equal(interactions.length, 8);
  for (const e of interactions) {
    assert.equal(e.scope, "route:interactions");
    assert.equal(e.capability, "interactions");
  }
  const view = endpoints.find((e) => e.path === "/api/v1/admin/file-inputs");
  const config = (features) => ({
    features,
    models: [],
    permissions: [],
    inference_capability_flags: { interactions: "gemini_interactions" },
  });
  assert.equal(endpointState(view, config({})), "Disabled by flag");
  for (const flag of [
    "gemini_file_inputs",
    "gemini_file_defaults",
    "gemini_interactions",
  ])
    assert.notEqual(
      endpointState(view, config({ [flag]: true })),
      "Disabled by flag",
      flag,
    );
  assert.equal(endpointState(interactions[0], config({})), "Disabled by flag");
  assert.equal(
    endpointState(interactions[0], config({ gemini_interactions: true })),
    "No model configured",
  );
});
