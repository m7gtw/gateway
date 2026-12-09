// Consent banner for the persistent visitor ID.
//
// Non-modal, at the bottom of the page, in English (the site's only language).
// Accept and decline are the same component with the same size, weight and
// colour, side by side: no pre-selected choice, no "close" that means yes,
// no nagging (the choice is kept until the visitor changes it on the privacy
// page, which calls this with `force`). The page works fully without an
// answer: until one is given, the visit is simply anonymous.
// Styles live in banner.css (design-system tokens); no inline style, so the
// page CSP needs no 'unsafe-inline'.

import type { Analytics } from "./client.ts";
import type { ConsentChoice } from "./consent.ts";

export const BANNER_TEXT = {
  title: "Remember this browser?",
  body:
    "We count visits anonymously, without cookies and without storing your IP address. " +
    "If you allow it, we also keep a random ID in this browser, sent only to our own analytics, " +
    "so we can tell a returning visit from a new one. Declining changes nothing else on the site.",
  allow: "Allow",
  decline: "Decline",
  privacy: "Privacy",
};

export interface NodeLike {
  className: string;
  textContent: string | null;
  setAttribute(name: string, value: string): void;
  appendChild(child: NodeLike): unknown;
  addEventListener(type: "click", listener: () => void): void;
  remove(): void;
  focus?(): void;
}

export interface BannerDocument {
  createElement(tag: string): NodeLike;
  body: { appendChild(child: NodeLike): unknown } | null;
}

export interface BannerOptions {
  privacyHref: string;
  /** Show even when a choice exists (the privacy page's "change" button). */
  force?: boolean;
  onChoice?: (choice: ConsentChoice) => void;
}

let mounted: NodeLike | null = null;

/** Shows the banner when no choice is recorded (or when forced). Returns the element, or null when not shown. */
export function mountConsentBanner(doc: BannerDocument, analytics: Analytics, options: BannerOptions): NodeLike | null {
  // Under Do Not Track nothing is sent, so there is nothing to ask.
  if (!analytics.active()) return null;
  if (!options.force && analytics.consent.state() !== "unset") return null;
  if (!doc.body) return null;
  mounted?.remove();
  const t = BANNER_TEXT;
  const id = "m7-consent-title";

  const root = doc.createElement("section");
  root.className = "m7-consent";
  root.setAttribute("role", "region");
  root.setAttribute("aria-labelledby", id);

  const title = doc.createElement("p");
  title.className = "m7-consent__title";
  title.setAttribute("id", id);
  title.textContent = t.title;

  const body = doc.createElement("p");
  body.className = "m7-consent__body";
  body.textContent = t.body + " ";
  const link = doc.createElement("a");
  link.className = "m7-consent__link";
  link.setAttribute("href", options.privacyHref);
  link.textContent = t.privacy;
  body.appendChild(link);

  const actions = doc.createElement("div");
  actions.className = "m7-consent__actions";
  const choose = (choice: ConsentChoice) => () => {
    analytics.consent.set(choice);
    analytics.track("consent_change", { choice });
    root.remove();
    if (mounted === root) mounted = null;
    options.onChoice?.(choice);
  };
  for (const [choice, label] of [
    ["denied", t.decline],
    ["granted", t.allow],
  ] as const) {
    const button = doc.createElement("button");
    button.className = "m7-consent__button";
    button.setAttribute("type", "button");
    button.setAttribute("data-choice", choice);
    button.textContent = label;
    button.addEventListener("click", choose(choice));
    actions.appendChild(button);
  }

  root.appendChild(title);
  root.appendChild(body);
  root.appendChild(actions);
  doc.body.appendChild(root);
  mounted = root;
  return root;
}
