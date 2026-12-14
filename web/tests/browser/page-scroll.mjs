// Scrolling the console's page from a spec. On desktop the content column
// scrolls and the document stays still; on a phone the document scrolls
// (console-shell.spec.mjs). Each helper moves whichever of the two does, so
// a spec that runs at both widths says it once.

// Runs in the page, as `locator.evaluate(scrollBelow, gap)`: puts the element
// `gap` px below the top of the window, clear of the top bar.
export function scrollBelow(el, gap) {
  const column = document.querySelector(".main > .page-scroll");
  for (const area of [window, column]) {
    if (!area) continue;
    area.scrollBy(0, Math.floor(el.getBoundingClientRect().top - gap));
  }
}

export const scrollPageTop = (page) =>
  page.evaluate(() => {
    window.scrollTo(0, 0);
    document.querySelector(".main > .page-scroll")?.scrollTo(0, 0);
  });

export const scrollPageEnd = (page) =>
  page.evaluate(() => {
    window.scrollTo(0, document.documentElement.scrollHeight);
    const column = document.querySelector(".main > .page-scroll");
    column?.scrollTo(0, column.scrollHeight);
  });

// How far the page is scrolled, whichever of the two scrolls.
export const pageScrollTop = (page) =>
  page.evaluate(
    () =>
      window.scrollY +
      (document.querySelector(".main > .page-scroll")?.scrollTop ?? 0),
  );

// How wide the page is laid out, whichever of the two scrolls: on desktop a
// page too wide widens the content column, not the document, so what the
// column holds past its own width is added to the document's width.
export const pageScrollWidth = (page) =>
  page.evaluate(() => {
    const root = document.documentElement.scrollWidth;
    const column = document.querySelector(".main > .page-scroll");
    if (!column) return root;
    const overflow = getComputedStyle(column).overflowX;
    if (overflow !== "auto" && overflow !== "scroll") return root;
    return root + column.scrollWidth - column.clientWidth;
  });
