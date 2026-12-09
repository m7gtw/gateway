// The m7 ai feature document and its index: generated from the
// repository at every site build, so m7 ai answers from the same text the
// docs site publishes and never drifts from it.
//
//   node site/scripts/build-knowledge.mjs
//
// Reads every page docs-site/navigation.mjs publishes (docs/*.md), splits
// it into sections, and writes to site/build/ (ignored by Git):
//   features.md     the feature document, one file, for reading and review
//   knowledge.sql   the statements that replace the D1 table kb (FTS5), all at once
//   knowledge.json  the sections and the hash; deploy-site.sh loads only the
//                   sections that changed (site/scripts/kb-diff.mjs)
//   knowledge.hash  the content hash; scripts/deploy-site.sh skips the load
//                   when D1 already holds it
import { readFileSync, writeFileSync, mkdirSync } from "node:fs";
import { createHash } from "node:crypto";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";

const repo = join(dirname(fileURLToPath(import.meta.url)), "..", "..");
const { navigation } = await import(join(repo, "docs-site", "navigation.mjs"));
const out = join(repo, "site", "build");
mkdirSync(out, { recursive: true });

// Same slug rule as docs-site/astro.config.mjs.
const pageSlug = (name) => name.split("/").pop().toLowerCase().replace(/[^a-z0-9_\- ]/g, "").replace(/ /g, "-");
const MAX = 2400;
const MIN = 700;
// The design-system pages describe this site's own look, not the gateway.
const SKIP = new Set(["design"]);

/** `pattern` removed from `text` until none is left, so the text around a
 * removed match never joins into a new one ("<<b>script>"). */
function removeAll(text, pattern) {
  let out = text;
  let previous;
  do {
    previous = out;
    out = out.replace(pattern, "");
  } while (out !== previous);
  return out;
}

/** Markdown to the plain text the index keeps: no code walls, links as words. */
function plain(md) {
  const text = removeAll(md, /<!--[\s\S]*?-->/g)
    .replace(/^\*\*Last updated:\*\*.*$/gm, "")
    .replace(/```[^\n]*\n([\s\S]*?)```/g, (_, code) => (code.length > 600 ? "[code example in the page]\n" : `${code}\n`))
    .replace(/!\[[^\]]*\]\([^)]*\)/g, "")
    .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1");
  return removeAll(text, /<[^>]+>/g)
    .replace(/^\s*\|?\s*:?-{3,}.*$/gm, "")
    .replace(/[ \t]+/g, " ")
    .replace(/\n{3,}/g, "\n\n")
    .trim();
}

function split(text) {
  if (text.length <= MAX) return [text];
  const parts = [];
  let cur = "";
  for (const para of text.split(/\n\n+/)) {
    if (cur && cur.length + para.length + 2 > MAX) {
      parts.push(cur);
      cur = "";
    }
    cur = cur ? `${cur}\n\n${para}` : para;
    while (cur.length > MAX * 1.5) {
      parts.push(cur.slice(0, MAX));
      cur = cur.slice(MAX);
    }
  }
  if (cur) parts.push(cur);
  return parts;
}

const chunks = [];
for (const section of navigation) {
  if (SKIP.has(section.slug)) continue;
  const files = [...(section.items || []), ...(section.groups || []).flatMap((g) => g.items)];
  for (const file of files) {
    const md = readFileSync(join(repo, "docs", `${file}.md`), "utf8");
    const path = `/docs/${section.slug}/${pageSlug(file)}/`;
    const title = (md.match(/^# (.+)$/m)?.[1] || file).trim();
    // Short sections join the next one, so each indexed row carries enough
    // text to answer from, and the index stays small (D1 free plan writes).
    let heading = "";
    let buf = [];
    const flush = (force) => {
      const text = plain(buf.join("\n"));
      if (!force && text.length < MIN) return;
      if (text.length >= 40) for (const body of split(text)) chunks.push({ path, title, heading: heading.slice(0, 200), body });
      buf = [];
      heading = "";
    };
    for (const line of md.split("\n")) {
      const h = line.match(/^#{2,3} (.+)$/);
      if (h) {
        flush(false);
        const name = h[1].replace(/[`*_]/g, "").trim();
        heading = heading ? `${heading} · ${name}` : name;
        buf.push(`${name}.`);
      } else if (!/^# /.test(line)) buf.push(line);
    }
    flush(true);
  }
}

// One summary of the benchmark, from the recorded data, so "is it faster than
// other gateways?" finds an answer in plain words (the reproduction page is
// mostly tables).
{
  const data = JSON.parse(readFileSync(join(repo, "docs", "benchmarks", "reproduction.json"), "utf8"));
  const cell = data.headline_cell;
  const rows = data.entrants
    .filter((e) => e.cells[cell]?.added_latency_p99_us != null)
    .map((e) => ({ name: e.ours ? `m7gtw (${e.id === "m7gtw-current" ? "current build" : "October build"}, ${e.version})` : `${e.display} ${e.version}`, p99: e.cells[cell].added_latency_p99_us, p50: e.cells[cell].added_latency_p50_us, rps: e.cells[cell].frontier?.none?.rps, mib: Math.round(e.cells[cell].steady_state_rss_mib), date: e.measured_at.slice(0, 10) }))
    .sort((a, b) => a.p99 - b.p99);
  const body = [
    `How fast is m7gtw compared with other AI gateways? A private run of the public ${data.method.name} (${data.method.url}), ${data.method.date}, each gateway on its own AWS m7g.4xlarge box, four gateway cores, an instant mock upstream, cell ${cell.replaceAll(">", " to ")}. It measures the latency and CPU the gateway adds per request, its throughput and its memory.`,
    (() => {
      const others = rows.filter((r) => !r.name.startsWith("m7gtw"));
      const ours = rows.find((r) => r.name.startsWith("m7gtw (current"));
      const ahead = others.filter((r) => r.p99 < ours.p99).map((r) => r.name);
      const behind = others.filter((r) => r.p99 >= ours.p99).length;
      return `Ranking by added p99 latency, lowest first: ${rows.filter((r) => !r.name.includes("October")).map((r, i) => `${i + 1}. ${r.name}`).join("; ")}. The current m7gtw build adds less latency than ${behind} of the ${others.length} other gateways and more than ${ahead.join(" and ") || "none"}.`;
    })(),
    ...rows.map((r) => `${r.name}: adds ${r.p99} microseconds at p99 and ${r.p50} at p50, ${r.rps ?? "no"} requests per second without failures, ${r.mib} MiB under load (measured ${r.date}).`),
  ].join("\n");
  chunks.push({ path: "/docs/benchmarks/reproduction/", title: "Gateway benchmark reproduction", heading: "Summary: speed, latency and throughput compared with other gateways", body });
}

const q = (s) => `'${s.replace(/'/g, "''")}'`;
const hash = createHash("sha256").update(JSON.stringify(chunks)).digest("hex");
const sql = [
  "DELETE FROM kb;",
  ...chunks.map((c) => `INSERT INTO kb (path, title, heading, body) VALUES (${q(c.path)}, ${q(c.title)}, ${q(c.heading)}, ${q(c.body)});`),
  `INSERT INTO kb_meta (key, value) VALUES ('hash', ${q(hash)}) ON CONFLICT(key) DO UPDATE SET value = excluded.value;`,
  `INSERT INTO kb_meta (key, value) VALUES ('chunks', ${q(String(chunks.length))}) ON CONFLICT(key) DO UPDATE SET value = excluded.value;`,
].join("\n");
writeFileSync(join(out, "knowledge.sql"), `${sql}\n`);
writeFileSync(join(out, "knowledge.hash"), `${hash}\n`);
writeFileSync(join(out, "knowledge.json"), JSON.stringify({ hash, chunks }));
const doc = [
  "# m7gtw features: the m7 ai knowledge document",
  "",
  `Generated by site/scripts/build-knowledge.mjs from the published documentation: ${chunks.length} sections. Do not edit; change docs/ instead.`,
  "",
  ...chunks.map((c) => `## ${c.title}${c.heading ? ` › ${c.heading}` : ""}\n\n${c.path}\n\n${c.body}\n`),
].join("\n");
writeFileSync(join(out, "features.md"), doc);
console.log(`build-knowledge: ${chunks.length} sections, ${Math.round(sql.length / 1024)} KB of SQL, hash ${hash.slice(0, 12)}`);
