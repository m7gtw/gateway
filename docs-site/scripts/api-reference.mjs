// The hosted site's API reference: static pages rendered at build time
// from api/openapi.yaml, one per tag plus the shared schemas, so the reference
// needs no script, no CDN and no running gateway. A gateway serves its own
// Swagger UI at /docs/swagger/; the site published apart from it cannot link
// there, so the hosted build renders the same contract as pages that search,
// the sitemap, llms.txt and the Markdown twins all cover.
//
// The output is Markdown for Starlight's content collection. OpenAPI text is
// CommonMark, so descriptions are kept as written, except that HTML outside
// code is escaped: the contract says "route:<capability>", which Markdown
// would otherwise read as a tag and drop.
import { parse } from "yaml";

const METHODS = ["get", "put", "post", "delete", "options", "head", "patch", "trace"];
const MAX_DEPTH = 3;

// Astro's heading ids (github-slugger): lowercase, drop punctuation other
// than "-" and "_", spaces become "-". Kept in step with what the built pages
// carry; check-hosted.mjs fails on any API link whose anchor is missing.
export const headingSlug = (text) =>
  text
    .toLowerCase()
    .replace(/[^\p{L}\p{N}\-_ ]/gu, "")
    .replace(/ /g, "-");

const pageSlug = (name) =>
  name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-|-$/g, "");

/** Escapes HTML outside code spans and fences; the text stays Markdown. */
export function safeMarkdown(text) {
  if (!text) return "";
  return String(text)
    .split(/(```[\s\S]*?```|`[^`\n]*`)/g)
    .map((part, i) => (i % 2 ? part : part.replace(/&(?![a-zA-Z]+;|#\d+;)/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")))
    .join("");
}

/** One line for a table cell: a pipe would end the cell, so it is escaped,
 * and a backslash right before one too, or it would escape that escape. */
const cell = (text) =>
  [...safeMarkdown(String(text ?? "").replace(/\s*\n\s*/g, " "))]
    .map((c, i, all) => (c === "|" ? "\\|" : c === "\\" && all[i + 1] === "|" ? "\\\\" : c))
    .join("");

const code = (text) => {
  const t = String(text);
  const fence = t.includes("`") ? "``" : "`";
  return `${fence}${fence.length > 1 ? " " : ""}${t}${fence.length > 1 ? " " : ""}${fence}`;
};

/** The areas (tags with operations) in page order, for the sidebar. */
export function apiAreas(source) {
  const spec = parse(source, { maxAliasCount: -1 });
  return groupOperations(spec).map(({ name, slug }) => ({ name, slug }));
}

// Operations grouped by their first tag, in the order of the spec's tags.
function groupOperations(spec) {
  const tags = (spec.tags || []).map((t) => ({ ...t, slug: pageSlug(t.name), ops: [] }));
  const byName = new Map(tags.map((t) => [t.name, t]));
  for (const [path, item] of Object.entries(spec.paths || {})) {
    const shared = item.parameters || [];
    for (const method of METHODS) {
      const op = item[method];
      if (!op) continue;
      const name = op.tags?.[0] || "Other";
      if (!byName.has(name)) {
        const tag = { name, slug: pageSlug(name), ops: [] };
        tags.push(tag);
        byName.set(name, tag);
      }
      byName.get(name).ops.push({ path, method, op, shared });
    }
  }
  const used = tags.filter((t) => t.ops.length);
  const slugs = new Set();
  for (const t of used) {
    if (t.slug === "schemas" || slugs.has(t.slug)) throw new Error(`api-reference: tag page slug "${t.slug}" collides`);
    slugs.add(t.slug);
  }
  return used;
}

export function renderApiReference(source, { base }) {
  const spec = parse(source, { maxAliasCount: -1 });
  const schemas = spec.components?.schemas || {};
  // Schemas are split by initial so no page carries all 700-odd of them; the
  // letter is fixed by the name, so a link stays put as the contract grows.
  const letter = (name) => (/^[a-z]/i.test(name) ? name[0].toLowerCase() : "other");
  const schemaHref = (name) => `${base}/api/schemas/${letter(name)}/#${headingSlug(name)}`;

  // A local JSON pointer ("#/components/schemas/X/properties/y"), unescaped
  // per RFC 6901.
  const pointer = (ref) => {
    if (typeof ref !== "string" || !ref.startsWith("#/")) return undefined;
    let node = spec;
    for (const part of ref.slice(2).split("/")) node = node?.[part.replace(/~1/g, "/").replace(/~0/g, "~")];
    return node;
  };
  const deref = (node) => {
    let seen = 0;
    while (node && node.$ref && seen++ < 20) node = pointer(node.$ref);
    return node || {};
  };
  // Only a whole named schema has an entry of its own to link to; a pointer
  // into one (a property of another schema) is rendered where it is used.
  const refName = (node) => node?.$ref?.match(/^#\/components\/schemas\/([^/]+)$/)?.[1];
  const inner = (node) => (node?.$ref && !refName(node) ? deref(node) : node);

  const typeOf = (schema) => {
    schema = inner(schema);
    if (!schema) return "any";
    const name = refName(schema);
    if (name) return `[${name}](${schemaHref(name)})`;
    if (schema.const !== undefined) return `${code(JSON.stringify(schema.const))}`;
    for (const key of ["oneOf", "anyOf"]) {
      if (Array.isArray(schema[key])) return schema[key].map(typeOf).join(" or ");
    }
    if (Array.isArray(schema.allOf)) return schema.allOf.map(typeOf).join(" and ");
    let type = Array.isArray(schema.type) ? schema.type.join(" or ") : schema.type;
    if (type === "array" || (!type && schema.items)) return `array of ${typeOf(schema.items)}`;
    if (!type && schema.properties) type = "object";
    if (!type) return "any";
    return schema.format ? `${type} (${schema.format})` : type;
  };

  const constraints = (schema) => {
    schema = inner(schema);
    const out = [];
    if (!schema) return out;
    if (Array.isArray(schema.enum)) out.push(`one of ${schema.enum.map((v) => code(JSON.stringify(v))).join(", ")}`);
    if (schema.default !== undefined) out.push(`default ${code(JSON.stringify(schema.default))}`);
    for (const [key, label] of [
      ["minimum", "min"],
      ["maximum", "max"],
      ["exclusiveMinimum", "greater than"],
      ["exclusiveMaximum", "less than"],
      ["minLength", "min length"],
      ["maxLength", "max length"],
      ["minItems", "min items"],
      ["maxItems", "max items"],
    ]) {
      if (typeof schema[key] === "number") out.push(`${label} ${schema[key]}`);
    }
    if (schema.pattern) out.push(`pattern ${code(schema.pattern)}`);
    if (schema.nullable === true) out.push("nullable");
    if (schema.readOnly) out.push("read-only");
    if (schema.writeOnly) out.push("write-only");
    if (schema.deprecated) out.push("deprecated");
    return out;
  };

  // A schema as a nested list of its properties. A named schema is a link to
  // its own entry, so each is written once and cycles cannot recurse.
  const fields = (schema, depth, indent) => {
    schema = inner(schema);
    const lines = [];
    const target = refName(schema) ? null : schema;
    if (!target) return lines;
    const pad = "  ".repeat(indent);
    if (target.items && !target.properties) return fields(target.items, depth, indent);
    for (const key of ["allOf", "oneOf", "anyOf"]) {
      if (!Array.isArray(target[key])) continue;
      for (const [i, part] of target[key].entries()) {
        const label = key === "allOf" ? "All of" : key === "oneOf" ? "One of" : "Any of";
        lines.push(`${pad}- ${label} (${i + 1}): ${typeOf(part)}${part.description ? ` — ${cell(part.description)}` : ""}`);
        if (depth < MAX_DEPTH) lines.push(...fields(part, depth + 1, indent + 1));
      }
    }
    const required = new Set(target.required || []);
    for (const [name, prop] of Object.entries(target.properties || {})) {
      const facts = [typeOf(prop), required.has(name) ? "required" : "", ...constraints(prop)].filter(Boolean).join(", ");
      lines.push(`${pad}- ${code(name)} (${facts})${prop.description ? ` — ${cell(prop.description)}` : ""}`);
      if (depth < MAX_DEPTH) lines.push(...fields(prop, depth + 1, indent + 1));
    }
    if (target.additionalProperties && typeof target.additionalProperties === "object") {
      lines.push(`${pad}- any other key: ${typeOf(target.additionalProperties)}`);
      if (depth < MAX_DEPTH) lines.push(...fields(target.additionalProperties, depth + 1, indent + 1));
    }
    return lines;
  };

  const body = (content) => {
    const lines = [];
    for (const [type, media] of Object.entries(content || {})) {
      const schema = media?.schema;
      lines.push(`- ${code(type)}: ${schema ? typeOf(schema) : "any"}${schema && !refName(schema) && schema.description ? ` — ${cell(schema.description)}` : ""}`);
      if (schema) lines.push(...fields(schema, 1, 1));
    }
    return lines;
  };

  const securityText = (requirements) => {
    if (!requirements) return "";
    if (!requirements.length) return "None.";
    return requirements
      .map((req) => Object.keys(req))
      .map((names) => (names.length ? names.map(code).join(" and ") : "none"))
      .join(", or ");
  };

  const used = groupOperations(spec);

  const operation = ({ path, method, op, shared }) => {
    const lines = [`## ${safeMarkdown(op.summary || `${method.toUpperCase()} ${path}`).replace(/\n/g, " ")}`, ""];
    lines.push(`${code(`${method.toUpperCase()} ${path}`)}${op.operationId ? ` · operation ${code(op.operationId)}` : ""}${op.deprecated ? " · **deprecated**" : ""}`, "");
    if (op.description) lines.push(safeMarkdown(op.description).trim(), "");
    const security = securityText(op.security ?? spec.security);
    if (security) lines.push(`**Authentication:** ${security}`, "");
    const params = new Map();
    for (const p of [...shared, ...(op.parameters || [])]) {
      const real = deref(p);
      params.set(`${real.in}:${real.name}`, real);
    }
    if (params.size) {
      lines.push("**Parameters**", "", "| Name | In | Type | Description |", "|---|---|---|---|");
      for (const p of params.values()) {
        const facts = [typeOf(p.schema), p.required ? "required" : "", ...constraints(p.schema)].filter(Boolean).join(", ");
        lines.push(`| ${code(p.name)} | ${p.in} | ${cell(facts)} | ${cell(p.description)} |`);
      }
      lines.push("");
    }
    if (op.requestBody) {
      const rb = deref(op.requestBody);
      lines.push(`**Request body**${rb.required ? " (required)" : ""}${rb.description ? `: ${cell(rb.description)}` : ""}`, "", ...body(rb.content), "");
    }
    const responses = Object.entries(op.responses || {});
    if (responses.length) {
      lines.push("**Responses**", "", "| Status | Description | Body |", "|---|---|---|");
      for (const [status, r] of responses) {
        const real = deref(r);
        const types = Object.entries(real.content || {}).map(([type, m]) => `${code(type)}${m?.schema ? `: ${typeOf(m.schema)}` : ""}`);
        lines.push(`| ${code(status)} | ${cell(real.description)} | ${types.join("<br/>") || "—"} |`);
      }
      lines.push("");
      for (const [status, r] of responses) {
        const real = deref(r);
        const detail = Object.values(real.content || {}).some((m) => m?.schema && !refName(m.schema) && fields(m.schema, 1, 0).length);
        if (detail) lines.push(`Response ${code(status)} fields:`, "", ...body(real.content), "");
      }
    }
    return lines.join("\n");
  };

  const pages = [];
  const index = [
    safeMarkdown(spec.info?.description || "").trim(),
    "",
    `Version ${code(spec.info?.version || "")} of the contract. Download it whole as [OpenAPI 3.1 YAML](${base}/openapi.yaml), or read it here by area. A running gateway also serves it at ${code("/openapi.yaml")} and as an interactive Swagger UI at ${code("/docs/swagger/")}.`,
    "",
    "## Authentication",
    "",
    "| Scheme | Kind | Description |",
    "|---|---|---|",
    ...Object.entries(spec.components?.securitySchemes || {}).map(
      ([name, s]) => `| ${code(name)} | ${cell([s.type, s.scheme, s.in && `${s.in} ${s.name}`].filter(Boolean).join(", "))} | ${cell(s.description || (name === "bearerAuth" ? "A gateway key, sent as Authorization: Bearer." : ""))} |`,
    ),
    "",
    "## Areas",
    "",
    "| Area | Operations | Description |",
    "|---|---|---|",
    ...used.map((t) => `| [${safeMarkdown(t.name)}](${base}/api/${t.slug}/) | ${t.ops.length} | ${cell(t.description || "")} |`),
    "",
    `Every request and response object is described under [Schemas](${base}/api/schemas/), by initial.`,
  ].join("\n");
  pages.push({
    slug: "",
    title: "API reference",
    description: `The m7gtw HTTP API, version ${spec.info?.version}: ${used.reduce((n, t) => n + t.ops.length, 0)} operations in ${used.length} areas, rendered from the OpenAPI contract.`,
    body: index,
  });
  for (const t of used) {
    const intro = t.description ? `${safeMarkdown(t.description).trim()}\n\n` : "";
    pages.push({
      slug: t.slug,
      title: `${t.name} API`,
      description: `${t.ops.length} operation${t.ops.length === 1 ? "" : "s"} of the m7gtw API in ${t.name}: ${t.ops
        .slice(0, 4)
        .map((o) => o.op.summary || `${o.method.toUpperCase()} ${o.path}`)
        .join("; ")}${t.ops.length > 4 ? "; and more" : ""}.`.slice(0, 300),
      body: `${intro}${t.ops.map(operation).join("\n\n")}`,
    });
  }
  const anchors = new Map();
  for (const name of Object.keys(schemas)) {
    const slug = headingSlug(name);
    if (anchors.has(slug)) throw new Error(`api-reference: schemas ${anchors.get(slug)} and ${name} share the anchor #${slug}`);
    anchors.set(slug, name);
  }
  const render = ([name, schema]) => {
    const lines = [`## ${name}`, ""];
    lines.push(`Type: ${typeOf({ ...schema, $ref: undefined })}${constraints(schema).length ? `, ${constraints(schema).join(", ")}` : ""}`, "");
    if (schema.description) lines.push(safeMarkdown(schema.description).trim(), "");
    const list = fields(schema, 1, 0);
    if (list.length) lines.push(...list, "");
    return lines.join("\n");
  };
  const sorted = Object.entries(schemas).sort(([a], [b]) => a.localeCompare(b));
  const letters = [...new Set(sorted.map(([name]) => letter(name)))];
  pages.push({
    slug: "schemas",
    title: "API schemas",
    description: `The ${sorted.length} request and response objects of the m7gtw API, by initial, each with every field, its type and its limits.`,
    body: letters
      .map((l) => [`## ${l === "other" ? "Other" : l.toUpperCase()}`, "", sorted.filter(([n]) => letter(n) === l).map(([n]) => `[${n}](${schemaHref(n)})`).join(" · "), ""].join("\n"))
      .join("\n"),
  });
  for (const l of letters) {
    const group = sorted.filter(([n]) => letter(n) === l);
    const label = l === "other" ? "other initials" : l.toUpperCase();
    pages.push({
      slug: `schemas/${l}`,
      title: `API schemas: ${label}`,
      description: `${group.length} object${group.length === 1 ? "" : "s"} of the m7gtw API starting with ${label}: ${group
        .slice(0, 6)
        .map(([n]) => n)
        .join(", ")}${group.length > 6 ? " and more" : ""}.`,
      body: group.map(render).join("\n"),
    });
  }
  return { version: spec.info?.version, pages };
}
