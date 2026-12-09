// The blog's authors: one data file, src/content/authors.json, read
// at build time and held to a strict schema (an unknown key fails), so a
// post's `author` names someone the blog can describe on an author page.
import { readFileSync } from "node:fs";
import { z } from "astro/zod";
import { repoPath } from "../paths.ts";

export const authorsSchema = z.record(
  z.string().regex(/^[a-z0-9]+(?:-[a-z0-9]+)*$/),
  z
    .object({
      name: z.string().trim().min(2),
      // One or two sentences for the author page.
      bio: z.string().trim().min(2),
    })
    .strict(),
);

export type Author = z.infer<typeof authorsSchema>[string];

export const AUTHORS: Record<string, Author> = authorsSchema.parse(JSON.parse(readFileSync(repoPath("site", "landing", "src", "content", "authors.json"), "utf8")));
