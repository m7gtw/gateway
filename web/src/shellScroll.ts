// On desktop the console is a frame the size of the window and the page's
// scroll area under the top bar scrolls, not the document (style.css, "The
// desktop frame"). Below that width the document scrolls and nothing here
// acts.

function column(): HTMLElement | null {
  const el = document.querySelector<HTMLElement>(".main > .page-scroll");
  if (!el || el.scrollHeight - el.clientHeight < 1) return null;
  return scrolls(el) ? el : null;
}

function scrolls(el: Element): boolean {
  const overflow = getComputedStyle(el).overflowY;
  return overflow === "auto" || overflow === "scroll";
}

// Another page of the rail starts at its top, whichever of the two scrolls.
export function scrollPageToTop(): void {
  window.scrollTo({ top: 0, left: 0 });
  document.querySelector(".main > .page-scroll")?.scrollTo({ top: 0, left: 0 });
}

// A browser sends the keys that scroll a page to the scroll area around the
// focus, and to the document when nothing is focused. With the document no
// longer scrolling, a reader who has just opened a page, or whose focus is on
// the rail, would press Page Down and see nothing move. Those keys go to the
// content column then, each in one step (no animation). Focus inside the
// column, in a field or under an open layer keeps the browser's own
// behavior; focus in another scroll area moves that area alone.
export function scrollPageWithKeys(event: KeyboardEvent): void {
  if (event.defaultPrevented || event.ctrlKey || event.metaKey || event.altKey)
    return;
  const el = column();
  const target = event.target;
  if (!el || !(target instanceof Element) || el.contains(target)) return;
  const unfocused =
    target === document.body || target === document.documentElement;
  // Whole pixels: the area under the top bar can be a fractional height,
  // and Space then Shift+Space must come back to the same place.
  const page = Math.round(el.clientHeight * 0.875);
  // From a control of the rail only the keys no control uses; Space and the
  // arrows are a button's, a menu's or a list's.
  const steps: Record<string, number | undefined> = {
    PageDown: page,
    PageUp: -page,
    End: el.scrollHeight,
    Home: -el.scrollHeight,
    ...(unfocused && {
      " ": event.shiftKey ? -page : page,
      ArrowDown: 40,
      ArrowUp: -40,
    }),
  };
  const step = steps[event.key];
  if (step === undefined) return;
  if (target.closest("input, textarea, select, [contenteditable]")) return;
  // The page behind an open layer does not move. Left to the browser, a key
  // pressed with the focus outside the layer still reaches the column (it
  // fills the window), animated, and the page ran on under the drawer.
  const layer = "dialog[open], [aria-modal='true'], .modal-backdrop";
  if (document.querySelector(layer)) {
    if (!target.closest(layer)) event.preventDefault();
    return;
  }
  // Focus in a scroll area of its own outside the column (the rail's menu):
  // the keys scroll that area, in one step, and never the column beside it.
  for (let box: Element | null = target; box; box = box.parentElement)
    if (box.scrollHeight - box.clientHeight > 1 && scrolls(box)) {
      event.preventDefault();
      const top =
        event.key === "Home"
          ? 0
          : event.key === "End"
            ? box.scrollHeight
            : box.scrollTop + Math.sign(step) * box.clientHeight * 0.875;
      box.scrollTo({ top, behavior: "instant" });
      return;
    }
  event.preventDefault();
  el.scrollBy({ top: step, behavior: "instant" });
}
