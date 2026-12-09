// What a link card shows: the title and description of its target,
// read at build time. A docs page is read from the docs site's own content
// (docs-site/src/content/docs/, the synced copy of docs/ that the docs build
// uses); a blog post from the posts. A target that does not exist is
// undefined, and the renderer fails the build.
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { repoPath } from "../paths.ts";
import type { LinkTarget } from "./render.ts";
import type { Post } from "./select.ts";

const DOCS = repoPath("docs-site", "src", "content", "docs");

const unquote = (v: string) => v.trim().replace(/^"(.*)"$/, "$1").replace(/\\"/g, '"');

/** The first sentence of the first prose paragraph after the front matter and stamp. */
function firstSentence(body: string): string {
  const para = body
    .split(/\n\s*\n/)
    .map((p) => p.trim())
    .find((p) => p && !/^(#|\*\*Last updated|import |<|```|\||-|\d+\.|:::|>)/.test(p));
  if (!para) return "";
  const plain = para.replace(/\[([^\]]+)\]\([^)]*\)/g, "$1").replace(/[*_`]/g, "").replace(/\s+/g, " ");
  const sentence = plain.match(/^.+?[.!?](?=\s|$)/)?.[0] ?? plain;
  return sentence.length > 220 ? `${sentence.slice(0, 217).trimEnd()}…` : sentence;
}

export function docsTarget(path: string): LinkTarget | undefined {
  const rel = path.replace(/^\/docs\/?/, "").replace(/\/$/, "");
  const candidates = rel ? [`${rel}.md`, `${rel}.mdx`, `${rel}/index.md`, `${rel}/index.mdx`] : ["index.mdx", "index.md"];
  const file = candidates.map((c) => join(DOCS, c)).find((f) => existsSync(f));
  if (!file) return undefined;
  const text = readFileSync(file, "utf8");
  const front = text.match(/^---\n([\s\S]*?)\n---/)?.[1] ?? "";
  const title = unquote(front.match(/^title:\s*(.+)$/m)?.[1] ?? text.match(/^# (.+)$/m)?.[1] ?? rel);
  const declared = unquote(front.match(/^description:\s*(.+)$/m)?.[1] ?? "");
  // The docs sync cuts long descriptions with "..."; the page's own first sentence reads better.
  const description = declared && !declared.endsWith("...") ? declared : firstSentence(text.slice(text.indexOf("\n---", 3) + 4));
  return { kind: "docs", title, description };
}

export function linkResolver(posts: Post[]): (path: string) => LinkTarget | undefined {
  return (path) => {
    if (path.startsWith("/docs/")) return docsTarget(path);
    const post = posts.find((p) => p.path === path);
    return post ? { kind: "blog", title: post.data.title, description: post.data.description } : undefined;
  };
}
