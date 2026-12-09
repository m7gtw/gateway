// The statements that turn the D1 index (kb, FTS5) into the sections
// build-knowledge.mjs wrote, touching only what changed (2026-11-28: a full
// reload per deploy used most of the free plan's daily rows written).
//
//   node site/scripts/kb-diff.mjs <knowledge.json> <sections.json> <count.json> <out.sql>
//
// sections.json and count.json are `wrangler d1 execute --json` answers to
// "SELECT rowid, h FROM kb_section" and "SELECT count(*) AS n FROM kb".
// When kb holds rows that kb_section does not describe (the index loaded
// before this table existed), the first run replaces everything once.
import { readFileSync, writeFileSync } from "node:fs";
import { createHash } from "node:crypto";

const q = (s) => `'${String(s).replace(/'/g, "''")}'`;
export const sectionHash = (c) => createHash("sha256").update(JSON.stringify([c.path, c.title, c.heading, c.body])).digest("hex");

/** SQL and counts that make kb hold exactly `chunks`, given the rows D1 describes now. */
export function diffStatements(chunks, existing, kbCount, hash) {
  const insert = (rowid, c, h) => [
    `INSERT INTO kb (rowid, path, title, heading, body) VALUES (${rowid}, ${q(c.path)}, ${q(c.title)}, ${q(c.heading)}, ${q(c.body)});`,
    `INSERT INTO kb_section (rowid, h) VALUES (${rowid}, ${q(h)});`,
  ];
  const meta = [
    `INSERT INTO kb_meta (key, value) VALUES ('hash', ${q(hash)}) ON CONFLICT(key) DO UPDATE SET value = excluded.value;`,
    `INSERT INTO kb_meta (key, value) VALUES ('chunks', ${q(String(chunks.length))}) ON CONFLICT(key) DO UPDATE SET value = excluded.value;`,
  ];
  if (kbCount !== existing.length) {
    const sql = ["DELETE FROM kb;", "DELETE FROM kb_section;", ...chunks.flatMap((c, i) => insert(i + 1, c, sectionHash(c))), ...meta];
    return { sql, full: true, removed: kbCount, added: chunks.length };
  }
  // Multisets: two identical sections are two rows.
  const pool = new Map();
  for (const { rowid, h } of existing) (pool.get(h) ?? pool.set(h, []).get(h)).push(rowid);
  const added = [];
  for (const c of chunks) {
    const h = sectionHash(c);
    const rows = pool.get(h);
    if (rows?.length) rows.pop();
    else added.push([c, h]);
  }
  const removed = [...pool.values()].flat().sort((a, b) => a - b);
  let next = existing.reduce((m, r) => Math.max(m, r.rowid), 0);
  const sql = [];
  for (let i = 0; i < removed.length; i += 200) {
    const ids = removed.slice(i, i + 200).join(", ");
    sql.push(`DELETE FROM kb WHERE rowid IN (${ids});`, `DELETE FROM kb_section WHERE rowid IN (${ids});`);
  }
  for (const [c, h] of added) sql.push(...insert(++next, c, h));
  if (sql.length) sql.push(...meta);
  return { sql, full: false, removed: removed.length, added: added.length };
}

const results = (file) => JSON.parse(readFileSync(file, "utf8"))[0].results;

if (process.argv[1] && import.meta.url === new URL(`file://${process.argv[1]}`).href) {
  const [knowledge, sections, count, out] = process.argv.slice(2);
  const { hash, chunks } = JSON.parse(readFileSync(knowledge, "utf8"));
  const existing = results(sections).map((r) => ({ rowid: Number(r.rowid), h: String(r.h) }));
  const kbCount = Number(results(count)[0]?.n ?? 0);
  const d = diffStatements(chunks, existing, kbCount, hash);
  writeFileSync(out, d.sql.length ? `${d.sql.join("\n")}\n` : "");
  console.log(`${d.full ? "full reload" : "incremental"}: ${d.removed} removed, ${d.added} added, ${d.sql.length} statements`);
}
