// Which build of the site this is. Read by astro.config.mjs and
// sync-docs.mjs from DOCS_SITE_TARGET:
//   gateway (default) - the build a gateway serves from docs_site.dir at
//     /docs/, next to its own Swagger UI (/docs/swagger/) and /openapi.yaml.
//     No canonical address, no analytics.
//   hosted - the public site at https://m7gtw.com/docs, built by
//     scripts/build-hosted-docs.sh: canonical URLs, sitemap, structured data,
//     its own API reference pages and the first-party analytics.
export const SITE_ORIGIN = "https://m7gtw.com";

export function buildTarget(env = process.env) {
  const value = env.DOCS_SITE_TARGET || "gateway";
  if (value !== "gateway" && value !== "hosted") throw new Error(`DOCS_SITE_TARGET must be "gateway" or "hosted", not ${JSON.stringify(value)}`);
  return value;
}
