// What the blog publishes and in which order. Pure functions over the
// posts' front matter and text, with no Astro import, so the tests run them
// directly (test/blog.test.ts).
//
// The blog is in English only: every post is a
// file in src/content/blog/en/ with one address under /blog/.
import type { PostData } from "./schema.ts";
import { CATEGORIES, RESERVED_SLUGS, WORDS_PER_MINUTE } from "./taxonomy.ts";

export interface PostSource {
  /** The collection id: "en/<slug>". */
  id: string;
  data: PostData;
  body: string;
}

export interface Post {
  id: string;
  slug: string;
  data: PostData;
  body: string;
  /** The address of the page, with its trailing slash. */
  path: string;
  /** The address of its Markdown twin. */
  twin: string;
  words: number;
  minutes: number;
}

/** A post as an index lists it. */
export interface Listed {
  post: Post;
}

const SLUG = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;
// The new-post scaffold's own words (site/landing/scripts/new-post.mjs): a published post
// that still holds one was set to draft: false before it was written.
export const SCAFFOLD_TEXT = ["One sentence of 50 to 170 characters", "Start with the answer: what changed"];

export const BLOG_ROOT = "/blog/";
export const postPath = (slug: string) => `${BLOG_ROOT}${slug}/`;
export const twinPath = (slug: string) => `${BLOG_ROOT}${slug}.md`;
export const tagPath = (tag: string) => `${BLOG_ROOT}tag/${tag}/`;
export const categoryPath = (category: string) => `${BLOG_ROOT}category/${category}/`;
export const authorPath = (author: string) => `${BLOG_ROOT}author/${author}/`;
export const pagePath = (n: number) => (n <= 1 ? BLOG_ROOT : `${BLOG_ROOT}page/${n}/`);

/** Words of the prose, without code blocks, directive fences or link targets. */
export function countWords(body: string): number {
  const text = body
    .replace(/^```[\s\S]*?^```/gm, " ")
    .replace(/^:::.*$/gm, " ")
    .replace(/\]\([^)]*\)/g, "]")
    .replace(/[#>*_`|[\]-]/g, " ");
  return text.split(/\s+/).filter((w) => /[\p{L}\p{N}]/u.test(w)).length;
}

/** Drafts are left out unless `drafts` is set, which only `astro dev` does. */
export function publishable<T extends { data: { draft: boolean } }>(sources: T[], options: { drafts: boolean }): T[] {
  return sources.filter((s) => options.drafts || !s.data.draft);
}

const newestFirst = (a: Post, b: Post) => b.data.date.getTime() - a.data.date.getTime() || a.slug.localeCompare(b.slug);

/**
 * Builds the posts from the collection's entries, after `publishable`. Throws
 * on anything the blog cannot publish correctly: a file outside en/, a slug
 * that is not lower-case words or that a route uses, two posts with one
 * address, or a release whose version CHANGELOG.md does not have.
 */
export function buildPosts(sources: PostSource[], changelogVersions: Set<string>): Post[] {
  const errors: string[] = [];
  const posts: Post[] = [];
  for (const s of sources) {
    const [folder, slug, ...rest] = s.id.split("/");
    if (folder !== "en" || !slug || rest.length) {
      errors.push(`${s.id}: a post is src/content/blog/en/<slug>.md`);
      continue;
    }
    if (!SLUG.test(slug) || /^\d+$/.test(slug) || RESERVED_SLUGS.has(slug)) errors.push(`${s.id}: the slug "${slug}" must be lower-case words joined by hyphens, and not a route name`);
    if (!s.data.draft && SCAFFOLD_TEXT.some((t) => s.data.description.includes(t) || s.body.includes(t))) errors.push(`${s.id}: still holds the new-post scaffold's placeholder text; write it before setting draft: false`);
    if (s.data.version && !changelogVersions.has(s.data.version)) errors.push(`${s.id}: version ${s.data.version} has no "## [${s.data.version}]" heading in CHANGELOG.md`);
    const words = countWords(s.body);
    posts.push({ id: s.id, slug, data: s.data, body: s.body, path: postPath(slug), twin: twinPath(slug), words, minutes: Math.max(1, Math.round(words / WORDS_PER_MINUTE)) });
  }
  const seen = new Map<string, string>();
  for (const p of posts) {
    const other = seen.get(p.path);
    if (other) errors.push(`${p.id} and ${other} share the address ${p.path}`);
    seen.set(p.path, p.id);
  }
  if (errors.length) throw new Error(`blog: ${errors.length} problem(s)\n  ${errors.join("\n  ")}`);
  return posts.sort(newestFirst);
}

/** The posts the index shows, newest first (`posts` is already in that order). */
export function listing(posts: Post[]): Listed[] {
  return posts.map((post) => ({ post }));
}

/** The older and the newer neighbour of `post` in the list. */
export function neighbours(list: Listed[], post: Post): { previous?: Listed; next?: Listed } {
  const i = list.findIndex((l) => l.post === post);
  if (i < 0) return {};
  return { previous: list[i + 1], next: i > 0 ? list[i - 1] : undefined };
}

export function paginate<T>(items: T[], size: number): T[][] {
  const pages: T[][] = [];
  for (let i = 0; i < items.length; i += size) pages.push(items.slice(i, i + size));
  return pages.length ? pages : [[]];
}

/**
 * The filter's choices with how many listed posts carry each, in a stable
 * order: every category (an empty one too, so /blog/category/release/ always
 * exists for the docs to link to), the tags and the authors in use.
 */
export function facets(list: Listed[]): { categories: [string, number][]; tags: [string, number][]; authors: [string, number][] } {
  const count = (values: string[], seed: string[] = []) => {
    const m = new Map<string, number>(seed.map((v) => [v, 0]));
    for (const v of values) m.set(v, (m.get(v) ?? 0) + 1);
    return [...m].sort((a, b) => a[0].localeCompare(b[0]));
  };
  return {
    categories: count(
      list.map((l) => l.post.data.category),
      [...CATEGORIES],
    ),
    tags: count(list.flatMap((l) => l.post.data.tags)),
    authors: count(list.map((l) => l.post.data.author)),
  };
}

/**
 * Up to `max` posts of the same list to read next: those sharing a tag with
 * `post` (or, between releases, the category), the most shared tags first,
 * then the same category, then the newest. Never the post itself; an empty
 * list when nothing is related.
 */
export function related(list: Listed[], post: Post, max: number): Listed[] {
  const tags = new Set(post.data.tags);
  return list
    .filter((l) => l.post !== post)
    .map((l) => {
      const shared = l.post.data.tags.filter((t) => tags.has(t)).length;
      const sameCategory = l.post.data.category === post.data.category;
      return { l, shared, score: shared * 2 + (sameCategory ? 1 : 0), eligible: shared > 0 || (sameCategory && post.data.category === "release") };
    })
    .filter((x) => x.eligible)
    .sort((a, b) => b.score - a.score || newestFirst(a.l.post, b.l.post))
    .slice(0, max)
    .map((x) => x.l);
}

/** The versions CHANGELOG.md has a heading for ("## [1.2.3] - date"). */
export function changelogVersions(changelog: string): Set<string> {
  return new Set([...changelog.matchAll(/^## \[(\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?)\]/gm)].map((m) => m[1]));
}
