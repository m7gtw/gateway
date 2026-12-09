// Analytics configuration for the m7gtw.com pages.
//
// The website ID is the Umami website "m7gtw.com", created 2026-11-26. One
// website covers the landing page, the docs, the blog and the demo: Umami
// keeps a session inside one website, so its funnels and journeys
// (landing -> docs -> quickstart, landing -> contact) only work when every
// section reports to the same website. Sections are told apart by path.
//
// The same ID is configured in the Worker (`WEBSITE_IDS`), which refuses
// events for any other website.

export interface AnalyticsConfig {
  /** Umami website ID. */
  websiteId: string;
  /** First-party path the Worker serves: `<prefix>/s.js` and `<prefix>/api/event`. */
  pathPrefix: string;
  /** Hostnames that report; previews and local builds stay silent. */
  domains: readonly string[];
  /** Delay after the load event before the tracker is requested, in ms. */
  loadDelayMs: number;
  /** Maximum number of events kept while the tracker is still loading. */
  queueLimit: number;
  /** Query parameters kept in reported URLs; everything else is dropped. */
  keptQueryParams: readonly string[];
}

export const ANALYTICS_DEFAULTS: AnalyticsConfig = {
  websiteId: "90b9000e-b1c2-4822-ad49-e57f5a13f3d3",
  pathPrefix: "/_m7",
  // Only the apex: the Worker route and the edge rule cover m7gtw.com, and
  // www.m7gtw.com is not proxied (its redirect is configured separately).
  domains: ["m7gtw.com"],
  loadDelayMs: 1500,
  queueLimit: 30,
  keptQueryParams: ["utm_source", "utm_medium", "utm_campaign", "utm_content", "utm_term", "ref"],
};

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

/** Merges overrides over the defaults and refuses an unusable configuration. */
export function resolveConfig(overrides: Partial<AnalyticsConfig> = {}): AnalyticsConfig {
  const config: AnalyticsConfig = { ...ANALYTICS_DEFAULTS, ...overrides };
  if (!UUID.test(config.websiteId)) throw new Error("analytics: websiteId must be a UUID");
  if (!/^\/[A-Za-z0-9_-]+$/.test(config.pathPrefix)) throw new Error("analytics: pathPrefix must look like /_m7");
  if (!(config.loadDelayMs >= 0) || !(config.queueLimit >= 0)) throw new Error("analytics: delays and limits must be >= 0");
  return config;
}
