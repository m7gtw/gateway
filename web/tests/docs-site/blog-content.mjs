// The blog's published posts read straight from their source files
// (site/landing/src/content/blog/en/*.md), the oracle the blog specs count
// against: a tag page, a filter panel or the related posts are checked
// against what the posts declare, never against a number written when the
// blog had three posts. Only the front matter keys the specs need are read;
// the build's own schema (src/blog/schema.ts) validates the rest.
import { readdirSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const DIR = fileURLToPath(
  new URL("../../../site/landing/src/content/blog/en/", import.meta.url),
);
const TAXONOMY = fileURLToPath(
  new URL("../../../site/landing/src/blog/taxonomy.ts", import.meta.url),
);

function frontMatter(file, text) {
  const block = /^---\n([\s\S]*?)\n---\n/.exec(text);
  if (!block) throw new Error(`${file}: no front matter`);
  const scalar = (key) => {
    const m = new RegExp(`^${key}:\\s*(.*)$`, "m").exec(block[1]);
    return m ? m[1].trim().replace(/^(["'])(.*)\1$/, "$2") : undefined;
  };
  const tags = /^tags:\s*\[([^\]]*)\]\s*$/m.exec(block[1]);
  if (!tags) throw new Error(`${file}: tags are not an inline list`);
  return {
    title: scalar("title"),
    date: scalar("date"),
    category: scalar("category") ?? "article",
    draft: scalar("draft") === "true",
    tags: tags[1]
      .split(",")
      .map((t) => t.trim())
      .filter(Boolean),
  };
}

/** Every published post: { slug, path, title, date, category, tags }. */
export function publishedPosts() {
  const posts = readdirSync(DIR)
    .filter((name) => name.endsWith(".md"))
    .map((name) => {
      const slug = name.slice(0, -3);
      return {
        slug,
        path: `/blog/${slug}/`,
        ...frontMatter(name, readFileSync(DIR + name, "utf8")),
      };
    })
    .filter((post) => !post.draft);
  if (posts.length === 0) throw new Error(`no published post in ${DIR}`);
  return posts;
}

/** The published posts that carry a tag. */
export const withTag = (tag) =>
  publishedPosts().filter((post) => post.tags.includes(tag));

/** A number the blog's taxonomy fixes (PAGE_SIZE, RELATED_MAX). */
export function taxonomyNumber(name) {
  const m = new RegExp(`export const ${name} = (\\d+);`).exec(
    readFileSync(TAXONOMY, "utf8"),
  );
  if (!m) throw new Error(`${TAXONOMY} has no ${name}`);
  return Number(m[1]);
}
