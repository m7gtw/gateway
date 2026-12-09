// Structured data of the blog: a Blog with its posts on each index,
// and a BlogPosting (a schema.org Article) with a BreadcrumbList on each post.
// The author is the m7gtw team, published as the organization.
import { COPY, BLOG_PATH } from "../copy.ts";
import { TAGS } from "./taxonomy.ts";
import type { Listed, Post } from "./select.ts";
import { ORIGIN } from "./feeds.ts";

const organization = { "@type": "Organization", "@id": `${ORIGIN}/#organization`, name: "m7gtw", url: `${ORIGIN}/` };
const day = (d: Date) => d.toISOString().slice(0, 10);

export function blogLd(path: string, title: string, description: string, items: Listed[]): object[] {
  return [
    {
      "@type": "Blog",
      "@id": `${ORIGIN}${BLOG_PATH}#blog`,
      name: COPY.blog.feedTitle,
      headline: title,
      description,
      url: `${ORIGIN}${path}`,
      inLanguage: "en",
      publisher: organization,
      blogPost: items.map(({ post }) => ({ "@type": "BlogPosting", headline: post.data.title, url: `${ORIGIN}${post.path}`, datePublished: day(post.data.date), inLanguage: "en" })),
    },
  ];
}

export function postLd(post: Post): object[] {
  const t = COPY.blog;
  const url = `${ORIGIN}${post.path}`;
  return [
    {
      "@type": "BlogPosting",
      "@id": `${url}#post`,
      headline: post.data.title,
      description: post.data.description,
      url,
      mainEntityOfPage: url,
      datePublished: day(post.data.date),
      dateModified: day(post.data.updated ?? post.data.date),
      inLanguage: "en",
      author: organization,
      publisher: organization,
      image: `${ORIGIN}/docs/og.png`,
      articleSection: t.categories[post.data.category],
      keywords: post.data.tags.map((tag) => TAGS[tag]).join(", "),
      wordCount: post.words,
      isPartOf: { "@id": `${ORIGIN}${BLOG_PATH}#blog` },
    },
    {
      "@type": "BreadcrumbList",
      itemListElement: [
        { "@type": "ListItem", position: 1, name: t.name, item: `${ORIGIN}${BLOG_PATH}` },
        { "@type": "ListItem", position: 2, name: t.categories[post.data.category], item: `${ORIGIN}${BLOG_PATH}category/${post.data.category}/` },
        { "@type": "ListItem", position: 3, name: post.data.title, item: url },
      ],
    },
  ];
}
