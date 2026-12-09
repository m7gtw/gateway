// The Markdown twin of the blog's pages: each post at /blog/<slug>.md
// (the source text under a short header) and each index at /blog/index.md,
// for agents and answer engines. Links to this site become absolute so the
// file stands on its own.
import { COPY } from "../copy.ts";
import { TAGS } from "./taxonomy.ts";
import { AUTHORS } from "./authors.ts";
import type { Listed, Post } from "./select.ts";
import { ORIGIN } from "./feeds.ts";
import type { LinkTarget } from "./render.ts";

const day = (d: Date) => d.toISOString().slice(0, 10);
const absolute = (md: string) => md.replace(/\]\(\/(?!\/)/g, `](${ORIGIN}/`);
const attr = (attrs: string, name: string) => attrs.match(new RegExp(`\\b${name}="([^"]*)"`))?.[1] ?? "";

/** The page's components as plain Markdown: a link card becomes a link, a diagram an image, a video a link to its file. */
function plain(md: string, resolve?: (path: string) => LinkTarget | undefined): string {
  // Fenced code shows directives as written: only the prose between fences changes.
  return md
    .split(/(^```[\s\S]*?^```)/m)
    .map((part) => (part.startsWith("```") ? part : directives(part, resolve)))
    .join("");
}

function directives(md: string, resolve?: (path: string) => LinkTarget | undefined): string {
  return md.replace(/^::(link|diagram|video)(?:\[([^\]]*)\])?\{([^}]*)\}\s*$/gm, (line, name: string, label = "", attrs: string) => {
    if (name === "link") {
      const href = attr(attrs, "href").replace(/^https:\/\/m7gtw\.com/, "");
      const target = resolve?.(href.split("#")[0]);
      return `[${target?.title ?? href}](${ORIGIN}${href})${target?.description ? `: ${target.description}` : ""}`;
    }
    if (name === "diagram") return `![${label}](${ORIGIN}${attr(attrs, "src")})`;
    return `[${label}](${ORIGIN}${attr(attrs, "src")})`;
  });
}

export function postTwin(post: Post, resolve?: (path: string) => LinkTarget | undefined): string {
  const t = COPY.blog;
  const d = post.data;
  const meta = [
    `- ${t.published}: ${day(d.date)}`,
    ...(d.updated && day(d.updated) !== day(d.date) ? [`- ${t.updated}: ${day(d.updated)}`] : []),
    `- ${t.by}: ${AUTHORS[d.author].name}`,
    `- ${t.category}: ${t.categories[d.category]}${d.version ? ` ${d.version}` : ""}`,
    `- ${t.tags}: ${d.tags.map((x) => TAGS[x]).join(", ")}`,
    `- ${t.minutes(post.minutes)}`,
    `- HTML: ${ORIGIN}${post.path}`,
  ];
  const docs = d.docs.length ? ["", `## ${t.docs}`, "", ...d.docs.map((x) => `- [${x.title}](${ORIGIN}${x.href})`)] : [];
  return [`# ${d.title}`, "", `> ${d.description}`, "", ...meta, "", absolute(plain(post.body.trim(), resolve)), ...docs, ""].join("\n");
}

export function indexTwin(list: Listed[]): string {
  const t = COPY.blog;
  const lines = [`# ${t.feedTitle}`, "", `> ${t.description}`, "", `- RSS: ${ORIGIN}/blog/rss.xml`, `- Atom: ${ORIGIN}/blog/atom.xml`, `- ${t.releasesFeed}: ${ORIGIN}/blog/releases/rss.xml`, ""];
  for (const { post } of list) {
    lines.push(`## ${post.data.title}`, "", `${day(post.data.date)} · ${t.categories[post.data.category]}`, "", post.data.description, "", `- Markdown: ${ORIGIN}${post.twin}`, `- HTML: ${ORIGIN}${post.path}`, "");
  }
  return lines.join("\n");
}
