// Copies ../docs into Starlight content: the H1 becomes the title, the
// timestamp line stays, relative links to other docs keep working. It also
// publishes every page as Markdown plus llms.txt / llms-full.txt
// (llmstxt.org), so an LLM or a script reads the docs without scraping HTML.
import { readFileSync, writeFileSync, mkdirSync, readdirSync, rmSync, cpSync, existsSync } from "node:fs";
import { join, dirname, resolve, relative, basename } from "node:path";
import { navigation, pages } from "../navigation.mjs";
import { fileURLToPath } from "node:url";
import { renderApiReference } from "./api-reference.mjs";
import { writeZip, ZIP_NAME } from "./terraform-zip.mjs";
import { writeWebp } from "./images.mjs";
import { renderEditionComparison, REGION } from "./edition-comparison.mjs";

const root = dirname(dirname(fileURLToPath(import.meta.url)));
const source = join(root, "..", "docs");
const content = join(root, "src", "content", "docs");
const repo = "https://github.com/m7gtw/gateway/blob/main";
// The gateway serves the site under /docs/ (astro.config.mjs base); links
// written into Markdown and llms.txt carry it, since Astro does not rewrite them.
const base = "/docs";
// The API reference is rendered into the site (api-reference.mjs), so a link
// to the contract works wherever the build is served: on m7gtw.com/docs,
// which has no gateway behind it, and from a gateway's docs_site.dir, which
// also offers its own Swagger UI at /docs/swagger/.
const apiReference = `${base}/api/`;
const contract = `${base}/openapi.yaml`;
// Same rule Astro's glob loader uses for ids: lowercase, drop punctuation. A
// page in a subdirectory of docs/ is named by its file name.
const slug = (name) => basename(name).toLowerCase().replace(/[^a-z0-9_\- ]/g, "").replace(/ /g, "-");

// A page listed twice renders its sidebar group twice; merges did that once
//, so a duplicate page or group label stops the build.
{
  const files = pages().map((p) => p.file);
  const twice = files.filter((f, i) => files.indexOf(f) !== i);
  const labels = navigation.flatMap((s) => [s.label, ...(s.groups || []).map((g) => `${s.label}/${g.label}`)]);
  const twiceLabels = labels.filter((l, i) => labels.indexOf(l) !== i);
  if (twice.length || twiceLabels.length) {
    throw new Error(`navigation.mjs lists pages or groups twice: ${[...new Set([...twice, ...twiceLabels])].join(", ")}`);
  }
}

// Published pages and their routes, from navigation.mjs.
const published = new Map(pages().map((p) => [p.file, { ...p, id: slug(p.file), url: `${base}/${p.section}/${slug(p.file)}/` }]));

// Relative links resolve against the source file. A published doc becomes
// its site route; the contract becomes the Swagger UI; a doc outside the
// site (an ADR, a delivery report) has no route (null); anything else in the
// repository (code, manifests) opens on GitHub.
function siteLink(path, p, hash = "") {
  const abs = resolve(dirname(path), p);
  const inDocs = relative(source, abs);
  if (inDocs.startsWith("images/")) return `${base}/${inDocs}${hash}`;
  if (abs === resolve(source, "..", "api", "openapi.yaml")) return apiReference;
  if (!inDocs.startsWith("..") && inDocs.endsWith(".md")) {
    const page = published.get(inDocs.replace(/\.md$/, ""));
    return page ? `${page.url}${hash}` : null;
  }
  return `${repo}/${relative(join(source, ".."), abs)}${hash}`;
}

function convert(file) {
  const path = join(source, `${file}.md`);
  const text = readFileSync(path, "utf8");
  const match = text.match(/^# (.+)$/m);
  const title = match ? match[1] : file;
  let body = (match ? text.replace(match[0], "") : text).replace(/^\n+/, "\n");
  // A link to a doc outside the site becomes plain text.
  body = body.replace(/\[([^\]]*)\]\((?!https?:|#|mailto:|\/)([^)#\s]+)(#[^)\s]*)?\)/g, (all, label, p, hash = "") => {
    const url = siteLink(path, p, hash);
    return url === null ? label : `[${label}](${url})`;
  });
  // The edition comparison (edition-comparison.mjs) is drawn as cards on the
  // site; the Markdown twin keeps the generated tables. A link in its data
  // that has no route stops the build instead of shipping dead.
  let site = body;
  if (REGION.test(body)) {
    const data = JSON.parse(readFileSync(join(source, "edition-comparison.json"), "utf8"));
    const html = renderEditionComparison(data, (href) => {
      if (/^(https?:|mailto:|#|\/)/.test(href)) return href;
      const [p, hash = ""] = href.split(/(?=#)/);
      const url = siteLink(path, p, hash);
      if (url === null) throw new Error(`${file}.md: the edition comparison links to ${href}, which the site does not publish`);
      return url;
    });
    site = body.replace(REGION, () => html);
  }
  return { title, body, site };
}

// First prose line after the title and the timestamp: the llms.txt summary.
// Lines joined by " · " are navigation breadcrumbs, not prose.
function summary(body, max = 160) {
  const prose = body.split(/^```[\s\S]*?^```/m).join("");
  const line = prose.split("\n").find((l) => /^[A-Za-z`*\[]/.test(l) && !l.startsWith("**Last updated") && !l.startsWith("**Status") && !l.includes(" · "));
  const text = (line || "").replace(/\]\([^)]*\)/g, "]").replace(/[*`\[\]]/g, "");
  return text.length > max ? `${text.slice(0, max - 3).trimEnd()}...` : text;
}

rmSync(content, { recursive: true, force: true });
for (const section of navigation) {
  rmSync(join(root, "public", section.slug), { recursive: true, force: true });
}
rmSync(join(root, "public", "api.md"), { force: true });
for (const old of ["guias", "adr", "api"]) rmSync(join(root, "public", old), { recursive: true, force: true });
const written = [];
for (const page of published.values()) {
  const { title, body, site } = convert(page.file);
  mkdirSync(join(content, page.section), { recursive: true });
  mkdirSync(join(root, "public", page.section), { recursive: true });
  // The description is the page's first sentence of prose: search results
  // and answer engines show it, and Lighthouse wants one on every page.
  const description = summary(body);
  writeFileSync(
    join(content, page.section, `${page.id}.md`),
    `---\ntitle: ${JSON.stringify(title)}\n${description ? `description: ${JSON.stringify(description)}\n` : ""}---\n${site}`,
  );
  const markdown = `# ${title}\n${body}`;
  writeFileSync(join(root, "public", page.section, `${page.id}.md`), markdown);
  written.push({ ...page, title, path: `${base}/${page.section}/${page.id}.md`, summary: summary(body), lead: summary(body, Infinity), markdown });
}
// The contract itself, so llms.txt can point at the spec and not only at
// the rendered reference.
cpSync(join(source, "..", "api", "openapi.yaml"), join(root, "public", "openapi.yaml"));
// The contract as pages of the site (api-reference.mjs), each with its
// Markdown twin; llms.txt lists them, llms-full.txt does not, since the YAML
// itself is the complete machine-readable form.
const apiPages = [];
{
  const { pages: rendered } = renderApiReference(readFileSync(join(source, "..", "api", "openapi.yaml"), "utf8"), { base });
  for (const page of rendered) {
    const file = page.slug ? `api/${page.slug}` : "api/index";
    mkdirSync(dirname(join(content, file)), { recursive: true });
    mkdirSync(dirname(join(root, "public", file)), { recursive: true });
    writeFileSync(join(content, `${file}.md`), `---\ntitle: ${JSON.stringify(page.title)}\ndescription: ${JSON.stringify(page.description)}\n---\n\n${page.body}\n`);
    // The twin of /docs/api/ is /docs/api.md, the rule llms.txt states.
    const twin = page.slug ? `api/${page.slug}.md` : "api.md";
    writeFileSync(join(root, "public", twin), `# ${page.title}\n\n${page.body}\n`);
    apiPages.push({ title: page.title, path: `${base}/${twin}`, summary: page.description });
  }
}
const entry = (p) => `- [${p.title}](${p.path})${p.summary ? `: ${p.summary}` : ""}`;

// /docs/features/: every feature page, by group, built from navigation.mjs so
// it never misses a page (the landing page's "See all features" button
// opens it). The sidebar lists it first under Features.
{
  const features = navigation.find((s) => s.slug === "features");
  const lines = [];
  for (const group of features.groups || []) {
    lines.push(`## ${group.label}`, "");
    for (const file of group.items) {
      const p = written.find((w) => w.file === file);
      // The first sentence only, so the list reads as a list.
      let first = (p?.lead || "").split(/(?<=[.!?])\s/)[0].replace(/:$/, ".");
      if (first.length > 180) first = `${first.slice(0, 180).replace(/\s+\S*$/, "")}…`;
      if (p) lines.push(`- [${p.title}](${base}/features/${p.id}/)${first ? `: ${first}` : ""}`);
    }
    lines.push("");
  }
  const title = "All features";
  const lead = "Every feature of m7gtw, grouped as in the sidebar. Each page says what the feature does, its flag and default, and how to turn it on.";
  const flagsLink = `Every feature flag on one page, with its defaults: [All variables](${base}/reference/variables/).`;
  const body = `\n${lead}\n\n${flagsLink}\n\n${lines.join("\n")}`;
  writeFileSync(join(content, "features", "index.md"), `---\ntitle: ${JSON.stringify(title)}\ndescription: ${JSON.stringify(lead)}\n---\n${body}`);
  writeFileSync(join(root, "public", "features.md"), `# ${title}\n${body}`);
  written.unshift({ file: "features-index", section: "features", group: "Features", title, path: `${base}/features.md`, summary: lead, markdown: `# ${title}\n${body}` });
}
const sections = [];
for (const group of [...new Set(written.map((p) => p.group))]) {
  sections.push(`## ${group}`, "", ...written.filter((p) => p.group === group).map(entry), "");
}
writeFileSync(
  join(root, "public", "llms.txt"),
  [
    "# m7gtw",
    "",
    "> Self-hosted AI gateway: one OpenAI-compatible API in front of dozens of providers, with routing, automatic pricing, team governance, guardrails, evals and end-to-end tracing. Start with Overview and Quickstart. Every page is also available as Markdown (replace the trailing slash of the route with .md).",
    "",
    `- [OpenAPI specification](${contract}): the complete API contract`,
    `- [API reference](${base}/api.md): the contract rendered by area, with every operation and schema`,
    `- [The whole documentation in one file](${base}/llms-full.txt)`,
    "",
    ...sections,
    ...(apiPages.length ? ["## API reference", "", ...apiPages.map(entry), ""] : []),
  ].join("\n"),
);
writeFileSync(
  join(root, "public", "llms-full.txt"),
  written.map((p) => `<!-- ${p.path} -->\n${p.markdown.trim()}\n`).join("\n"),
);
// Images are served from the site root, so every page reaches the same file
// whatever its depth. Evidence is an internal record and is never published.
rmSync(join(root, "public", "evidence"), { recursive: true, force: true });
rmSync(join(root, "public", "images"), { recursive: true, force: true });
if (existsSync(join(source, "images"))) cpSync(join(source, "images"), join(root, "public", "images"), { recursive: true });
// A WebP beside each image a page shows, offered by MarkdownContent.astro (images.mjs).
await writeWebp(join(root, "public"), written.map((p) => p.markdown));
// The local Kubernetes install with Terraform, linked from the
// Quickstart: a reproducible zip of deploy/terraform/local/ (terraform-zip.mjs).
rmSync(join(root, "public", "downloads"), { recursive: true, force: true });
writeZip(join(root, "public", "downloads", ZIP_NAME));
// The home page tells the story in the order a newcomer needs it: what the
// product is, where to start, what it does, and how to run and trust it.
const url = (file) => published.get(file).url;
const cards = (list) =>
  "<CardGrid>\n" +
  list.map(([title, text, href]) => `  <LinkCard title=${JSON.stringify(title)} description=${JSON.stringify(text)} href=${JSON.stringify(href)} />\n`).join("") +
  "</CardGrid>\n";
writeFileSync(
  join(content, "index.mdx"),
  `---\ntitle: m7gtw\ndescription: "Self-hosted AI gateway: one API, dozens of providers, cost, governance, guardrails, evals and observability."\ntemplate: splash\nhero:\n  tagline: "One governed, observable entry point for all of your company's AI traffic."\n  actions:\n    - text: 5-minute Quickstart\n      link: ${url("quickstart")}\n      icon: right-arrow\n      attrs:\n        data-m7-cta: docs-quickstart\n        data-m7-location: docs-home\n    - text: Overview\n      link: ${url("overview")}\n      variant: minimal\n      attrs:\n        data-m7-cta: docs-overview\n        data-m7-location: docs-home\n    - text: API reference\n      link: ${apiReference}\n      variant: minimal\n      attrs:\n        data-m7-cta: docs-api-reference\n        data-m7-location: docs-home\n---\n\nimport { CardGrid, LinkCard } from "@astrojs/starlight/components";\n\n` +
    `## What it is\n\nEvery team in the company calls a different provider, with its own key, without knowing what it spends or what leaves the building. **m7gtw** sits in the middle: apps talk to one OpenAI-compatible API, and the gateway picks the provider, applies the team's rules, measures cost and quality, and records every call. It runs on your infrastructure, with your database.\n\n` +
    `## Where to start\n\n` + cards([
      ["Quickstart", "Start the gateway with Docker Compose, open the console and make the first call.", url("quickstart")],
      ["Overview", "The problem, what the gateway solves and how the pieces fit together.", url("overview")],
      ["Concepts", "Providers, models, keys, teams, capabilities and flags, on one page.", url("concepts")],
      ["How it works", "The path of a request, from the client's key to the provider and back.", url("how-it-works")],
    ]) +
    `\n## What it does\n\n` + cards([
      ["Providers and models", "Ready-made provider presets, translation between formats, and media (image, speech, video).", url("feature-providers")],
      ["Routing and resilience", "Fallback, weights, latency, cost, tags and semantic routing.", url("feature-routing")],
      ["Costs and pricing", "Automatic pricing, per-call valuation, budgets and TPM.", url("feature-costs")],
      ["Access and governance", "Virtual keys, teams, organizations, SSO, SCIM and permissions.", url("feature-access")],
      ["Guardrails", "Input and output policies, data redaction and integrations.", url("feature-guardrails")],
      ["Cache", "Exact and semantic cache, isolated per team and encrypted.", url("feature-cache")],
      ["Observability", "Logs, OTLP traces, metrics, analytics and alerts.", url("feature-observability")],
      ["Evals, prompts and Playground", "Datasets, experiments, judges, versioned prompts and the Playground.", url("feature-evals")],
      ["MCP and agents", "Governed MCP tools, A2A agents and AG-UI agents behind the gateway.", url("feature-mcp-agents")],
      ["Other APIs", "Realtime, batches, fine-tuning, containers, vector stores and OCR.", url("feature-apis")],
    ]) +
    `\n## Run it and trust it\n\n` + cards([
      ["Deploy and operate", "Binary, Compose, Kubernetes and Helm, with PostgreSQL and an optional cache.", url("deployment-modes")],
      ["Security and trust", "What is protected, how, and the test that proves each defense.", url("trust")],
      ["Reference", "CLI, flags, configuration and SDK compatibility.", url("cli")],
      ["Resources for agents", "llms.txt and Markdown of every page for coding agents.", url("agent-resources")],
    ]),
);
// The page every unknown address answers with (Starlight's 404 route): where
// to go next instead of a dead end. A static host serves it with status 404.
writeFileSync(
  join(content, "404.md"),
  `---\ntitle: Page not found\ndescription: "This address is not part of the m7gtw documentation."\ntemplate: splash\neditUrl: false\npagefind: false\nhero:\n  tagline: "The page you asked for is not here. It may have moved when the documentation was reorganized."\n  actions:\n    - text: Documentation home\n      link: ${base}/\n      icon: right-arrow\n    - text: Quickstart\n      link: ${url("quickstart")}\n      variant: minimal\n    - text: API reference\n      link: ${apiReference}\n      variant: minimal\n---\n\nSearch the documentation with the search box at the top of the page, or read the [index of every page](${base}/llms.txt).\n`,
);
console.log("docs synced");
