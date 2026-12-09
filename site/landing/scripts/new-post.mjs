// Scaffolds a blog post with front matter the schema accepts and
// draft: true, so it shows in `npm run dev` and never ships until a writer
// sets draft: false.
//
//   npm --prefix site/landing run new-post -- "Title of the post"
//
// Posts are in English only.
import { existsSync, mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
export const CONTENT = join(here, "..", "src", "content", "blog");

export function slugify(title) {
  return title
    .normalize("NFKD")
    .replace(/[̀-ͯ]/g, "")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-|-$/g, "");
}

const today = () => {
  const d = new Date();
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;
};

/** The file a new post gets: its path under src/content/blog/ and its text. */
export function scaffold({ title, date = today() }) {
  if (!title || title.trim().length < 8) throw new Error("new-post: give a title of at least 8 characters");
  const slug = slugify(title);
  if (!slug) throw new Error("new-post: the title has no letters or digits for a slug");
  const description = "One sentence of 50 to 170 characters: what the post shows, for the card, the feeds and search results.";
  const text = [
    "---",
    `title: ${JSON.stringify(title.trim())}`,
    `description: ${JSON.stringify(description)}`,
    `date: ${date}`,
    "author: team",
    "category: article",
    "tags: [docs]",
    "draft: true",
    "---",
    "",
    "Start with the answer: what changed, and why it matters to the reader.",
    "",
    "## First section",
    "",
    ":::reproduce",
    "The commands that prove the post's claims, from a clone of the repository:",
    "",
    "```sh",
    "git clone https://github.com/m7gtw/gateway.git",
    "```",
    ":::",
    "",
  ].join("\n");
  return { path: join("en", `${slug}.md`), slug, text };
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const post = scaffold({ title: process.argv.slice(2).join(" ") });
  const target = join(CONTENT, post.path);
  if (existsSync(target)) throw new Error(`new-post: ${target} exists already`);
  mkdirSync(dirname(target), { recursive: true });
  writeFileSync(target, post.text);
  console.log(`new-post: wrote src/content/blog/${post.path} (draft: true; preview with npm --prefix site/landing run dev)`);
}
