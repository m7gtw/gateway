// Structured data of the m7gtw.com pages: Organization,
// WebSite, SoftwareApplication and FAQPage on the home page; WebPage and a
// BreadcrumbList on the legal pages. No price, rating or review is stated:
// none is published to state truthfully.
import { COPY, pagePath, CONTACT_EMAIL } from "./copy";

const ORIGIN = "https://m7gtw.com";
const organization = {
  "@type": "Organization",
  "@id": `${ORIGIN}/#organization`,
  name: "m7gtw",
  url: `${ORIGIN}/`,
  logo: `${ORIGIN}/docs/logo.png`,
  email: CONTACT_EMAIL,
};

export function homeLd(): object[] {
  const t = COPY;
  const url = `${ORIGIN}${pagePath("home")}`;
  return [
    organization,
    { "@type": "WebSite", "@id": `${ORIGIN}/#website`, name: "m7gtw", url: `${ORIGIN}/`, inLanguage: "en", publisher: { "@id": organization["@id"] } },
    {
      "@type": "SoftwareApplication",
      "@id": `${ORIGIN}/#software`,
      name: "m7gtw",
      description: t.meta.description,
      url: `${ORIGIN}/`,
      applicationCategory: "DeveloperApplication",
      applicationSubCategory: "AI gateway",
      operatingSystem: "Linux, macOS, Windows",
      softwareHelp: `${ORIGIN}/docs/`,
      publisher: { "@id": organization["@id"] },
    },
    {
      "@type": "FAQPage",
      url,
      inLanguage: "en",
      mainEntity: t.faq.items.map(([q, a]) => ({ "@type": "Question", name: q, acceptedAnswer: { "@type": "Answer", text: a } })),
    },
  ];
}

export function legalLd(page: "terms" | "privacy"): object[] {
  const t = COPY;
  const url = `${ORIGIN}${pagePath(page)}`;
  const name = page === "terms" ? t.footer.terms : t.footer.privacy;
  return [
    { "@type": "WebPage", name, url, inLanguage: "en", isPartOf: { "@type": "WebSite", "@id": `${ORIGIN}/#website`, url: `${ORIGIN}/` }, publisher: organization },
    {
      "@type": "BreadcrumbList",
      itemListElement: [
        { "@type": "ListItem", position: 1, name: "m7gtw", item: `${ORIGIN}${pagePath("home")}` },
        { "@type": "ListItem", position: 2, name, item: url },
      ],
    },
  ];
}
