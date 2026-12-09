// The edition comparison of /docs/operate/editions/: two plan cards
// and one comparison card of capability rows, drawn from
// docs/edition-comparison.json, which scripts/render-feature-flags.py
// generates from the flag catalog, docs/edition-capabilities.json and
// docs/edition-plans.json, and the gate keeps current. sync-docs.mjs puts
// this HTML in place of the generated Markdown tables of the page; the
// Markdown twin and llms-full.txt keep the tables. Plain HTML with no blank
// line, so Markdown passes it through untouched; no inline style or script,
// which the hosted site's policy refuses. Styles: src/styles/editions.css.

const escape = (text) =>
  String(text).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);

// A 24×24 stroke icon in the text colour of its cell (design system: inline
// SVG, round caps, 1.6 stroke, no emoji).
const check =
  '<svg class="m7-ed-check" viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg>';
const included = `${check}<span class="sr-only">Included</span>`;
const missing = '<span class="m7-ed-none" aria-hidden="true">—</span><span class="sr-only">Not included</span>';
// Community has the capability; some of its options are Enterprise.
const core = `${check}<span class="m7-ed-core" aria-hidden="true">core</span><span class="sr-only">Included; some options are Enterprise</span>`;
const community = { community: included, core, enterprise: missing };
// One primary action per screen: the quickstart. Enterprise's is secondary.
const buttonClass = (side) => (side === "community" ? "m7-ed-button" : "m7-ed-button m7-ed-button--secondary");

/**
 * @param {object} data docs/edition-comparison.json
 * @param {(href: string) => string} link a docs-relative link as a site URL
 */
export function renderEditionComparison(data, link) {
  const a = (href, body, cls = "") => `<a${cls ? ` class="${cls}"` : ""} href="${escape(link(href))}">${body}</a>`;
  const plan = (side) => {
    const p = data.plans[side];
    const id = `edition-plan-${side}`;
    const more = side === "enterprise" ? `<p class="m7-ed-more">${a("#edition-table", "See every capability below")}</p>` : "";
    return [
      `<section class="m7-ed-plan m7-ed-plan--${side}" aria-labelledby="${id}">`,
      `<p class="m7-ed-label">${escape(p.label)}</p>`,
      `<h3 class="m7-ed-name" id="${id}">${escape(p.name)}</h3>`,
      `<p class="m7-ed-for">${escape(p.for)}</p>`,
      `<p class="m7-ed-deploy">${escape(p.deploy)}</p>`,
      `<p class="m7-ed-actions">${a(p.button.href, escape(p.button.text), buttonClass(side))}${p.link ? a(p.link.href, escape(p.link.text), "m7-ed-link") : ""}</p>`,
      `<p class="m7-ed-lead">${escape(p.highlights_lead)}</p>`,
      `<ul class="m7-ed-highlights">${p.highlights.map((h) => `<li>${check}${a(h.href, escape(h.label))}</li>`).join("")}</ul>`,
      more,
      "</section>",
    ].join("");
  };
  const head = (side) => {
    const p = data.plans[side];
    const cls = side === "community" ? "m7-ed-col-button m7-ed-col-button--primary" : "m7-ed-col-button";
    return `<th scope="col" class="m7-ed-plan-col m7-ed-${side}"><span class="m7-ed-col-name">${escape(p.name)}</span>${a(p.button.href, escape(p.button.text), cls)}</th>`;
  };
  const groups = data.groups.map((g) => {
    const band = `<tr class="m7-ed-band"><th scope="colgroup" colspan="3" id="edition-${g.anchor}">${escape(g.name)}</th></tr>`;
    const rows = g.rows.map(
      (r) =>
        `<tr><th scope="row">${a(r.href, escape(r.label), "m7-ed-feature")}</th><td class="m7-ed-community">${community[r.edition]}</td><td class="m7-ed-enterprise">${included}</td></tr>`,
    );
    return `<tbody>${band}${rows.join("")}</tbody>`;
  });
  const closing = data.closing;
  const closingRows = closing.rows.map(
    (r) =>
      `<tr><th scope="row">${a(r.href, escape(r.name), "m7-ed-feature")}</th><td class="m7-ed-community m7-ed-text">${escape(r.community)}</td><td class="m7-ed-enterprise m7-ed-text">${escape(r.enterprise)}</td></tr>`,
  );
  return [
    '<div class="not-content m7-editions">',
    `<p class="m7-ed-intro">${escape(data.intro)}</p>`,
    `<div class="m7-ed-plans">${plan("community")}${plan("enterprise")}</div>`,
    '<div class="m7-ed-card" id="edition-table">',
    '<table class="m7-ed-table">',
    `<caption class="sr-only">The capabilities of m7gtw by edition</caption>`,
    '<colgroup><col><col class="m7-ed-community"><col class="m7-ed-enterprise"></colgroup>',
    `<thead><tr><th scope="col" class="m7-ed-feature-col">Capability</th>${head("community")}${head("enterprise")}</tr></thead>`,
    ...groups,
    `<tbody><tr class="m7-ed-band"><th scope="colgroup" colspan="3" id="edition-licence-and-support">${escape(closing.name)}</th></tr>${closingRows.join("")}</tbody>`,
    "</table>",
    "</div>",
    `<p class="m7-ed-note"><strong>core</strong>: Community has the capability and Enterprise adds some of its options. Every flag and its edition: ${a("variables.md", "All variables")}.</p>`,
    "</div>",
  ].join("\n");
}

// The generated region of a docs page, between the markers
// scripts/render-feature-flags.py writes.
export const REGION = /<!-- generated by scripts\/render-feature-flags\.py from the flag catalog: do not edit below -->[\s\S]*?<!-- end of generated tables -->/;
