// Renders a blog post's Markdown to HTML at build time, with Astro's
// own parser (Sätteri) and highlighter (Shiki). Plain Markdown plus a few
// named directives; content can never run code or carry markup:
//
//   - raw HTML is refused (an HTML comment is dropped);
//   - `:::note`, `:::tip`, `:::caution`, `:::danger` and `:::reproduce` are
//     callouts; any other directive fails the build;
//   - fenced code is highlighted with CSS variables for both themes and gets
//     a Copy button (the landing's own data-copy handler, site.ts);
//   - links go to this site, to https or to an anchor, and their text is
//     words, never a path or an address (AGENTS.md, public site);
//   - images are WebP or SVG files under public/blog/, at most 200 KB, sized
//     and lazy (the blog row of the frontend performance skill);
//   - h2 and h3 get ids and feed the table of contents; an h1 is refused,
//     because the title is the page's only h1;
//   - `::::tabs` holding `:::tab[Label]` blocks are tabs: buttons with
//     aria-selected and arrow keys (site.ts); without scripts every panel
//     shows, stacked under its label;
//   - `::video[Caption]{src poster width height}` is a self-hosted file
//     under public/blog/ (`preload="none"`, nothing loads until play; no
//     third-party embed, so the CSP stays closed to other origins);
//   - `::diagram[Alt text]{src}` is a pre-rendered SVG committed under
//     public/blog/, refused unless it is sanitised (no script, event
//     handler, foreignObject or external reference);
//   - `::link{href}` is a card for a docs page or a blog post, its title and
//     description read at build time from the target, which must exist.
import { readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import { markdownToHast, hastToHtml, defineMdastPlugin } from "satteri";
import { createHighlighter } from "shiki";
import { COPY } from "../copy.ts";

export interface Heading {
  depth: 2 | 3;
  id: string;
  text: string;
}

export interface Rendered {
  html: string;
  headings: Heading[];
}

export const CALLOUTS = ["note", "tip", "caution", "danger", "reproduce"] as const;
export const LEAVES = ["video", "diagram", "link"] as const;
export const IMAGE_BYTES = 200 * 1024;
export const POSTER_BYTES = 100 * 1024;
// Cloudflare Pages serves files up to 25 MiB.
export const VIDEO_BYTES = 25 * 1024 * 1024;
const LANGS = ["bash", "sh", "shell", "yaml", "json", "sql", "javascript", "js", "typescript", "ts", "go", "python", "diff", "toml", "text"];

let highlighter: ReturnType<typeof createHighlighter> | undefined;
const shiki = () => (highlighter ??= createHighlighter({ themes: ["github-light", "github-dark"], langs: LANGS.filter((l) => l !== "text") }));

// A loose hast shape: the trees Sätteri and Shiki return are plain objects.
interface Node {
  type: string;
  tagName?: string;
  value?: string;
  properties?: Record<string, unknown>;
  children?: Node[];
  data?: Record<string, unknown>;
  position?: unknown;
}

const el = (tagName: string, properties: Record<string, unknown>, children: Node[] = []): Node => ({ type: "element", tagName, properties, children });
const text = (value: string): Node => ({ type: "text", value });
const textOf = (n: Node): string => (n.type === "text" ? (n.value ?? "") : (n.children ?? []).map(textOf).join(""));
const classes = (n: Node): string[] => {
  const c = n.properties?.className;
  return Array.isArray(c) ? (c as string[]) : typeof c === "string" ? c.split(/\s+/) : [];
};

/** The id a heading gets: lower-case words joined by hyphens, numbered when repeated. */
export function slugify(value: string, used: Set<string>): string {
  const base =
    value
      .normalize("NFKD")
      .replace(/[̀-ͯ]/g, "")
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, "-")
      .replace(/^-|-$/g, "") || "section";
  let id = base;
  for (let i = 1; used.has(id); i++) id = `${base}-${i}`;
  used.add(id);
  return id;
}

const ICONS: Record<string, string> = {
  note: "M12 8v5M12 16.5v.5M12 3.5a8.5 8.5 0 1 0 0 17 8.5 8.5 0 0 0 0-17z",
  tip: "M9 18h6M10 21h4M12 3a6 6 0 0 0-3.5 10.9c.6.5 1 1.2 1 2.1h5c0-.9.4-1.6 1-2.1A6 6 0 0 0 12 3z",
  caution: "M12 9v4M12 16.5v.5M10.3 4.2 2.8 17.5A2 2 0 0 0 4.5 20.5h15a2 2 0 0 0 1.7-3L13.7 4.2a2 2 0 0 0-3.4 0z",
  danger: "M12 8v5M12 16.5v.5M8.2 3.5h7.6l5.4 5.4v7.6l-5.4 5.4H8.2l-5.4-5.4V8.9z",
  reproduce: "M4 17l5-5-5-5M11 19h9",
};
export const icon = (name: string, size = 18) =>
  el("svg", { width: String(size), height: String(size), viewBox: "0 0 24 24", fill: "none", stroke: "currentColor", strokeWidth: "1.6", strokeLinecap: "round", strokeLinejoin: "round", ariaHidden: "true" }, [el("path", { d: ICONS[name] })]);

/** Width and height of a WebP (VP8, VP8L or VP8X) or SVG file, or undefined. */
export function imageSize(file: string): { width: number; height: number } | undefined {
  const b = readFileSync(file);
  if (file.endsWith(".svg")) {
    const head = b.toString("utf8", 0, 2048);
    const w = head.match(/<svg\b[^>]*\swidth="(\d+(?:\.\d+)?)"/)?.[1];
    const h = head.match(/<svg\b[^>]*\sheight="(\d+(?:\.\d+)?)"/)?.[1];
    const box = head.match(/<svg\b[^>]*\sviewBox="[\d.-]+[ ,]+[\d.-]+[ ,]+([\d.]+)[ ,]+([\d.]+)"/);
    if (w && h) return { width: Math.round(+w), height: Math.round(+h) };
    if (box) return { width: Math.round(+box[1]), height: Math.round(+box[2]) };
    return undefined;
  }
  if (b.toString("ascii", 0, 4) !== "RIFF" || b.toString("ascii", 8, 12) !== "WEBP") return undefined;
  const chunk = b.toString("ascii", 12, 16);
  if (chunk === "VP8X") return { width: 1 + b.readUIntLE(24, 3), height: 1 + b.readUIntLE(27, 3) };
  if (chunk === "VP8 ") return { width: b.readUInt16LE(26) & 0x3fff, height: b.readUInt16LE(28) & 0x3fff };
  if (chunk === "VP8L") {
    const bits = b.readUInt32LE(21);
    return { width: (bits & 0x3fff) + 1, height: ((bits >> 14) & 0x3fff) + 1 };
  }
  return undefined;
}

export interface LinkTarget {
  kind: "docs" | "blog";
  title: string;
  description: string;
}

export interface RenderContext {
  /** Names the post in errors and in the copy buttons' analytics. */
  slug: string;
  /** site/landing/public: where images under /blog/ live. */
  publicDir: string;
  /** Title and description of a docs page or blog post, or undefined when it does not exist (link cards). */
  resolveLink?: (path: string) => LinkTarget | undefined;
}

// The SVG elements a diagram may use: shapes, text, grouping, gradients,
// markers and internal references. No <style>, <a>, animation, script,
// foreignObject or embedded file: an allowlist, so a new trick is refused
// by default.
const SVG_ELEMENTS = new Set(["svg", "g", "defs", "title", "desc", "path", "rect", "circle", "ellipse", "line", "polyline", "polygon", "text", "tspan", "marker", "lineargradient", "radialgradient", "stop", "clippath", "mask", "symbol", "use", "pattern"]);

/**
 * Why an SVG may not be published as a diagram: anything that could run,
 * load or reach outside the file. Empty when it is clean. The file is also
 * opened directly (the full-size link), so it is held to more than an <img>.
 */
export function svgProblems(svg: string): string[] {
  const out: string[] = [];
  // An XML declaration and comments may come first. Skipped in a loop, each
  // comment ending at its first "-->": one expression with a repeated lazy
  // comment group backtracked through every grouping of the comments when no
  // <svg> followed (2^n steps for n comments).
  let head = svg.replace(/^﻿/, "").trimStart().replace(/^<\?xml[^>]*>/, "").trimStart();
  while (head.startsWith("<!--")) {
    const end = head.indexOf("-->", 4);
    if (end < 0) break;
    head = head.slice(end + 3).trimStart();
  }
  if (!/^<svg\b/.test(head)) out.push("does not start with <svg>");
  if (/<!DOCTYPE|<!ENTITY|<!\[CDATA\[/i.test(svg)) out.push("has a DOCTYPE, ENTITY or CDATA section");
  if (/<\?(?!xml\s)/i.test(svg.slice(1))) out.push("has a processing instruction");
  // Character references could spell "javascript:" or a URL past every check below.
  if (/&#/.test(svg)) out.push("has a numeric character reference");
  for (const [, name] of svg.matchAll(/<\s*([A-Za-z_][\w.:-]*)/g)) {
    if (name.includes(":")) out.push(`has a prefixed element <${name}>`);
    else if (!SVG_ELEMENTS.has(name.toLowerCase())) out.push(`has a <${name}> element, which diagrams may not use`);
  }
  for (const tag of svg.match(/<\s*[A-Za-z_][^>]*>/g) ?? []) {
    for (const [, rawName, , dq, sq, bare] of tag.matchAll(/[\s/"']([A-Za-z_][\w.:-]*)\s*=\s*("([^"]*)"|'([^']*)'|([^\s"'>]+))/g)) {
      const name = rawName.toLowerCase();
      const value = (dq ?? sq ?? bare ?? "").replace(/[\s\u0000-\u001f]/g, "");
      if (name.startsWith("on")) out.push("has an event handler attribute");
      if ((name === "href" || name.endsWith(":href")) && !value.startsWith("#")) out.push(`references ${value.slice(0, 40)} outside the file`);
      if (/(?:javascript|data|vbscript):/i.test(value)) out.push("has a javascript: or data: address");
      if (/url\(/i.test(value.replace(/url\(["']?#[^)]*\)/gi, ""))) out.push(`references ${value.slice(0, 40)} outside the file`);
      if (name === "style" && /\\|@import|image-set|expression/i.test(value)) out.push("has a style attribute that could load something");
    }
  }
  return [...new Set(out)];
}

export async function renderPost(markdown: string, ctx: RenderContext): Promise<Rendered> {
  const t = COPY.blog;
  const errors: string[] = [];
  const directives = defineMdastPlugin({
    name: "m7gtw-blog-directives",
    containerDirective(node, c) {
      if (node.name === "tabs" || node.name === "tab") {
        c.setField(node, "data", { hName: "div", hProperties: { className: [node.name === "tabs" ? "b-tabs-src" : "b-tab-src"] } });
        return;
      }
      if (!(CALLOUTS as readonly string[]).includes(node.name)) {
        errors.push(`:::${node.name} is not a blog directive (${[...CALLOUTS, "tabs", "tab"].join(", ")})`);
        return;
      }
      c.setField(node, "data", { hName: "aside", hProperties: { className: ["b-call", `b-${node.name}`], dataCall: node.name } });
    },
    paragraph(node, c) {
      // The [label] of a container directive becomes its title line.
      if ((node.data as { directiveLabel?: boolean } | undefined)?.directiveLabel) c.setField(node, "data", { hName: "p", hProperties: { className: ["b-call-label"] } });
    },
    leafDirective(node, c) {
      if (!(LEAVES as readonly string[]).includes(node.name)) {
        errors.push(`::${node.name} is not a blog directive (${LEAVES.join(", ")})`);
        return;
      }
      c.setField(node, "data", { hName: "div", hProperties: { className: ["b-leaf-src"], dataLeaf: node.name, dataAttrs: JSON.stringify(node.attributes ?? {}) } });
    },
    textDirective(node, c) {
      // ":30" in "10:30" parses as a text directive: put the text back.
      const label = (node.children ?? []).map((n) => textOf(n as unknown as Node)).join("");
      c.replaceNode(node, { type: "text", value: `:${node.name}${label ? `[${label}]` : ""}` });
    },
    html(node, c) {
      if (/^\s*<!--[\s\S]*-->\s*$/.test(node.value)) c.removeNode(node);
      else errors.push(`raw HTML is not allowed in a post: ${node.value.slice(0, 60)}`);
    },
  });
  const tree = markdownToHast(markdown, { features: { directive: true, gfm: true }, mdastPlugins: [directives] }) as unknown as Node;
  const hl = await shiki();
  const headings: Heading[] = [];
  // Ids the post page itself uses (BlogPost.astro, Base.astro).
  const used = new Set<string>(["main", "b-title", "b-toc-h", "b-docs-h", "b-related-h", "m7ai-panel", "m7ai-title", "c-menu"]);
  // Headings inside a tab panel stay out of the table of contents: a hidden panel cannot be scrolled to.
  let inTabs = 0;
  let codes = 0;
  let tabsets = 0;
  const publicFile = (src: string, kind: string, pattern: RegExp, limit: number): string | undefined => {
    if (!pattern.test(src) || /\.\.|\/\//.test(src)) {
      errors.push(`${kind} ${src || "(no src)"}: must be a file under site/landing/public/blog/ (${pattern.source})`);
      return undefined;
    }
    const file = join(ctx.publicDir, src);
    const size = statSync(file, { throwIfNoEntry: false });
    if (!size) {
      errors.push(`${kind} ${src} does not exist in site/landing/public`);
      return undefined;
    }
    if (size.size > limit) errors.push(`${kind} ${src} has ${Math.round(size.size / 1024)} KB; the budget is ${Math.round(limit / 1024)} KB`);
    return file;
  };
  const arrow = () => el("svg", { width: "18", height: "18", viewBox: "0 0 24 24", fill: "none", stroke: "currentColor", strokeWidth: "1.6", strokeLinecap: "round", strokeLinejoin: "round", ariaHidden: "true" }, [el("path", { d: "M5 12h14M13 6l6 6-6 6" })]);
  const leaf = (n: Node): Node | undefined => {
    const name = String(n.properties?.dataLeaf);
    const attrs = JSON.parse(String(n.properties?.dataAttrs ?? "{}")) as Record<string, string | null>;
    const label = textOf(n).trim();
    const known: Record<string, string[]> = { video: ["src", "poster", "width", "height"], diagram: ["src", "caption"], link: ["href"] };
    for (const key of Object.keys(attrs)) if (!known[name].includes(key)) errors.push(`::${name} has an unknown attribute "${key}" (${known[name].join(", ")})`);
    if (name === "video") {
      const src = attrs.src ?? "";
      const poster = attrs.poster ?? "";
      const width = Number(attrs.width);
      const height = Number(attrs.height);
      if (!label) errors.push(`::video ${src} has no caption: ::video[What it shows]{...}`);
      if (!Number.isInteger(width) || !Number.isInteger(height) || width < 1 || height < 1) errors.push(`::video ${src} needs width and height in pixels`);
      publicFile(src, "video", /^\/blog\/[a-z0-9/._-]+\.(webm|mp4)$/, VIDEO_BYTES);
      // A poster loads with the page (it cannot be lazy): half an image's budget.
      publicFile(poster, "video poster", /^\/blog\/[a-z0-9/._-]+\.webp$/, POSTER_BYTES);
      const type = src.endsWith(".webm") ? "video/webm" : "video/mp4";
      return el("figure", { className: ["b-video"] }, [
        el("video", { controls: true, preload: "none", playsInline: true, poster, width: String(width), height: String(height), ariaLabel: label }, [el("source", { src, type })]),
        el("figcaption", {}, [text(label)]),
      ]);
    }
    if (name === "diagram") {
      const src = attrs.src ?? "";
      if (!label) errors.push(`::diagram ${src} has no alt text: ::diagram[What it shows]{src="..."}`);
      const file = publicFile(src, "diagram", /^\/blog\/[a-z0-9/._-]+\.svg$/, IMAGE_BYTES);
      if (!file) return undefined;
      for (const p of svgProblems(readFileSync(file, "utf8"))) errors.push(`diagram ${src} ${p}`);
      const dims = imageSize(file);
      if (!dims) errors.push(`diagram ${src}: its width and height cannot be read (give the <svg> a viewBox)`);
      const img = el("img", { src, alt: label, width: String(dims?.width ?? 0), height: String(dims?.height ?? 0), loading: "lazy", decoding: "async" });
      return el("figure", { className: ["b-diagram"] }, [el("a", { href: src, className: ["b-diagram-a"], title: t.diagramOpen }, [img]), ...(attrs.caption ? [el("figcaption", {}, [text(attrs.caption)])] : [])]);
    }
    const href = (attrs.href ?? "").replace(/^https:\/\/m7gtw\.com(?=\/)/, "");
    if (!/^\/(docs|blog)\/[a-z0-9/._#-]*$/.test(href) || /\.\.|\/\//.test(href)) {
      errors.push(`::link ${attrs.href ?? "(no href)"}: a link card points to a docs page or a blog post of this site`);
      return undefined;
    }
    const target = ctx.resolveLink?.(href.split("#")[0]);
    if (!target) {
      errors.push(`::link ${href}: no such docs page or blog post`);
      return undefined;
    }
    return el("a", { className: ["b-lcard"], href }, [
      el("span", { className: ["b-lcard-k", "c-m"] }, [text(target.kind === "docs" ? "Docs" : t.name)]),
      el("span", { className: ["b-lcard-t"] }, [text(target.title)]),
      ...(target.description ? [el("span", { className: ["b-lcard-d"] }, [text(target.description)])] : []),
      el("span", { className: ["b-lcard-arrow"] }, [arrow()]),
    ]);
  };

  const transform = (parent: Node) => {
    const out: Node[] = [];
    for (const n of parent.children ?? []) {
      delete n.position;
      if (n.type !== "element") {
        if (n.type === "raw") errors.push("raw HTML is not allowed in a post");
        else out.push(n);
        continue;
      }
      const tag = n.tagName!;
      if (classes(n).includes("b-leaf-src")) {
        const out1 = leaf(n);
        if (out1) out.push(out1);
        continue;
      }
      if (classes(n).includes("b-tab-src")) {
        errors.push(":::tab is only allowed inside ::::tabs");
        continue;
      }
      if (classes(n).includes("b-tabs-src")) {
        const set = ++tabsets;
        const tabs = (n.children ?? []).filter((k) => k.type === "element");
        if (tabs.length < 2 || tabs.some((k) => !classes(k).includes("b-tab-src"))) {
          errors.push("::::tabs holds two or more :::tab[Label] blocks and nothing else");
          continue;
        }
        const buttons: Node[] = [];
        const panels: Node[] = [];
        tabs.forEach((tab, i) => {
          const kids = (tab.children ?? []).filter((k) => !(k.type === "text" && !k.value?.trim()));
          const first = kids[0];
          const label = first && classes(first).includes("b-call-label") ? textOf(first).trim() : "";
          if (!label) errors.push("a :::tab needs a label: :::tab[Label]");
          if (kids.some((k) => classes(k).includes("b-tabs-src"))) errors.push("tabs inside tabs are not allowed");
          const body: Node = { type: "root", children: label ? kids.slice(1) : kids };
          inTabs++;
          transform(body);
          inTabs--;
          const id = slugify(`tabs-${set}-${i + 1}`, used);
          used.add(`${id}-panel`);
          buttons.push(el("button", { type: "button", role: "tab", id, ariaControls: `${id}-panel`, ariaSelected: i === 0 ? "true" : "false", tabIndex: i === 0 ? 0 : -1, ...(i === 0 ? { className: ["on"] } : {}) }, [text(label)]));
          panels.push(el("div", { className: ["b-tab"], id: `${id}-panel`, role: "tabpanel", ariaLabelledby: id, tabIndex: 0 }, [el("p", { className: ["b-tab-label"] }, [text(label)]), ...(body.children ?? [])]));
        });
        out.push(el("div", { className: ["b-tabs"], dataTabs: true }, [el("div", { className: ["b-tablist"], role: "tablist", ariaLabel: t.tabs }, buttons), ...panels]));
        continue;
      }
      if (tag === "h1") errors.push(`an h1 in the body ("${textOf(n)}"): the title is the page's h1; start at ##`);
      if (tag === "h2" || tag === "h3") {
        const id = slugify(textOf(n), used);
        n.properties = { ...n.properties, id };
        if (!inTabs) headings.push({ depth: tag === "h2" ? 2 : 3, id, text: textOf(n).trim() });
      }
      if (tag === "pre" && n.children?.[0]?.tagName === "code") {
        const code = n.children[0];
        const lang = (classes(code).find((c) => c.startsWith("language-")) ?? "language-text").slice(9);
        const value = textOf(code);
        const known = LANGS.includes(lang);
        if (!known) errors.push(`code block language "${lang}" is not one of ${LANGS.join(", ")}`);
        // Unique against the headings too: "## Code 1" never shares an id with a block.
        const id = slugify(`code-${++codes}`, used);
        let pre: Node = el("pre", {}, [el("code", {}, [text(value)])]);
        if (known && lang !== "text") {
          const root = hl.codeToHast(value.replace(/\n$/, ""), { lang, themes: { light: "github-light", dark: "github-dark" }, defaultColor: false }) as unknown as Node;
          pre = root.children![0];
        }
        pre.properties = { className: ["b-pre"], id, tabIndex: 0 };
        out.push(
          el("div", { className: ["b-code"] }, [
            el("div", { className: ["b-code-hd"] }, [
              el("span", { className: ["c-m"] }, [text(lang === "text" ? t.code : lang)]),
              el("button", { type: "button", className: ["b-copy"], dataCopy: id, dataM7Copy: "", dataM7Lang: lang, dataM7Block: `blog-${ctx.slug}`.slice(0, 60), dataLabel: t.copy, dataDone: t.copied, hidden: true }, [text(t.copy)]),
            ]),
            pre,
          ]),
        );
        continue;
      }
      if (tag === "aside" && classes(n).includes("b-call")) {
        const name = String(n.properties?.dataCall);
        transform(n);
        const kids = n.children ?? [];
        const first = kids.find((k) => k.type === "element");
        let label = t[name as (typeof CALLOUTS)[number]];
        if (first && classes(first).includes("b-call-label")) {
          label = textOf(first).trim() || label;
          kids.splice(kids.indexOf(first), 1);
        }
        n.properties = { className: ["b-call", `b-${name}`], ariaLabel: label };
        n.children = [el("p", { className: ["b-call-t"] }, [icon(name), el("span", {}, [text(label)])]), el("div", { className: ["b-call-b"] }, kids)];
        out.push(n);
        continue;
      }
      if (tag === "a") {
        const href = String(n.properties?.href ?? "");
        const label = textOf(n).trim();
        if (!/^(\/(?!\/)|https:\/\/|#|mailto:)/.test(href)) errors.push(`link "${label}" goes to "${href}": use a path of this site, https, an anchor or mailto`);
        if (/^(\/|https?:\/\/|www\.)/.test(label) || /^[\w.-]+\.(com|org|io|dev|net)(\/|$)/.test(label)) errors.push(`link text "${label}" is an address: put the link on words ("See ...")`);
        if (/^https:\/\//.test(href) && !/^https:\/\/m7gtw\.com\//.test(href)) n.properties = { ...n.properties, rel: "noopener" };
        if (/^https:\/\/m7gtw\.com\//.test(href)) n.properties = { ...n.properties, href: href.slice("https://m7gtw.com".length) };
      }
      if (tag === "img") {
        const src = String(n.properties?.src ?? "");
        const alt = String(n.properties?.alt ?? "").trim();
        const title = n.properties?.title ? String(n.properties.title) : "";
        if (!alt) errors.push(`image ${src} has no alt text`);
        if (!/^\/blog\/[a-z0-9/._-]+\.(webp|svg)$/.test(src) || /\.\.|\/\//.test(src)) {
          errors.push(`image ${src}: a blog image is a .webp or .svg file under site/landing/public/blog/`);
          continue;
        }
        const file = join(ctx.publicDir, src);
        const size = statSync(file, { throwIfNoEntry: false });
        if (!size) {
          errors.push(`image ${src} does not exist in site/landing/public`);
          continue;
        }
        if (size.size > IMAGE_BYTES) errors.push(`image ${src} has ${Math.round(size.size / 1024)} KB; the budget is ${IMAGE_BYTES / 1024} KB`);
        const dims = imageSize(file);
        if (!dims) errors.push(`image ${src}: its width and height cannot be read`);
        const img = el("img", { src, alt, width: String(dims?.width ?? 0), height: String(dims?.height ?? 0), loading: "lazy", decoding: "async" });
        out.push(title ? el("figure", { className: ["b-fig"] }, [img, el("figcaption", {}, [text(title)])]) : img);
        continue;
      }
      if (tag === "table") {
        transform(n);
        out.push(el("div", { className: ["b-table"], tabIndex: 0, role: "region", ariaLabel: t.table }, [n]));
        continue;
      }
      transform(n);
      out.push(n);
    }
    parent.children = out;
  };
  transform(tree);
  // A paragraph left holding only a figure is unwrapped (figure is not phrasing content).
  const unwrap = (n: Node) => {
    n.children = (n.children ?? []).map((k) => (k.tagName === "p" && k.children?.length === 1 && k.children[0].tagName === "figure" ? k.children[0] : k));
    n.children.forEach(unwrap);
  };
  unwrap(tree);
  if (errors.length) throw new Error(`blog post ${ctx.slug}: ${errors.length} problem(s)\n  ${errors.join("\n  ")}`);
  return { html: hastToHtml(tree as never), headings };
}
