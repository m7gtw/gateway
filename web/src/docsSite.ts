// The documentation site is published apart from the gateway. The
// gateway reports the root its pages live under: the published address
// (docs_site.url) or "/docs/" for an operator build it serves itself.
// Anything else means there is no site to link to.
export function docsSiteRoot(value: unknown): string | undefined {
  if (typeof value !== "string" || value.length > 2048) return undefined;
  if (value === "/docs/") return value;
  try {
    const url = new URL(value);
    if (
      (url.protocol === "https:" || url.protocol === "http:") &&
      url.host &&
      value.endsWith("/") &&
      !url.username &&
      !url.password &&
      !url.search &&
      !url.hash
    )
      return value;
  } catch {
    // Not an absolute URL: no site.
  }
  return undefined;
}

// A page of the site, given as a path relative to its root ("" is the home).
export function docsHref(root: unknown, page = ""): string | undefined {
  const base = docsSiteRoot(root);
  return base === undefined ? undefined : base + page;
}
