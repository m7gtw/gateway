// Public entry of the m7gtw.com analytics client. Pages import from
// here; the maintainers' analytics notes hold the setup and the event
// catalogue.
//
//   import { createAnalytics, browserEnv, bindClicks, mountConsentBanner } from "site/analytics/src/index.ts";
//   const analytics = createAnalytics(browserEnv());
//   analytics.start();
//   bindClicks(document, analytics, ["m7gtw.com", "www.m7gtw.com"], location.origin);
//   mountConsentBanner(document, analytics, { lang: "en", privacyHref: "/privacy" });

export { ANALYTICS_DEFAULTS, resolveConfig, type AnalyticsConfig } from "./config.ts";
export { EVENT_CATALOGUE, validateEvent, normalizeSearchTerm, looksPersonal, type EventName, type EventProps } from "./events.ts";
export { createConsentStore, CONSENT_KEY, VISITOR_KEY, CONSENT_VERSION, type ConsentStore, type ConsentChoice, type ConsentState } from "./consent.ts";
export { createAnalytics, browserEnv, privacySignal, scrubUrl, CONTACT_REF, BEFORE_SEND, type Analytics, type AnalyticsEnv } from "./client.ts";
export { bindClicks, bindCopyButtons, bindScrollDepth, bindVideo, createSearchTracker, documentScrollFraction, trackNotFound } from "./dom.ts";
export { bindWebVitals, VITALS_SAMPLE_RATE, MOBILE_MAX_WIDTH, type VitalsEnv, type VitalsOptions } from "./vitals.ts";
export { mountConsentBanner, BANNER_TEXT } from "./banner.ts";
export { ANALYTICS_CSP, PAGE_CSP_BASELINE, mergeCsp, serializeCsp } from "./csp.ts";
