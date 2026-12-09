// The blog's content collection: one Markdown file per post in
// src/content/blog/en/, the slug taken from the file name. The blog is in
// English only. The front matter schema is strict
// (src/blog/schema.ts).
import { defineCollection } from "astro:content";
import { glob } from "astro/loaders";
import { postSchema } from "./blog/schema.ts";

export const collections = {
  blog: defineCollection({
    loader: glob({ pattern: ["en/*.md"], base: "./src/content/blog" }),
    schema: postSchema,
  }),
};
