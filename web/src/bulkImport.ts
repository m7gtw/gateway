export type BulkRow = { name: string; role: string; team_ids: string[] };

// Parses "name,role,team_a;team_b" lines. A header line starting with "name"
// is skipped; quoted fields are not supported on purpose, so a name with a
// comma is reported instead of being split silently.
export function parseBulkCSV(text: string): {
  rows: BulkRow[];
  errors: string[];
} {
  const rows: BulkRow[] = [];
  const errors: string[] = [];
  const lines = text
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter(Boolean);
  lines.forEach((line, index) => {
    if (index === 0 && /^name\s*,/i.test(line)) return;
    const cells = line.split(",").map((cell) => cell.trim());
    if (cells.length < 2 || cells.length > 3 || line.includes('"')) {
      errors.push(`Line ${index + 1}: expected name,role[,team_a;team_b]`);
      return;
    }
    const [name, role, teams = ""] = cells;
    rows.push({
      name,
      role,
      team_ids: teams
        .split(";")
        .map((team) => team.trim())
        .filter(Boolean),
    });
  });
  if (rows.length > 200) errors.push("At most 200 rows per import");
  return { rows, errors };
}

export function newIdempotencyKey(): string {
  const bytes = new Uint8Array(12);
  crypto.getRandomValues(bytes);
  return (
    "import-" +
    Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("")
  );
}
