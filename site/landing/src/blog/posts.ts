// The blog's posts for the pages: the content collection, without
// drafts outside `astro dev`, checked (select.ts), and each body rendered
// once (render.ts).
import { readFileSync } from "node:fs";
import { getCollection } from "astro:content";
import { repoPath } from "../paths.ts";
import { buildPosts, changelogVersions, listing, publishable, type Listed, type Post } from "./select.ts";
import { renderPost, type Rendered } from "./render.ts";
import { linkResolver } from "./links.ts";

let all: Promise<Post[]> | undefined;

/** Every published post, newest first. */
export function posts(): Promise<Post[]> {
  return (all ??= (async () => {
    const entries = await getCollection("blog");
    const sources = publishable(
      entries.map((e) => ({ id: e.id, data: e.data, body: e.body ?? "" })),
      { drafts: import.meta.env.DEV },
    );
    return buildPosts(sources, changelogVersions(readFileSync(repoPath("CHANGELOG.md"), "utf8")));
  })());
}

export async function listed(): Promise<Listed[]> {
  return listing(await posts());
}

const rendered = new Map<string, Promise<Rendered>>();
export function render(post: Post): Promise<Rendered> {
  let r = rendered.get(post.id);
  if (!r) {
    r = posts().then((all) => renderPost(post.body, { slug: post.slug, publicDir: repoPath("site", "landing", "public"), resolveLink: linkResolver(all) }));
    rendered.set(post.id, r);
  }
  return r;
}
