// The blog's behaviour, imported by site.ts on blog pages only. Every
// page works without it: the filter falls back to its link panel (the head
// script's m7-js class picks one before the first paint), code stays
// selectable, and the feeds are plain links.
import type { Analytics } from "../../../analytics/src/index.ts";

type Feed = "rss" | "atom" | "releases";
const FEEDS: Feed[] = ["rss", "atom", "releases"];

export function initBlog(analytics: Analytics): void {
  // The copy buttons ship hidden: they appear where the clipboard works, in
  // a header row of fixed height, so nothing moves (site.ts copies).
  if (navigator.clipboard) document.querySelectorAll<HTMLButtonElement>(".b-copy").forEach((b) => (b.hidden = false));

  // Tabs (render.ts): until now the CSS showed only the first panel; from
  // here each panel's hidden attribute does, so site.ts's tablist handler
  // (buttons, aria-selected, arrow keys) can switch them. Nothing moves.
  document.querySelectorAll<HTMLElement>("[data-tabs]").forEach((set) => {
    set.querySelectorAll<HTMLElement>(":scope > .b-tab").forEach((panel, i) => (panel.hidden = i > 0));
    set.dataset.ready = "";
  });

  // The filter select opens the static page of the choice: a path of this
  // site only, set as the location's path, so no value can name a scheme.
  document.querySelectorAll<HTMLSelectElement>("[data-m7-filter]").forEach((select) =>
    select.addEventListener("change", () => {
      const target = new URL(select.value, location.href);
      if (target.origin === location.origin && target.pathname !== location.pathname) location.pathname = target.pathname;
    }),
  );

  // A feed link followed (analytics catalogue: feed_subscribe).
  document.querySelectorAll<HTMLAnchorElement>("[data-m7-feed]").forEach((a) =>
    a.addEventListener("click", () => {
      const feed = a.dataset.m7Feed as Feed;
      if (FEEDS.includes(feed)) analytics.track("feed_subscribe", { feed });
    }),
  );

  // A post read to its end (analytics catalogue: post_read), once per page view.
  const end = document.querySelector<HTMLElement>("[data-m7-post-end]");
  const post = end?.dataset.m7Post;
  if (end && post && "IntersectionObserver" in window) {
    const io = new IntersectionObserver((entries) => {
      if (!entries.some((e) => e.isIntersecting)) return;
      analytics.track("post_read", { post });
      io.disconnect();
    });
    io.observe(end);
  }
}
