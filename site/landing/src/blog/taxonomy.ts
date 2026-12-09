// The blog's closed lists: which tags exist (the authors are
// src/content/authors.json, read by authors.ts). A post may
// only use what is here, so near-duplicate tags ("feature-flag", "flags")
// never split the filter. Add a tag here, with its label, in the same pull
// request as the first post that uses it.

export const TAGS: Record<string, string> = {
  agents: "Agents",
  budgets: "Budgets",
  cloudflare: "Cloudflare",
  configuration: "Configuration",
  deploy: "Deploy",
  docs: "Docs",
  evals: "Evals",
  "feature-flags": "Feature flags",
  frontend: "Frontend",
  mcp: "MCP",
  observability: "Observability",
  performance: "Performance",
  providers: "Providers",
  routing: "Routing",
  security: "Security",
  testing: "Testing",
};

export const CATEGORIES = ["article", "release"] as const;
export type Category = (typeof CATEGORIES)[number];

// The index shows this many cards per page; later pages are /blog/page/<n>/.
export const PAGE_SIZE = 12;

// Words a minute for the reading time shown on a post.
export const WORDS_PER_MINUTE = 220;

// URL segments a post slug may not take: the blog's own routes.
export const RESERVED_SLUGS = new Set(["category", "tag", "author", "page", "releases", "rss", "atom", "index"]);

// Related posts shown at the end of a post, at most.
export const RELATED_MAX = 3;
