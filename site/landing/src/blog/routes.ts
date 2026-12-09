// The static paths of the blog's routes, one function per route, so
// each page file under src/pages/blog/ stays one line long.
import { listed, posts } from "./posts.ts";
import { facets, paginate } from "./select.ts";
import { PAGE_SIZE } from "./taxonomy.ts";

export async function postPaths() {
  const list = await listed();
  return (await posts()).map((post) => ({ params: { slug: post.slug }, props: { post, list } }));
}

export async function pagePaths() {
  const pages = paginate(await listed(), PAGE_SIZE);
  return pages.slice(1).map((_, i) => ({ params: { n: String(i + 2) } }));
}

export async function categoryPaths() {
  return facets(await listed()).categories.map(([category]) => ({ params: { category } }));
}

export async function authorPaths() {
  return facets(await listed()).authors.map(([author]) => ({ params: { author } }));
}

export async function tagPaths() {
  return facets(await listed()).tags.map(([tag]) => ({ params: { tag } }));
}
