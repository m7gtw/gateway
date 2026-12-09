// Build-time file paths. The build always runs from site/landing (npm
// --prefix site/landing, or astro in that directory); import.meta.url is not
// stable once Astro bundles the prerender step.
import { join } from "node:path";

export const LANDING = process.cwd();
export const REPO = join(LANDING, "..", "..");
export const repoPath = (...parts: string[]) => join(REPO, ...parts);
