// The console's byte budget:
// run by `npm run build` after Vite, so the fast gate fails a bundle over it.
//
// The console is one closed page: the gateway inlines the one script and the
// one stylesheet into index.html (web/inline.go) and sends the whole page on
// a first visit, Brotli- or gzip-encoded (console_compression). This script
// assembles the same page and measures what a first visit downloads.
// Measured 2026-11-29: JavaScript 3,308 KB, CSS 616 KB (117 KB of it the
// three embedded fonts), the page 3,924 KB, 1,035 KB with gzip and 815 KB
// with Brotli. A budget change is a deliberate commit that says why.
// 2026-12-12: JavaScript raised from 3,500 KB to 3,600 KB. The bundle had
// grown from the 3,308 KB above to 3,499.96 KB, 0.04 KB under its budget, so
// the cache savings table of the Usage view (cache_hit_savings) had no room.
// The other budgets are unchanged. The raise is temporary: slimming the
// bundle back under 3,500 KB is planned work, and this line goes with it.
import { readFileSync, existsSync } from "node:fs";
import { gzipSync, brotliCompressSync, constants } from "node:zlib";

const KB = 1000;
const budget = {
  javascript: 3600 * KB,
  css: 680 * KB,
  page: 4200 * KB,
  gzip: 1100 * KB,
  brotli: 880 * KB,
};

const dist = new URL("../dist/", import.meta.url);
const manifest = JSON.parse(
  readFileSync(new URL("asset-manifest.json", dist), "utf8"),
);
const entry = manifest["index.html"];
const script = readFileSync(new URL(entry.file, dist), "utf8");
const css = readFileSync(new URL(entry.css[0], dist), "utf8");
const index = readFileSync(new URL("index.html", dist), "utf8");
// The same substitution as web/inline.go's prepareInlineBundle.
const page = index
  .replace(
    /<script\s+type="module"(?:\s+crossorigin(?:="[^"]*")?)?\s+src="[^"]+"><\/script>/,
    () => `<script type="module">${script}</script>`,
  )
  .replace(
    /<link\s+rel="stylesheet"(?:\s+crossorigin(?:="[^"]*")?)?\s+href="[^"]+"\s*\/?>/,
    () => `<style>${css}</style>`,
  );
const bytes = Buffer.from(page);
const fonts = [...css.matchAll(/url\(\s*["']?data:font\/woff2;base64,[^)"']+/g)]
  .map((m) => m[0].length)
  .reduce((a, b) => a + b, 0);
const measured = {
  javascript: Buffer.byteLength(script),
  css: Buffer.byteLength(css),
  page: bytes.length,
  gzip: gzipSync(bytes, { level: 9 }).length,
  brotli: brotliCompressSync(bytes, {
    params: {
      [constants.BROTLI_PARAM_QUALITY]: 11,
      [constants.BROTLI_PARAM_SIZE_HINT]: bytes.length,
    },
  }).length,
};

const kb = (n) => `${(n / KB).toFixed(1)} KB`;
console.log("console bundle (first visit):");
for (const [name, value] of Object.entries(measured))
  console.log(
    `  ${name.padEnd(10)} ${kb(value).padStart(11)}  budget ${kb(budget[name])}`,
  );
console.log(`  fonts in the CSS ${kb(fonts)}`);
const report = new URL("../bundle-report.json", import.meta.url);
if (existsSync(report)) {
  console.log("heaviest modules (rendered, before minification):");
  for (const [name, size] of JSON.parse(readFileSync(report, "utf8")).slice(
    0,
    12,
  ))
    console.log(`  ${kb(size).padStart(9)}  ${name}`);
}
const over = Object.keys(budget).filter((k) => measured[k] > budget[k]);
if (over.length) {
  console.error(
    `console bundle over its byte budget: ${over.map((k) => `${k} ${kb(measured[k])} > ${kb(budget[k])}`).join(", ")}; ` +
      "see the console budget at the top of web/scripts/check-bundle-budget.mjs",
  );
  process.exit(1);
}
