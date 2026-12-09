// The front matter of a blog post, strict: a key this schema does not
// name fails the build, so a typo never silently drops a field. Shared by the
// content collection (src/content.config.ts), the new-post scaffold
// (site/landing/scripts/new-post.mjs) and the tests (test/blog.test.ts).
import { z } from "astro/zod";
import { TAGS } from "./taxonomy.ts";
import { AUTHORS } from "./authors.ts";

const day = z.coerce.date().refine((d) => !Number.isNaN(d.getTime()), "a date in YYYY-MM-DD form");

export const postSchema = z
  .object({
    // The card and the feeds show the title whole: keep it short.
    title: z.string().trim().min(8).max(80),
    // The one-line summary of the card, the meta description and the feed
    // summary; under 50 characters reads as a fragment in search results.
    description: z.string().trim().min(50).max(170),
    date: day,
    updated: day.optional(),
    author: z.enum(Object.keys(AUTHORS) as [string, ...string[]]),
    category: z.enum(["article", "release"]).default("article"),
    // A release post names its version, which must be a heading of CHANGELOG.md.
    version: z.string().regex(/^\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?$/).optional(),
    tags: z.array(z.enum(Object.keys(TAGS) as [string, ...string[]])).min(1).max(4),
    // A draft is built by `astro dev` only and never ships (src/blog/select.ts).
    draft: z.boolean().default(false),
    // "Read in the docs": pages of the documentation this post builds on.
    docs: z
      .array(z.object({ title: z.string().trim().min(3).max(80), href: z.string().regex(/^\/docs\/[^\s"<>]*$/) }).strict())
      .max(8)
      .default([]),
  })
  .strict()
  .superRefine((post, ctx) => {
    if (post.category === "release" && !post.version) ctx.addIssue({ code: "custom", path: ["version"], message: "a release post names its version" });
    if (post.category !== "release" && post.version) ctx.addIssue({ code: "custom", path: ["version"], message: "only a release post has a version" });
    if (post.updated && post.updated < post.date) ctx.addIssue({ code: "custom", path: ["updated"], message: "updated is before date" });
    if (new Set(post.tags).size !== post.tags.length) ctx.addIssue({ code: "custom", path: ["tags"], message: "a tag is repeated" });
  });

export type PostData = z.infer<typeof postSchema>;
