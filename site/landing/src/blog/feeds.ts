// The blog's feeds: RSS 2.0 at /blog/rss.xml, Atom at /blog/atom.xml
// and the releases only at /blog/releases/rss.xml. Summaries and links, no full content: the post page
// and its Markdown twin hold the text. Every value is escaped; nothing from a
// request goes in (the pages are built ahead of time).
import { COPY } from "../copy.ts";
import { TAGS } from "./taxonomy.ts";
import { AUTHORS } from "./authors.ts";
import type { Post } from "./select.ts";

export const ORIGIN = "https://m7gtw.com";

const xml = (s: string) => s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;").replace(/'/g, "&apos;");
const updatedOf = (p: Post) => p.data.updated ?? p.data.date;

export interface Feed {
  title: string;
  description: string;
  /** The page the feed follows. */
  home: string;
  /** The feed's own address. */
  self: string;
  posts: Post[];
}

export function rss(feed: Feed): string {
  const items = feed.posts.map((p) =>
    [
      "    <item>",
      `      <title>${xml(p.data.title)}</title>`,
      `      <link>${ORIGIN}${p.path}</link>`,
      `      <guid isPermaLink="true">${ORIGIN}${p.path}</guid>`,
      `      <pubDate>${p.data.date.toUTCString()}</pubDate>`,
      `      <description>${xml(p.data.description)}</description>`,
      `      <category>${xml(COPY.blog.categories[p.data.category])}</category>`,
      ...p.data.tags.map((t) => `      <category>${xml(TAGS[t])}</category>`),
      "    </item>",
    ].join("\n"),
  );
  const last = feed.posts.reduce((m, p) => Math.max(m, updatedOf(p).getTime()), 0);
  return [
    '<?xml version="1.0" encoding="UTF-8"?>',
    '<rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom">',
    "  <channel>",
    `    <title>${xml(feed.title)}</title>`,
    `    <link>${ORIGIN}${feed.home}</link>`,
    `    <description>${xml(feed.description)}</description>`,
    "    <language>en</language>",
    ...(last ? [`    <lastBuildDate>${new Date(last).toUTCString()}</lastBuildDate>`] : []),
    `    <atom:link href="${ORIGIN}${feed.self}" rel="self" type="application/rss+xml"/>`,
    ...items,
    "  </channel>",
    "</rss>",
    "",
  ].join("\n");
}

export function atom(feed: Feed): string {
  const last = feed.posts.reduce((m, p) => Math.max(m, updatedOf(p).getTime()), 0);
  const entries = feed.posts.map((p) =>
    [
      "  <entry>",
      `    <title>${xml(p.data.title)}</title>`,
      `    <link rel="alternate" type="text/html" href="${ORIGIN}${p.path}"/>`,
      `    <id>${ORIGIN}${p.path}</id>`,
      `    <published>${p.data.date.toISOString()}</published>`,
      `    <updated>${updatedOf(p).toISOString()}</updated>`,
      `    <author><name>${xml(AUTHORS[p.data.author].name)}</name></author>`,
      `    <summary>${xml(p.data.description)}</summary>`,
      ...p.data.tags.map((t) => `    <category term="${xml(t)}" label="${xml(TAGS[t])}"/>`),
      "  </entry>",
    ].join("\n"),
  );
  return [
    '<?xml version="1.0" encoding="UTF-8"?>',
    '<feed xmlns="http://www.w3.org/2005/Atom" xml:lang="en">',
    `  <title>${xml(feed.title)}</title>`,
    `  <subtitle>${xml(feed.description)}</subtitle>`,
    `  <link rel="alternate" type="text/html" href="${ORIGIN}${feed.home}"/>`,
    `  <link rel="self" type="application/atom+xml" href="${ORIGIN}${feed.self}"/>`,
    `  <id>${ORIGIN}${feed.self}</id>`,
    // An empty feed still needs a fixed date: the blog's first day.
    `  <updated>${new Date(last || Date.UTC(2026, 10, 28)).toISOString()}</updated>`,
    ...entries,
    "</feed>",
    "",
  ].join("\n");
}

const xmlResponse = (body: string, type: string) => new Response(body, { headers: { "Content-Type": `${type}; charset=utf-8` } });
export const rssResponse = (feed: Feed) => xmlResponse(rss(feed), "application/rss+xml");
export const atomResponse = (feed: Feed) => xmlResponse(atom(feed), "application/atom+xml");
