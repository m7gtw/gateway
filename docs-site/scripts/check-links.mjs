// Fails when any page of dist/ points at a local file that was not built:
// a doc renamed in docs/ must not leave a silent 404 in the site, nor in
// the llms.txt index that LLMs and scripts follow.
import { readFileSync, readdirSync, statSync, existsSync } from "node:fs";
import { join, dirname, normalize } from "node:path";
import { fileURLToPath } from "node:url";

const dist = join(dirname(dirname(fileURLToPath(import.meta.url))), "dist");
const exists = (p) => existsSync(p) && (statSync(p).isFile() || existsSync(join(p, "index.html")));
// The gateway serves dist/ at /docs/ and, beside it, the Swagger UI and the
// contract; those two are the only targets outside dist/.
const served = new Set(["/docs/swagger/", "/openapi.yaml"]);
const local = (ref) => (ref.startsWith("/docs/") ? ref.slice("/docs".length) : null);
const broken = new Map();
let pages = 0;
function walk(dir) {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) walk(path);
    else if (name.endsWith(".html")) check(path);
  }
}
function check(page) {
  pages++;
  for (const [, ref] of readFileSync(page, "utf8").matchAll(/(?:href|src)="([^"#?]*)/g)) {
    if (!ref || /^(https?:|mailto:|data:)/.test(ref)) continue;
    const target = decodeURIComponent(ref);
    if (served.has(target)) continue;
    if (target.startsWith("/") && local(target) === null) {
      broken.set(ref, page);
      continue;
    }
    const file = target.startsWith("/") ? join(dist, local(target)) : normalize(join(dirname(page), target));
    if (!exists(file)) broken.set(ref, page);
  }
}
walk(dist);
// llms.txt is read by tools, not browsers: its links must resolve too.
for (const [, ref] of readFileSync(join(dist, "llms.txt"), "utf8").matchAll(/\]\((\/[^)]+)\)/g)) {
  if (!served.has(ref) && (local(ref) === null || !exists(join(dist, local(ref))))) broken.set(ref, join(dist, "llms.txt"));
}
// Files the docs link with an absolute https://m7gtw.com/docs/ address (so
// the link also works outside the site) that the build must still produce.
for (const file of ["/downloads/m7gtw-terraform-local.zip"]) {
  if (!exists(join(dist, file))) broken.set(`/docs${file}`, join(dist, "(required download)"));
}
for (const [ref, page] of broken) console.error(`quebrado: ${ref} (em ${page.slice(dist.length)})`);
console.log(`${pages} pages, ${broken.size} broken links`);
process.exit(broken.size ? 1 : 0);
