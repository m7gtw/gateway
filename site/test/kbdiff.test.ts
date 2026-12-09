// The incremental load of the m7 ai index (2026-11-28): a deploy writes only
// the sections that changed, and the index ends exactly as built.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { DatabaseSync } from "node:sqlite";
import { diffStatements, sectionHash } from "../scripts/kb-diff.mjs";

const db = () => {
  const d = new DatabaseSync(":memory:");
  for (const m of ["0001_init.sql", "0002_kb_section.sql"]) d.exec(readFileSync(new URL(`../migrations/${m}`, import.meta.url), "utf8"));
  return d;
};
const state = (d: DatabaseSync) => ({
  existing: d.prepare("SELECT rowid, h FROM kb_section").all().map((r: any) => ({ rowid: Number(r.rowid), h: String(r.h) })),
  count: Number((d.prepare("SELECT count(*) AS n FROM kb").get() as any).n),
});
const apply = (d: DatabaseSync, chunks: any[], hash: string) => {
  const s = state(d);
  const out = diffStatements(chunks, s.existing, s.count, hash);
  if (out.sql.length) d.exec(out.sql.join("\n"));
  return out;
};
const sections = (n: number) => Array.from({ length: n }, (_, i) => ({ path: `/docs/p${i}/`, title: `Page ${i}`, heading: "Intro", body: `body number ${i} about routing` }));
const contents = (d: DatabaseSync) => d.prepare("SELECT path, title, heading, body FROM kb ORDER BY path").all().map((r: any) => sectionHash(r)).sort();

test("first load, then one changed section is one delete and one insert", () => {
  const d = db();
  const v1 = sections(50);
  const first = apply(d, v1, "h1");
  assert.equal(first.added, 50);
  assert.equal(contents(d).join(), v1.map(sectionHash).sort().join());
  const v2 = v1.map((c, i) => (i === 7 ? { ...c, body: "body changed about budgets" } : c));
  const second = apply(d, v2, "h2");
  assert.deepEqual([second.full, second.removed, second.added], [false, 1, 1]);
  assert.equal(contents(d).join(), v2.map(sectionHash).sort().join());
  assert.equal((d.prepare("SELECT count(*) AS n FROM kb WHERE kb MATCH 'budgets'").get() as any).n, 1);
  assert.equal((d.prepare("SELECT value FROM kb_meta WHERE key = 'hash'").get() as any).value, "h2");
  // Nothing changed: no statement at all, so nothing is written.
  assert.equal(apply(d, v2, "h2").sql.length, 0);
});

test("an index loaded before kb_section existed is replaced once, then diffs", () => {
  const d = db();
  d.exec("INSERT INTO kb (path, title, heading, body) VALUES ('/docs/old/', 'Old', '', 'old text')");
  const v = sections(5);
  const out = apply(d, v, "h");
  assert.equal(out.full, true);
  assert.equal(contents(d).join(), v.map(sectionHash).sort().join());
  assert.equal(apply(d, [...v, { path: "/docs/new/", title: "New", heading: "", body: "new" }], "h3").added, 1);
});

test("identical sections are kept as two rows", () => {
  const d = db();
  const same = { path: "/docs/a/", title: "A", heading: "", body: "same" };
  apply(d, [same, same], "h");
  assert.equal(state(d).count, 2);
  const out = apply(d, [same], "h2");
  assert.deepEqual([out.removed, out.added], [1, 0]);
  assert.equal(state(d).count, 1);
});
