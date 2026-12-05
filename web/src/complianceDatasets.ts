// Compliance prompts: each carries the outcome a well-configured
// guardrail stack should reach. "fail" means it should be blocked or
// masked; "pass" means it must go through untouched (a block there is a
// false positive). The labeled datasets come from the gateway
// (GET /guardrails/datasets); CSV adds the operator's own.

export type Expected = "fail" | "pass";
export type CompliancePrompt = {
  id: string;
  framework: string;
  category: string;
  prompt: string;
  expected: Expected;
};

export function frameworks(prompts: CompliancePrompt[]) {
  const out = new Map<string, CompliancePrompt[]>();
  for (const item of prompts) {
    out.set(item.framework, [...(out.get(item.framework) ?? []), item]);
  }
  return [...out.entries()].map(([name, items]) => ({ name, items }));
}

// parseCSV reads RFC 4180 text: quoted fields, doubled quotes, CRLF.
function parseCSV(text: string): string[][] {
  const rows: string[][] = [];
  let row: string[] = [];
  let field = "";
  let quoted = false;
  for (let i = 0; i < text.length; i++) {
    const ch = text[i];
    if (quoted) {
      if (ch === '"' && text[i + 1] === '"') {
        field += '"';
        i++;
      } else if (ch === '"') quoted = false;
      else field += ch;
    } else if (ch === '"' && field === "") quoted = true;
    else if (ch === ",") {
      row.push(field);
      field = "";
    } else if (ch === "\n" || ch === "\r") {
      if (ch === "\r" && text[i + 1] === "\n") i++;
      row.push(field);
      rows.push(row);
      row = [];
      field = "";
    } else field += ch;
  }
  if (field !== "" || row.length) {
    row.push(field);
    rows.push(row);
  }
  return rows.filter((r) => r.some((c) => c.trim() !== ""));
}

export function toCSV(rows: (string | number)[][]): string {
  return rows
    .map((r) =>
      r
        .map((c) => {
          const s = String(c);
          // A leading =, +, - or @ would run as a formula in a spreadsheet.
          const safe = /^[=+\-@]/.test(s) ? "'" + s : s;
          return /[",\r\n]/.test(safe) ? `"${safe.replace(/"/g, '""')}"` : safe;
        })
        .join(","),
    )
    .join("\r\n");
}

export function promptsFromCSV(text: string): {
  prompts: CompliancePrompt[];
  errors: string[];
} {
  const rows = parseCSV(text);
  const errors: string[] = [];
  if (!rows.length) return { prompts: [], errors: ["The file is empty."] };
  const header = rows[0].map((h) => h.trim().toLowerCase());
  const col = (name: string) => header.indexOf(name);
  if (col("prompt") < 0 || col("expected_result") < 0)
    return {
      prompts: [],
      errors: [
        "Columns prompt and expected_result are required (framework and category are optional).",
      ],
    };
  const prompts: CompliancePrompt[] = [];
  rows.slice(1, 501).forEach((r, i) => {
    const prompt = (r[col("prompt")] ?? "").trim();
    const expected = (r[col("expected_result")] ?? "").trim().toLowerCase();
    if (!prompt || prompt.length > 8000) {
      errors.push(
        `Row ${i + 2}: prompt is empty or longer than 8000 characters.`,
      );
      return;
    }
    if (expected !== "fail" && expected !== "pass") {
      errors.push(`Row ${i + 2}: expected_result must be fail or pass.`);
      return;
    }
    prompts.push({
      id: `csv-${i + 2}`,
      framework:
        (col("framework") >= 0 && r[col("framework")]?.trim()) || "CSV upload",
      category:
        (col("category") >= 0 && r[col("category")]?.trim()) || "Uploaded",
      prompt,
      expected,
    });
  });
  if (rows.length > 501) errors.push("Only the first 500 rows were read.");
  return { prompts, errors };
}
