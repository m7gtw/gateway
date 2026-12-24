import fs from "node:fs";

// Layout and contrast probe shared by the theme specs. It runs in the
// page and reports what a reader would see as broken: a page wider than the
// window, text cut off by its own box, controls of one row drawn over each
// other, and text or a form control too faint for its ground.
//
// With `{ deep: true }` (the layout audit) it also reports a control a
// reader cannot reach (`outside`), text cut off by an ancestor's box (`cut`),
// text that runs out of its own box (`spill`), and text or a control drawn
// under a neighbour of the same layer (`covered`). It also checks control
// heights, inline Help alignment and panel edges in the same row.
//
// What it does not see, so a spec must not lean on it for these: text over a
// gradient or an image (skipped, the label of a primary button among them),
// the light of the background field behind glass, borders and focus rings,
// chart marks, the value typed in a field that is wider than the field, what
// an inner scroll area holds beyond the part the deep probe scrolls through,
// a scroll area of the page (not a layer) that also scrolls sideways,
// anything drawn over text by a box that takes no pointer events (a sheen, a
// decorative overlay), which the browser's hit test does not see, a cover by
// a positioned box with a z-index (taken for a layer put there on purpose),
// and a cover that falls between the three points asked of each line.

// Every flag and permission the console reads is on, so every rail entry
// shows; a new page enters this audit without anyone remembering to add it.
export function everything(fixtures) {
  const config = structuredClone(fixtures.config);
  const dir = new URL("../../src/", import.meta.url);
  const source = fs
    .readdirSync(dir)
    .filter((name) => /\.tsx?$/.test(name))
    .map((name) => fs.readFileSync(new URL(name, dir), "utf8"))
    .join("\n");
  for (const match of source.matchAll(
    /features\??\.([a-z_0-9]+)|featureAvailable\(\s*\w+,\s*"([a-z_0-9]+)"/g,
  ))
    config.features[match[1] || match[2]] = true;
  const pageFlags = source.match(/const pageFeatures\b[^=]+=(\s*\{[^}]+\})/);
  for (const [, flag] of (pageFlags?.[1] ?? "").matchAll(/: "([a-z_0-9]+)"/g))
    config.features[flag] = true;
  config.features.span_store = true;
  for (const match of source.matchAll(/can\(\s*\w+,\s*"([a-z_]+:[a-z_]+)"/g))
    if (!config.permissions.includes(match[1]))
      config.permissions.push(match[1]);
  return config;
}

// Runs inside the page (page.evaluate): no closure over this module.
export function probeLayout(options) {
  const deep = Boolean(options && options.deep);
  const out = { scroll: 0, clipped: [], overlap: [], contrast: [] };
  const visible = (el) => {
    if (!el.getClientRects().length) return false;
    // The body of a closed <details> keeps its boxes and is not drawn.
    if (!el.checkVisibility()) return false;
    const s = getComputedStyle(el);
    if (s.visibility === "hidden" || Number(s.opacity) === 0) return false;
    const r = el.getBoundingClientRect();
    // A one-pixel box is the visually hidden pattern (a table head kept for
    // screen readers), not something a reader sees cut off.
    return r.width > 1 && r.height > 1;
  };
  const name = (el) =>
    (
      el.tagName.toLowerCase() +
      (typeof el.className === "string" && el.className
        ? "." + el.className.trim().split(/\s+/).slice(0, 2).join(".")
        : "") +
      " “" +
      (el.getAttribute("aria-label") || el.textContent || "")
        .trim()
        .replace(/\s+/g, " ")
        .slice(0, 40) +
      "”"
    ).trim();
  // Where the element sits, for whoever has to find it: the classes of the
  // boxes around it, outermost first. Only the deep audit says it.
  const where = (el) => {
    if (!deep) return "";
    const path = [];
    for (let n = el.parentElement; n && path.length < 4; n = n.parentElement)
      if (typeof n.className === "string" && n.className.trim())
        path.unshift(n.className.trim().split(/\s+/)[0]);
    return path.length ? " in ." + path.join(" .") : "";
  };
  // What scrolls the page: the document, or on desktop the console's content
  // column, which is as tall as the window and holds the page while the
  // document stays still (console-shell.spec.mjs). A page too wide widens
  // that box, so it is measured there.
  const pageRoot = (() => {
    const column = document.querySelector(".main > .page-scroll");
    const overflow = column && getComputedStyle(column).overflowY;
    return overflow === "auto" || overflow === "scroll"
      ? column
      : document.documentElement;
  })();
  // Against the width the page is laid out in: a classic scrollbar takes its
  // own from the window's.
  out.scroll = Math.max(
    document.documentElement.scrollWidth - document.documentElement.clientWidth,
    pageRoot.scrollWidth - pageRoot.clientWidth,
  );

  // Text cut off by its own box: hidden overflow with no ellipsis and no
  // scrolling ancestor of its own to reach the rest.
  for (const el of document.querySelectorAll(
    "button, a, h1, h2, h3, label, th, .breadcrumbs, .eyebrow",
  )) {
    if (!visible(el) || !el.textContent.trim()) continue;
    const s = getComputedStyle(el);
    if (s.overflowX !== "hidden" && s.overflowX !== "clip") continue;
    if (s.textOverflow === "ellipsis") continue;
    if (el.scrollWidth - el.clientWidth > 1)
      out.clipped.push(name(el) + where(el));
  }

  // Controls of the same row drawn over each other.
  for (const row of document.querySelectorAll(
    ".topbar, .top-actions, .page-heading, .page-tabs, .analysis-tabs, .list-toolbar, .log-filter-actions, .analysis-filter-actions, .sidebar-bottom, .login-card",
  )) {
    if (!visible(row)) continue;
    const items = [
      ...row.querySelectorAll("button, a, input, select, [role='tab']"),
    ].filter(visible);
    for (let i = 0; i < items.length; i++)
      for (let j = i + 1; j < items.length; j++) {
        const a = items[i];
        const b = items[j];
        if (a.contains(b) || b.contains(a)) continue;
        const x = a.getBoundingClientRect();
        const y = b.getBoundingClientRect();
        const w = Math.min(x.right, y.right) - Math.max(x.left, y.left);
        const h = Math.min(x.bottom, y.bottom) - Math.max(x.top, y.top);
        if (w > 2 && h > 2)
          out.overlap.push(name(a) + " × " + name(b) + where(a));
      }
  }

  // Contrast of text against the solid fills behind it. A gradient or an
  // image in the stack cannot be composited here, so that text is skipped.
  const parse = (color) => {
    // A colour space this cannot composite is skipped, not misread.
    if (/^(color\((?!srgb )|oklch|oklab|lch|lab)/.test(color)) return null;
    const m = color.match(/[\d.]+(?:e-?\d+)?/g);
    if (!m) return null;
    const [r, g, b, a = 1] = m.map(Number);
    // A color-mix() computes to color(srgb r g b / a), in fractions of one.
    if (color.startsWith("color(srgb"))
      return { r: r * 255, g: g * 255, b: b * 255, a };
    return { r, g, b, a };
  };
  const over = (top, below) => ({
    r: top.a * top.r + (1 - top.a) * below.r,
    g: top.a * top.g + (1 - top.a) * below.g,
    b: top.a * top.b + (1 - top.a) * below.b,
    a: 1,
  });
  const lum = ({ r, g, b }) =>
    [r, g, b]
      .map((v) => v / 255)
      .map((c) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4))
      .reduce((sum, c, i) => sum + c * [0.2126, 0.7152, 0.0722][i], 0);
  const ground = (el) => {
    const layers = [];
    for (let node = el; node; node = node.parentElement) {
      const s = getComputedStyle(node);
      if (s.backgroundImage !== "none") return null;
      const c = parse(s.backgroundColor);
      if (c && c.a > 0) layers.push(c);
      if (c && c.a === 1) break;
    }
    const page = parse(
      getComputedStyle(document.documentElement).backgroundColor,
    );
    let base = page && page.a === 1 ? page : { r: 255, g: 255, b: 255, a: 1 };
    for (const layer of layers.reverse()) base = over(layer, base);
    return base;
  };
  // An opacity on the element or on a box around it fades the text into its
  // ground; the ratio is of the text as painted.
  const fades = new Map();
  const fade = (el) => {
    if (!el) return 1;
    let value = fades.get(el);
    if (value === undefined) {
      value = Number(getComputedStyle(el).opacity) * fade(el.parentElement);
      fades.set(el, value);
    }
    return value;
  };
  const painted = (fg, bg, el) => over({ ...over(fg, bg), a: fade(el) }, bg);
  // The two colours of a failing pair, as painted. Only the deep audit says them.
  const hex = ({ r, g, b }) =>
    "#" +
    [r, g, b].map((v) => Math.round(v).toString(16).padStart(2, "0")).join("");
  const colors = (ink, bg) => (deep ? ` (${hex(ink)} on ${hex(bg)})` : "");
  const seen = new Set();
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const el = node.parentElement;
    if (!el || seen.has(el) || !node.textContent.trim()) continue;
    seen.add(el);
    if (!visible(el) || el.closest("[aria-hidden='true'], :disabled, svg"))
      continue;
    const s = getComputedStyle(el);
    const fg = parse(s.color);
    const bg = ground(el);
    if (!fg || !bg) continue;
    // Faded to nothing by a box around it (an action shown on hover, a panel
    // on its way out): not there for a reader.
    if (fade(el) < 0.02) continue;
    const ink = painted(fg, bg, el);
    const a = lum(ink);
    const b = lum(bg);
    const ratio = (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
    const size = parseFloat(s.fontSize);
    const large = size >= 24 || (size >= 18.66 && Number(s.fontWeight) >= 700);
    if (ratio < (large ? 3 : 4.5) - 0.005)
      out.contrast.push(
        name(el) + " " + ratio.toFixed(2) + colors(ink, bg) + where(el),
      );
  }
  // Form controls: what is typed, and the placeholder while it is empty.
  for (const el of document.querySelectorAll("input, select, textarea")) {
    if (!visible(el) || el.disabled) continue;
    if (["checkbox", "radio", "range", "color", "file"].includes(el.type))
      continue;
    const bg = ground(el);
    if (!bg || fade(el) < 0.02) continue;
    const check = (color, what) => {
      const fg = parse(color);
      if (!fg) return;
      const ink = painted(fg, bg, el);
      const a = lum(ink);
      const b = lum(bg);
      const ratio = (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
      if (ratio < 4.5 - 0.005)
        out.contrast.push(
          name(el) +
            " " +
            what +
            " " +
            ratio.toFixed(2) +
            colors(ink, bg) +
            where(el),
        );
    };
    check(getComputedStyle(el).color, "value");
    if (el.placeholder && !el.value)
      check(getComputedStyle(el, "::placeholder").color, "placeholder");
  }
  out.contrast = [...new Set(out.contrast)];
  if (!deep) return out;

  // Check the first visible records surface through each of its wrappers.
  // Tabs choose the surface, and overlays do not take space in the page flow.
  out.recordsOrder = [];
  const content = document.querySelector(".content");
  const records =
    content && [...content.querySelectorAll("[data-records]")].find(visible);
  const beforeRecords = [
    ".page-heading",
    "[role=tablist]",
    "[role=alert]",
    "[role=status]",
    "[role=note]",
    ".identity-message",
    ".error-banner",
    ".success-banner",
    "[data-records-filter]",
    ".list-toolbar",
    ".filter-panel",
    ".access-list-tools",
    ".target-probes",
    "dialog",
    ".modal-backdrop",
    ".drawer-backdrop",
  ].join(", ");
  // A wrapper is allowed when everything it shows is allowed (a tab strip
  // around its tablist, a header row of notices).
  const allowedAbove = (el) => {
    if (el.matches(beforeRecords)) return true;
    const shownKids = [...el.children].filter(visible);
    return shownKids.length > 0 && shownKids.every(allowedAbove);
  };
  for (
    let node = records;
    node && node !== content;
    node = node.parentElement
  ) {
    for (
      let prior = node.previousElementSibling;
      prior;
      prior = prior.previousElementSibling
    ) {
      if (visible(prior) && !allowedAbove(prior))
        out.recordsOrder.push(`${name(prior)} precedes ${name(records)}`);
    }
  }

  // The deep checks of the layout audit.
  out.outside = [];
  out.sideways = [];
  out.cut = [];
  out.spill = [];
  out.covered = [];
  const vw = window.innerWidth;
  const vh = window.innerHeight;
  const styles = new Map();
  const css = (el) => {
    let s = styles.get(el);
    if (!s) styles.set(el, (s = getComputedStyle(el)));
    return s;
  };
  const scrolls = (value) => value === "auto" || value === "scroll";
  const clips = (value) => value === "hidden" || value === "clip";
  // Shown to a reader: not hidden by itself or by an ancestor's opacity.
  const shown = (el) =>
    visible(el) &&
    el.checkVisibility({ opacityProperty: true, visibilityProperty: true }) &&
    !el.closest("[aria-hidden='true'], [inert]");

  // What makes the page wider than the window: the innermost boxes past
  // its right edge that no scroll area of their own holds.
  out.wide = [];
  if (out.scroll > 0) {
    const past = [...document.body.querySelectorAll("*")].filter((el) => {
      if (!visible(el) || el.getBoundingClientRect().right <= vw + 1)
        return false;
      for (
        let n = el.parentElement;
        n && n !== pageRoot && n !== document.documentElement;
        n = n.parentElement
      )
        if (css(n).overflowX !== "visible") return false;
      return true;
    });
    const set = new Set(past);
    out.wide = past
      .filter((el) => ![...el.children].some((child) => set.has(child)))
      .slice(0, 3)
      .map((el) => name(el) + where(el));
  }

  // A control a reader cannot bring into the window: off the side with no
  // scroll area around it, or in a fixed layer (drawer, dialog, menu) that
  // is taller than the window and does not scroll.
  const controls = [
    ...document.querySelectorAll(
      "button, a[href], input, select, textarea, summary, [role='tab'], [role='menuitem'], [role='button'], [role='switch']",
    ),
  ].filter((el) => shown(el) && el.type !== "hidden");
  const flexRow = (s) =>
    s.display.includes("flex") && s.flexDirection.startsWith("row");
  const grid = (s) => s.display.includes("grid");
  const sideBySide = (a, b) => a.right <= b.left + 1 || b.right <= a.left + 1;
  const controlRows = new Map();
  for (const el of controls) {
    if (
      el.matches(
        "textarea, input:is([type='checkbox'], [type='radio'], [type='range']), select:is([multiple], [size]:not([size='1'])), [role='switch']",
      ) ||
      (el.matches("a[href]") &&
        (css(el).display === "inline" ||
          !el.matches(
            ".identity-button, .primary, .secondary, .ghost, .link-button, [role='button'], [role='tab'], [role='menuitem']",
          )))
    )
      continue;
    const rect = el.getBoundingClientRect();
    const help = el.matches(".help-tip-button");
    const center = rect.top + rect.height / 2;
    // Walk through labels, menu triggers and nested button groups. A row
    // compares only controls belonging to different items in that row.
    for (let item = el; item.parentElement; item = item.parentElement) {
      if (css(item).position === "absolute" || css(item).position === "fixed")
        break;
      const row = item.parentElement;
      const style = css(row);
      if (flexRow(style) || grid(style)) {
        if (!controlRows.has(row)) controlRows.set(row, []);
        controlRows.get(row).push({ el, item, rect, center, help });
      }
      if (
        !flexRow(style) &&
        !row.matches("label, details, .help-tip, .row-menu") &&
        style.display !== "contents"
      )
        break;
    }
  }
  const heights = new Set();
  for (const items of controlRows.values()) {
    for (let i = 0; i < items.length; i++)
      for (let j = i + 1; j < items.length; j++) {
        const a = items[i];
        const b = items[j];
        if (a.item === b.item || !sideBySide(a.rect, b.rect)) continue;
        const offset = Math.abs(a.center - b.center);
        // Help icons are measured against what they annotate, below.
        if (a.help || b.help) continue;
        if (offset <= 2 && Math.abs(a.rect.height - b.rect.height) > 1) {
          heights.add(
            `${name(a.el)} (${a.rect.height.toFixed(1)}px) × ${name(b.el)} (${b.rect.height.toFixed(1)}px)${where(a.el)}`,
          );
        }
      }
  }
  out.controlHeight = [...heights];
  // Measure the annotated control or caption. A caption may be a text
  // node, including the text inside a display:contents field label.
  out.helpAlignment = [];
  const caption = document.createRange();
  const captionRects = (node) => {
    if (node.nodeType === Node.TEXT_NODE && node.textContent.trim()) {
      caption.selectNodeContents(node);
      return [...caption.getClientRects()].filter((rect) => rect.width > 1);
    }
    if (node instanceof HTMLLabelElement && css(node).display === "contents")
      return [...node.childNodes]
        .filter((child) => !child.matches?.("input, select, textarea"))
        .flatMap(captionRects);
    if (node instanceof HTMLElement && shown(node))
      return [node.getBoundingClientRect()];
    return [];
  };
  for (const icon of controls.filter((el) => el.matches(".help-tip-button"))) {
    if (!shown(icon)) continue;
    const item = icon.closest(".help-tip") ?? icon;
    const label = item.parentElement?.matches(".field-with-help")
      ? item.parentElement.querySelector(":scope > label")
      : null;
    let peer = label ?? item.previousSibling;
    let boxes = [];
    for (; peer; peer = peer.previousSibling) {
      boxes = captionRects(peer);
      if (boxes.length) break;
    }
    if (!peer || !boxes.length) continue;
    const r = icon.getBoundingClientRect();
    const centre = (boxes[0].top + boxes.at(-1).bottom) / 2;
    const offset = Math.abs(r.top + r.height / 2 - centre);
    const annotated =
      peer.nodeType === Node.TEXT_NODE ? peer.parentElement : peer;
    if (offset > 2)
      out.helpAlignment.push(
        `${name(icon)} is ${offset.toFixed(1)}px off centre from ${name(annotated)}${where(icon)}`,
      );
  }

  out.panelAlignment = [];
  const panelRows = new Map();
  for (const el of document.querySelectorAll(
    ".panel, [data-layout-panel], article, [class$='-panel'], [class*='-panel '], [class$='-card'], [class*='-card ']",
  )) {
    const row = el.parentElement;
    if (!row || (!grid(css(row)) && !flexRow(css(row)))) continue;
    if (el.getAttribute("data-free-height")?.trim() || !shown(el)) continue;
    if (["absolute", "fixed"].includes(css(el).position)) continue;
    const rect = el.getBoundingClientRect();
    if (rect.height < 100) continue;
    if (!panelRows.has(row)) panelRows.set(row, []);
    panelRows.get(row).push({ el, rect });
  }
  for (const panels of panelRows.values())
    for (let i = 0; i < panels.length; i++)
      for (let j = i + 1; j < panels.length; j++) {
        const a = panels[i];
        const b = panels[j];
        const offset = Math.abs(a.rect.bottom - b.rect.bottom);
        if (
          sideBySide(a.rect, b.rect) &&
          Math.abs(a.rect.top - b.rect.top) <= 2 &&
          offset > 2
        )
          out.panelAlignment.push(
            `${name(a.el)} × ${name(b.el)} end ${offset.toFixed(1)}px apart${where(a.el)}`,
          );
      }
  for (const el of controls) {
    const r = el.getBoundingClientRect();
    let fixed = false;
    let scrollX = false;
    let scrollY = false;
    for (let n = el; n && n !== document.documentElement; n = n.parentElement) {
      const s = css(n);
      // A scroll area brings the control back only if it really scrolls.
      // The page's own is the `scroll` finding.
      if (n !== el && n !== pageRoot) {
        if (scrolls(s.overflowX) && n.scrollWidth - n.clientWidth > 1)
          scrollX = true;
        if (scrolls(s.overflowY) && n.scrollHeight - n.clientHeight > 1)
          scrollY = true;
      }
      if (s.position === "fixed") {
        fixed = true;
        break;
      }
    }
    const left = r.left < -1;
    const right = r.right > vw + 1;
    // Off the right of a page that scrolls is the `scroll` finding already.
    if ((left || (right && (fixed || out.scroll <= 0))) && !scrollX)
      out.outside.push(
        name(el) + (left ? " off the left" : " off the right") + where(el),
      );
    else if (fixed && (r.bottom > vh + 1 || r.top < -1) && !scrollY)
      out.outside.push(
        name(el) +
          (r.top < -1 ? " above the window" : " below the window") +
          where(el),
      );
  }

  // A layer over the page (a drawer, a dialog, a menu) that leaves the window
  // by a side, or that scrolls sideways inside: the page's own width does not
  // show either.
  for (const el of document.querySelectorAll("*")) {
    const s = css(el);
    const dialog = /^(dialog|alertdialog)$/.test(el.getAttribute("role") || "");
    // The layer itself, or the box a fixed backdrop holds.
    const held = el.parentElement && css(el.parentElement).position === "fixed";
    if (s.position !== "fixed" && !dialog && !held) continue;
    if (!shown(el)) continue;
    const r = el.getBoundingClientRect();
    if (r.left < -1 || r.right > vw + 1)
      out.outside.push(
        name(el) +
          (r.left < -1
            ? " leaves the window by the left"
            : " leaves the window by the right") +
          where(el),
      );
    if (scrolls(s.overflowY) && el.scrollWidth - el.clientWidth > 1)
      out.sideways.push(
        `${name(el)} scrolls sideways by ${el.scrollWidth - el.clientWidth}px` +
          where(el),
      );
  }

  // Every piece of text a reader sees, line by line.
  const range = document.createRange();
  const lines = (node) => {
    range.selectNodeContents(node);
    return [...range.getClientRects()].filter(
      (r) => r.width > 1 && r.height > 1,
    );
  };
  const texts = [];
  const nodes = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  for (let node = nodes.nextNode(); node; node = nodes.nextNode()) {
    const el = node.parentElement;
    if (!el || !node.textContent.trim()) continue;
    if (el.closest("svg, script, style, noscript, option, title")) continue;
    if (!shown(el)) continue;
    texts.push({ el, node });
  }
  const boxOf = (n) => {
    const b = n.getBoundingClientRect();
    const left = b.left + n.clientLeft;
    const top = b.top + n.clientTop;
    return {
      left,
      top,
      right: left + n.clientWidth,
      bottom: top + n.clientHeight,
    };
  };
  // Whether an ancestor's box cuts the line: "cut" when part of it shows and
  // part does not, "hidden" when none of it shows (a collapsed panel, a
  // closed drawer), which is not a reader's problem.
  const cutBy = (el, r) => {
    let x = true;
    let y = true;
    let n = el;
    while (n && n !== document.documentElement && (x || y)) {
      const s = css(n);
      if (s.display !== "inline" && s.display !== "contents") {
        const cx = x && clips(s.overflowX);
        const cy = y && clips(s.overflowY);
        if (x && scrolls(s.overflowX)) x = false;
        if (y && scrolls(s.overflowY)) y = false;
        if (cx || cy) {
          const box = boxOf(n);
          if (cx) {
            const seen =
              Math.min(r.right, box.right) - Math.max(r.left, box.left);
            if (seen <= 0) return "hidden";
            // An ellipsis says the rest was left out on purpose.
            if (s.textOverflow === "ellipsis") x = false;
            else if (r.width - seen > 2) return "cut";
          }
          if (cy) {
            const seen =
              Math.min(r.bottom, box.bottom) - Math.max(r.top, box.top);
            if (seen <= 0) return "hidden";
            // So does a line clamp.
            if (s.webkitLineClamp && s.webkitLineClamp !== "none") y = false;
            else if (r.height - seen > 2) return "cut";
          }
        }
      }
      // A positioned box is cut by its containing block, not by what lies
      // between; a fixed one by nothing but the window.
      if (s.position === "fixed") break;
      n = s.position === "absolute" ? n.offsetParent : n.parentElement;
    }
    return "";
  };
  const block = (el) => {
    let n = el;
    while (n.parentElement && /^(inline|contents)$/.test(css(n).display))
      n = n.parentElement;
    return n;
  };
  const seenText = [];
  for (const item of texts) {
    let state = "";
    for (const r of lines(item.node)) {
      state = cutBy(item.el, r);
      if (state) break;
      // Text that runs out of its own box, where nothing clips it: a long
      // word past the edge of a card, two lines in a one-line button.
      const b = block(item.el);
      const s = css(b);
      const box = b.getBoundingClientRect();
      if (
        s.overflowX === "visible" &&
        (r.right > box.right + 2 || r.left < box.left - 2)
      ) {
        state = "spill";
        break;
      }
      if (
        s.overflowY === "visible" &&
        (r.bottom > box.bottom + 0.4 * r.height ||
          r.top < box.top - 0.4 * r.height)
      ) {
        state = "spill";
        break;
      }
    }
    if (state === "cut") out.cut.push(name(item.el) + where(item.el));
    else if (state === "spill") out.spill.push(name(item.el) + where(item.el));
    if (state !== "hidden") seenText.push(item);
  }

  // Text or a control drawn under a neighbour. What lies on top at three
  // points of each line is asked of the browser. A box put on top on purpose
  // is another layer: a fixed or sticky one, a menu or a dialog, a positioned
  // box lifted with a z-index. A positioned box with none of these is a
  // neighbour like any other.
  const lifted = (top, el) => {
    for (
      let n = top;
      n && n !== document.body && !n.contains(el);
      n = n.parentElement
    ) {
      const s = css(n);
      if (s.position === "fixed" || s.position === "sticky") return true;
      if (
        /^(menu|listbox|tooltip|dialog|alertdialog)$/.test(
          n.getAttribute("role") || "",
        )
      )
        return true;
      if (s.position !== "static" && Number(s.zIndex) > 0) return true;
    }
    return false;
  };
  // Whether what is on top draws anything at the point: a fill, a picture or
  // its own text. A clear box stretched over a card to take its clicks hides
  // nothing.
  const paints = (top, el, x, y) => {
    for (let n = top; n && !n.contains(el); n = n.parentElement) {
      const s = css(n);
      if (s.backgroundImage !== "none") return true;
      const fill = parse(s.backgroundColor);
      if (fill && fill.a >= 0.5) return true;
      if (/^(img|svg|canvas|video)$/i.test(n.tagName)) return true;
    }
    for (const child of top.childNodes)
      if (child.nodeType === Node.TEXT_NODE && child.textContent.trim())
        for (const r of lines(child))
          if (x >= r.left && x <= r.right && y >= r.top && y <= r.bottom)
            return true;
    return false;
  };
  // Whether the point is inside every box that clips or scrolls the element.
  const inView = (el, x, y) => {
    let n = el;
    while (n && n !== document.documentElement) {
      const s = css(n);
      if (
        s.display !== "inline" &&
        (s.overflowX !== "visible" || s.overflowY !== "visible")
      ) {
        const box = boxOf(n);
        if (x < box.left || x > box.right || y < box.top || y > box.bottom)
          return false;
      }
      if (s.position === "fixed") break;
      n = s.position === "absolute" ? n.offsetParent : n.parentElement;
    }
    return true;
  };
  const pending = new Set([
    ...seenText.map((item) => ({ ...item, text: true })),
    ...controls.map((el) => ({ el })),
  ]);
  // Asking the browser where each line is, for everything still pending at
  // every scroll position, is what made a long page slow: the cost was the
  // lines of the page times its screens (the benchmark page, 8,900 pieces of
  // text and 75 positions, took 1.6 of the probe's 1.9 s, and the six audits
  // after one test ran past the fixture's 60 s on a CI runner; it now takes
  // 0.4 of 0.7 s). So a piece is asked only where the answer can differ from
  // one already had:
  // - Scrolling the window moves everything by the same amount, except what
  //   is fixed or sticky or inside such a box. For the rest (`rigid`), the
  //   place of its lines in the document is kept from the first time they
  //   are measured (`span`), and a position where they are all above or
  //   below the window is skipped: every point of theirs would have been
  //   refused as out of the window anyway.
  // - Scrolling an area inside the page moves only what the area holds.
  //   What lies outside is where it was with the window at its own position
  //   (`rest`, kept from that pass for what is not rigid), already asked; it
  //   is asked again only if it sits at the height of the area's box, where
  //   what the area shows on top of it can change.
  const root =
    pageRoot === document.documentElement
      ? document.scrollingElement
      : pageRoot;
  const rigidity = new Map();
  // What is outside the content column does not move with it.
  const rigid = (el) => {
    if (el === root) return true;
    if (!el || el === document.documentElement)
      return root === document.scrollingElement;
    let value = rigidity.get(el);
    if (value === undefined) {
      const position = css(el).position;
      value =
        position !== "fixed" &&
        position !== "sticky" &&
        rigid(el.parentElement);
      rigidity.set(el, value);
    }
    return value;
  };
  const sweep = (area, resting) => {
    const windowTop = root.scrollTop;
    const box = area === root ? null : area.getBoundingClientRect();
    for (const item of pending) {
      const { el } = item;
      // The hit test passes through an element that takes no pointer
      // events, so it cannot be asked about one.
      if (css(el).pointerEvents === "none") {
        pending.delete(item);
        continue;
      }
      // Its lines in the window, from where they are in the document. Not
      // of what the scrolled area holds: that has just moved.
      const outside = !box || !area.contains(el);
      if (outside && item.span) {
        const top = item.span.top - windowTop;
        const bottom = item.span.bottom - windowTop;
        if (bottom < -2 || top > vh + 2) continue;
        if (box && (bottom < box.top - 2 || top > box.bottom + 2)) continue;
      } else if (outside && box && item.rest) {
        const { top, bottom } = item.rest;
        if (bottom < box.top - 2 || top > box.bottom + 2) continue;
      }
      const rects = item.text ? lines(item.node) : [el.getBoundingClientRect()];
      if (item.span === undefined || (resting && !item.span)) {
        const top = Math.min(...rects.map((r) => r.top));
        const bottom = Math.max(...rects.map((r) => r.bottom));
        if (item.span === undefined)
          item.span = rigid(el)
            ? { top: top + windowTop, bottom: bottom + windowTop }
            : null;
        if (resting && !item.span) item.rest = { top, bottom };
      }
      let done = rects.length > 0;
      let under = null;
      for (const r of rects) {
        const y = r.top + r.height / 2;
        for (const part of [0.5, 0.15, 0.85]) {
          const x = r.left + r.width * part;
          if (x < 0 || y < 0 || x >= vw || y >= vh) {
            done = false;
            continue;
          }
          // Scrolled out of an area: not on screen now, asked again later.
          if (!inView(el, x, y)) {
            done = false;
            continue;
          }
          const top = document.elementFromPoint(x, y);
          if (!top || top === el || el.contains(top) || top.contains(el))
            continue;
          // A label and the control it names are one thing.
          if (top.closest("label")?.contains(el)) continue;
          if (lifted(top, el) || !paints(top, el, x, y)) continue;
          under = top;
          break;
        }
        if (under) break;
      }
      if (under)
        out.covered.push(name(el) + " under " + name(under) + where(el));
      if (done) pending.delete(item);
    }
  };
  // The window first, then each scroll area inside it, a screen at a time.
  const areas = [root];
  for (const el of document.querySelectorAll("*")) {
    if (areas.length > 8) break;
    if (el.scrollHeight - el.clientHeight < 40 || !visible(el)) continue;
    if (el === root || el === document.scrollingElement) continue;
    if (el === document.body) continue;
    if (scrolls(css(el).overflowY)) areas.push(el);
  }
  for (const area of areas) {
    const start = area.scrollTop;
    const page = Math.max(200, area.clientHeight * 0.8);
    const end = area.scrollHeight - area.clientHeight;
    let rested = false;
    for (let at = 0, steps = 0; steps < 16; at += page, steps++) {
      area.scrollTop = Math.min(at, end);
      const resting = area === root && area.scrollTop === start;
      if (resting) rested = true;
      sweep(area, resting);
      if (at >= end) break;
    }
    area.scrollTop = start;
    // The areas inside are measured with the window where the test left it,
    // so the window is asked there too when no step stopped on it.
    if (area === root && !rested) sweep(area, true);
  }
  for (const key of ["outside", "sideways", "cut", "spill", "covered"])
    out[key] = [...new Set(out[key])];
  return out;
}

// The audit's widths: the two desktop widths the console is used and
// recorded at, and a phone.
export const auditViewports = [
  { width: 1440, height: 900 },
  { width: 1280, height: 800 },
  { width: 390, height: 844 },
];

// Waits for what is moving to stop: a closing navigation drawer or an opening
// panel measured halfway is a false finding. Endless animations (a spinner,
// the background field) are left running. Two frames pass first, and the
// page is asked again after each wait, because a transition can start just
// after the question: a block that an IntersectionObserver reveals once the
// page loads (the landing's phone reveal: its fading headings were read
// at half opacity in about two WebKit runs in five).
export async function settle(page) {
  const still = page.evaluate(
    () =>
      new Promise((resolve) => {
        const deadline = performance.now() + 1500;
        const frame = () =>
          new Promise((r) => requestAnimationFrame(() => r()));
        (async () => {
          await frame();
          await frame();
          for (;;) {
            const moving = document
              .getAnimations()
              .filter(
                (a) =>
                  a.playState === "running" &&
                  a.effect?.getComputedTiming().iterations !== Infinity,
              );
            const left = deadline - performance.now();
            if (!moving.length || left <= 0) break;
            await Promise.race([
              Promise.allSettled(moving.map((a) => a.finished)),
              new Promise((r) => setTimeout(r, left)),
            ]);
            await frame();
          }
          resolve();
        })();
      }),
  );
  // A spec that installed a fake clock stops the page's own timers; the wait
  // is bounded from this side too.
  let timer;
  await Promise.race([
    still.catch(() => {}),
    new Promise((resolve) => (timer = setTimeout(resolve, 2500))),
  ]);
  clearTimeout(timer);
}

// Makes the browser read its stylesheets again. After a rule is added or
// removed through the CSSOM (the inverse controls do that), Chromium can keep
// the media rules of the window's old width through a resize: the page is
// then measured in a layout no reader would see.
export function freshStyles(page) {
  return page.evaluate(() => {
    const sheets = [...document.styleSheets].filter((sheet) => !sheet.disabled);
    for (const sheet of sheets) sheet.disabled = true;
    void document.body.offsetHeight;
    for (const sheet of sheets) sheet.disabled = false;
    void document.body.offsetHeight;
  });
}

// The deep probe as a flat list of findings, "kind: what", empty when the
// page is whole.
export async function auditLayout(page) {
  await freshStyles(page);
  await settle(page);
  const found = await page.evaluate(probeLayout, { deep: true });
  const list = [];
  if (found.scroll > 0)
    list.push(
      `scroll: the page is ${found.scroll}px wider than the window, past its edge: ${found.wide.join("; ")}`,
    );
  for (const what of found.sideways) list.push(`scroll: ${what}`);
  for (const kind of [
    "clipped",
    "cut",
    "spill",
    "overlap",
    "controlHeight",
    "helpAlignment",
    "panelAlignment",
    "recordsOrder",
    "covered",
    "outside",
    "contrast",
  ])
    for (const what of found[kind]) list.push(`${kind}: ${what}`);
  return list;
}

// The admin GETs of the main screens answer with the suite's fixtures; any
// other GET is refused with 404, or with `pending` never answered, which
// leaves every other screen in its loading state.
export function routeFixtures(
  page,
  fixtures,
  { config, login = false, pending = false } = {},
) {
  return page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    if (login && path === "/session")
      return route.fulfill({
        status: 401,
        json: { error: { message: "No session" } },
      });
    if (request.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Browser fixtures are read-only" } },
      });
    const json =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? (config ?? fixtures.config)
          : path === "/analytics"
            ? fixtures.report
            : path === "/logs"
              ? {
                  items: fixtures.events ?? [fixtures.event],
                  has_more: false,
                  next_offset: 0,
                }
              : path === "/keys"
                ? { data: fixtures.keys }
                : path === "/teams"
                  ? { data: fixtures.teams }
                  : path === "/users"
                    ? { data: fixtures.users }
                    : path === "/workloads"
                      ? fixtures.workloads
                      : path === "/audit"
                        ? fixtures.audit
                        : path === "/panic"
                          ? { engaged: false, reason: "", actor: "", at: "" }
                          : undefined;
    // A page whose data is not in the fixtures gets a refusal, which every
    // screen must already survive (it shows its own error or empty state);
    // an invented shape would crash the pages that expect another one.
    if (json === undefined && pending) return;
    if (json === undefined)
      return route.fulfill({
        status: 404,
        json: { error: { message: "Not in the browser fixtures" } },
      });
    await route.fulfill({ json });
  });
}

// Keeps what a finding looks like with the failed test: the whole page, under
// the name of the screen.
export async function picture(page, testInfo, name) {
  await testInfo.attach(name.replace(/[^\w]+/g, "-").toLowerCase(), {
    body: await page.screenshot({ fullPage: true }),
    contentType: "image/png",
  });
}

// The base rule every field starts from (theme.css) keeps a field the
// design system's when its screen's own rule is gone. A spec that proves its
// theme check can fail takes this rule away too, and may put it back.
export function dropBaseFieldRule(page) {
  return page.evaluate(() => {
    const sheets = [...document.styleSheets];
    for (const [sheet, list] of sheets.entries())
      for (let i = list.cssRules.length - 1; i >= 0; i--)
        if (list.cssRules[i].selectorText?.startsWith(":where(input")) {
          const text = list.cssRules[i].cssText;
          list.deleteRule(i);
          return { text, sheet, index: i };
        }
    throw new Error("the base field rule is not in the stylesheet");
  });
}
// Back where it was: the order of rules decides between equal selectors.
export function restoreRule(page, rule) {
  return page.evaluate(
    ({ text, sheet, index }) =>
      document.styleSheets[sheet].insertRule(text, index),
    rule,
  );
}

// Visits every tab of the page by its exact name, and the tabs a tab reveals
// (a second row inside it), calling `visit` with the trail of names after
// `drawn` says the page is ready. A tab that cannot be clicked fails the walk.
export async function eachTab(page, visit, drawn) {
  const selector = ".content [role='tab']:visible:not([disabled])";
  const names = () =>
    page
      .locator(selector)
      .evaluateAll((items) => items.map((item) => item.textContent.trim()));
  const exact = (name) =>
    new RegExp("^\\s*" + name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&") + "\\s*$");
  const seen = new Set();
  const walk = async (trail, list) => {
    for (const name of list) {
      if (seen.has(name)) continue;
      seen.add(name);
      const tab = page.locator(selector).filter({ hasText: exact(name) });
      if (!(await tab.count())) continue;
      await tab.first().click({ timeout: 5000 });
      await drawn();
      await visit([...trail, name].join(" / "));
      // What this tab added to the page's tabs is its own second row.
      const inner = (await names()).filter((other) => !list.includes(other));
      if (inner.length && trail.length < 2) await walk([...trail, name], inner);
    }
  };
  await walk([], [...new Set(await names())]);
}
