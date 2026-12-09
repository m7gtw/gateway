// A local stand-in for Cloudflare Pages that serves the deploy directory
// dist-hosted/ the way Pages does, so the browser checks and Lighthouse
// see the real headers and redirects before anything is uploaded:
//   - _redirects: rules in order, the first match wins; a source ending in
//     "*" matches any rest of the path, which ":splat" in the target takes;
//   - _headers: path patterns with one "*" splat, rules applied in order,
//     values of a header set twice joined with ", ", "! Name" detaching one;
//   - pretty URLs: /a/ serves a/index.html, /a redirects to /a/ (308) when
//     a/index.html exists, /a/index.html redirects to /a/;
//   - an unknown address answers the nearest 404.html with status 404;
//   - Brotli or gzip for text, by Accept-Encoding, as the edge compresses.
// Usage: node docs-site/scripts/serve-hosted.mjs [--port 4321] [--dir path]
import { createServer } from "node:http";
import { readFileSync, existsSync, statSync } from "node:fs";
import { join, dirname, extname, normalize, sep } from "node:path";
import { fileURLToPath } from "node:url";
import { brotliCompressSync, gzipSync, constants } from "node:zlib";

const args = process.argv.slice(2);
const option = (name, fallback) => {
  const i = args.indexOf(`--${name}`);
  return i >= 0 ? args[i + 1] : fallback;
};
const dir = option("dir", join(dirname(dirname(fileURLToPath(import.meta.url))), "dist-hosted"));
const port = Number(option("port", "4321"));
if (!existsSync(join(dir, "_headers"))) throw new Error(`serve-hosted: ${dir} is not a deploy directory (no _headers); run scripts/build-hosted-docs.sh`);

const types = {
  ".html": "text/html; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".mjs": "text/javascript; charset=utf-8",
  ".json": "application/json",
  ".xml": "application/xml",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".jpg": "image/jpeg",
  ".webp": "image/webp",
  ".avif": "image/avif",
  ".woff2": "font/woff2",
  ".txt": "text/plain",
  ".md": "text/markdown",
  ".yaml": "application/yaml",
  ".wasm": "application/wasm",
  ".pagefind": "application/octet-stream",
  ".pf_meta": "application/octet-stream",
  ".pf_fragment": "application/octet-stream",
  ".pf_index": "application/octet-stream",
};
const compressible = /^(text\/|application\/(json|xml|yaml|javascript)|image\/svg)/;

const toRegExp = (pattern) => new RegExp(`^${pattern.replace(/[.+?^${}()|[\]\\]/g, "\\$&").replace(/\*/g, ".*")}$`);

function parseHeaders(text) {
  const rules = [];
  for (const line of text.split("\n")) {
    if (!line.trim() || line.trim().startsWith("#")) continue;
    if (!/^\s/.test(line)) rules.push({ match: toRegExp(line.trim()), set: [] });
    else if (line.trim().startsWith("!")) rules.at(-1).set.push({ detach: line.trim().slice(1).trim().toLowerCase() });
    else {
      const at = line.indexOf(":");
      rules.at(-1).set.push({ name: line.slice(0, at).trim().toLowerCase(), value: line.slice(at + 1).trim() });
    }
  }
  return rules;
}
function parseRedirects(text) {
  return text
    .split("\n")
    .map((l) => l.trim())
    .filter((l) => l && !l.startsWith("#"))
    .map((l) => {
      const [from, to, status = "302"] = l.split(/\s+/);
      return { from, to, status: Number(status) };
    });
}
const headerRules = parseHeaders(readFileSync(join(dir, "_headers"), "utf8"));
const redirects = existsSync(join(dir, "_redirects")) ? parseRedirects(readFileSync(join(dir, "_redirects"), "utf8")) : [];

function headersFor(path, base) {
  const out = new Map(Object.entries(base));
  for (const rule of headerRules) {
    if (!rule.match.test(path)) continue;
    for (const entry of rule.set) {
      if (entry.detach) out.delete(entry.detach);
      // Pages replaces the inferred Content-Type and joins other repeats.
      else if (out.has(entry.name) && entry.name !== "content-type" && !(entry.name in base)) out.set(entry.name, `${out.get(entry.name)}, ${entry.value}`);
      else out.set(entry.name, entry.value);
    }
  }
  return out;
}

const isFile = (p) => existsSync(p) && statSync(p).isFile();
function resolve(pathname) {
  const rel = normalize(decodeURIComponent(pathname)).replace(/^[/\\]+/, "");
  if (rel.split(sep).includes("..")) return { status: 400 };
  const file = join(dir, rel);
  if (pathname.endsWith("/index.html")) return { redirect: pathname.slice(0, -"index.html".length) };
  if (pathname.endsWith("/")) return isFile(join(file, "index.html")) ? { file: join(file, "index.html") } : { missing: true };
  if (isFile(file)) return { file };
  if (isFile(join(file, "index.html"))) return { redirect: `${pathname}/` };
  if (isFile(`${file}.html`)) return { file: `${file}.html` };
  return { missing: true };
}
function notFound(pathname) {
  let at = dirname(pathname.endsWith("/") ? `${pathname}x` : pathname);
  for (;;) {
    const candidate = join(dir, at, "404.html");
    if (isFile(candidate)) return candidate;
    if (at === "/" || at === ".") return null;
    at = dirname(at);
  }
}

const cache = new Map();
function encoded(file, body, type, accept) {
  if (!compressible.test(type) || body.length < 512) return { body };
  for (const [name, fn] of [
    ["br", (b) => brotliCompressSync(b, { params: { [constants.BROTLI_PARAM_QUALITY]: 6 } })],
    ["gzip", (b) => gzipSync(b)],
  ]) {
    if (!accept.includes(name)) continue;
    const key = `${name}:${file}`;
    if (!cache.has(key)) cache.set(key, fn(body));
    return { body: cache.get(key), encoding: name };
  }
  return { body };
}

const server = createServer((req, res) => {
  const url = new URL(req.url, "http://localhost");
  const send = (status, file, extra = {}) => {
    const type = types[extname(file)] || "application/octet-stream";
    const raw = readFileSync(file);
    const { body, encoding } = encoded(file, raw, type, String(req.headers["accept-encoding"] || ""));
    const headers = headersFor(url.pathname, { "content-type": type, ...extra });
    if (encoding) headers.set("content-encoding", encoding);
    headers.set("vary", "Accept-Encoding");
    headers.set("content-length", String(body.length));
    res.writeHead(status, Object.fromEntries(headers));
    res.end(req.method === "HEAD" ? undefined : body);
  };
  const redirect = (status, location) => {
    res.writeHead(status, Object.fromEntries(headersFor(url.pathname, { location: location + url.search })));
    res.end();
  };
  if (req.method !== "GET" && req.method !== "HEAD") {
    res.writeHead(405).end();
    return;
  }
  const rule = redirects.find((r) => (r.from.endsWith("*") ? url.pathname.startsWith(r.from.slice(0, -1)) : r.from === url.pathname));
  if (rule) return redirect(rule.status, rule.from.endsWith("*") ? rule.to.replace(":splat", url.pathname.slice(rule.from.length - 1)) : rule.to);
  const found = resolve(url.pathname);
  if (found.status) return res.writeHead(found.status).end();
  if (found.redirect) return redirect(308, found.redirect);
  if (found.file) return send(200, found.file);
  const page = notFound(url.pathname);
  if (page) return send(404, page);
  res.writeHead(404).end();
});
server.listen(port, "127.0.0.1", () => console.log(`serve-hosted: http://127.0.0.1:${port}/ from ${dir}`));
