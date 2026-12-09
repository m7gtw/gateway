import { defineMiddleware } from "astro:middleware";

// The theme of a reader who never chose one is light, and it has to
// hold with JavaScript off too. Starlight writes data-theme="dark" on
// <html> in its Page component, which is not one of the components a site can
// override, and corrects it with the inline script of ThemeProvider.astro;
// without scripts the page stayed dark. Astro runs this middleware for every
// page while it builds the static site, so the built HTML itself says light
// and the inline script only has work to do for a reader who chose Dark or
// System.
const root = /<html\b[^>]*>/;
const framework = 'data-theme="dark"';
const fallback = 'data-theme="light"';

export const onRequest = defineMiddleware(async (_context, next) => {
  const response = await next();
  if (!(response.headers.get("content-type") || "").includes("text/html")) return response;
  const html = await response.text();
  const tag = html.match(root)?.[0];
  // A page without the attribute means the framework changed how it marks
  // the theme: stop the build instead of shipping a dark first paint.
  if (tag && !tag.includes(framework) && !tag.includes(fallback))
    throw new Error("middleware: <html> carries no data-theme to set; check the Starlight upgrade");
  const body = tag ? html.replace(tag, tag.replace(framework, fallback)) : html;
  return new Response(body, { status: response.status, statusText: response.statusText, headers: response.headers });
});
