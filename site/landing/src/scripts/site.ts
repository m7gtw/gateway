// Behaviour of every m7gtw.com page outside /docs. The page is
// complete without it (server-rendered HTML); this adds the theme and motion
// toggles, the tabs, the moving background of the validated design and the
// request path's pulses, the copy buttons, the first-party analytics, and
// loads the m7 engine, m7 ai and the contact form only when needed, so the
// first view stays small.
import {
  bindClicks,
  bindCopyButtons,
  bindScrollDepth,
  bindWebVitals,
  browserEnv,
  createAnalytics,
  documentScrollFraction,
  mountConsentBanner,
  type Analytics,
} from "../../../analytics/src/index.ts";

const root = document.documentElement;
const page = document.querySelector<HTMLElement>(".c-pg")!;
const reduced = matchMedia("(prefers-reduced-motion: reduce)");

// ---- Analytics: off outside m7gtw.com, under DNT/GPC, and until load.
export const analytics: Analytics = createAnalytics(browserEnv());
analytics.start();
bindClicks(document, analytics, ["m7gtw.com", "www.m7gtw.com"], location.origin);
bindCopyButtons(document, analytics);
const pageType = page.dataset.page === "home" ? "landing" : page.dataset.page === "blog" ? (page.dataset.kind === "post" ? "blog_post" : "blog") : "legal";
bindScrollDepth(window, analytics, () => documentScrollFraction(document), pageType);
// Field Web Vitals: one event when the page is first hidden.
bindWebVitals(window as unknown as Parameters<typeof bindWebVitals>[0], analytics, { pageType });
// The blog's own behaviour, loaded only on its pages.
if (page.dataset.page === "blog") void import("./blog.ts").then((m) => m.initBlog(analytics));
const privacyHref = "/privacy/";
// The banner takes a minimal document shape (testable without a DOM).
const banner = document as unknown as Parameters<typeof mountConsentBanner>[0];
addEventListener("load", () => mountConsentBanner(banner, analytics, { privacyHref }), { once: true });
document.querySelectorAll("[data-m7-consent-change]").forEach((b) =>
  b.addEventListener("click", () => mountConsentBanner(banner, analytics, { privacyHref, force: true })),
);

// ---- Theme: the docs site's key and values ("starlight-theme": dark, light, auto).
// Light by default, like the docs.
const THEME_KEY = "starlight-theme";
const stored = (): "dark" | "light" | "auto" | null => {
  try {
    const v = localStorage.getItem(THEME_KEY);
    return v === "dark" || v === "light" || v === "auto" ? v : null;
  } catch {
    return null;
  }
};
const resolve = (v: ReturnType<typeof stored>) => (v === "light" || v === "dark" ? v : v === "auto" ? (matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark") : "light");
const applyTheme = (theme: "dark" | "light") => {
  root.dataset.theme = theme;
  document.querySelector('meta[name="theme-color"]')?.setAttribute("content", theme === "light" ? "#e3ecf1" : "#050a12");
};
applyTheme(resolve(stored()));
document.querySelector("[data-m7-theme]")?.addEventListener("click", () => {
  const from = root.dataset.theme === "light" ? "light" : "dark";
  const theme = from === "light" ? "dark" : "light";
  try {
    localStorage.setItem(THEME_KEY, theme);
  } catch {
    // The choice still applies to this page.
  }
  applyTheme(theme);
  analytics.track("theme_change", { theme, from });
});
addEventListener("storage", (e) => {
  if (e.key === null || e.key === THEME_KEY) applyTheme(resolve(stored()));
});

// ---- Motion: paused under reduced motion or by the visitor's own choice.
const motionButton = document.querySelector<HTMLButtonElement>("[data-m7-motion]");
let still = reduced.matches || root.dataset.motion === "off";
const setStill = (value: boolean, remember: boolean) => {
  still = value;
  page.classList.toggle("c-still", still);
  // The head script's mark of a stored "off" pauses the CSS motion too.
  if (!still) delete root.dataset.motion;
  motionButton?.setAttribute("aria-pressed", String(still));
  if (motionButton) motionButton.textContent = (still ? motionButton.dataset.play : motionButton.dataset.pause) || motionButton.textContent;
  if (remember) {
    try {
      if (still) localStorage.setItem("m7-motion", "off");
      else localStorage.removeItem("m7-motion");
    } catch {
      // Not remembered; applies to this page.
    }
  }
  if (still) {
    revealAll();
    stopPulses();
  } else startLoops();
};
const toggleMotion = () => setStill(!still, true);
motionButton?.addEventListener("click", toggleMotion);

// ---- Menu (phones).
const menuButton = document.querySelector<HTMLButtonElement>("[data-m7-menu]");
const menu = document.getElementById("c-menu");
const setMenu = (open: boolean) => {
  if (!menu || !menuButton) return;
  menu.hidden = !open;
  menuButton.setAttribute("aria-expanded", String(open));
};
menuButton?.addEventListener("click", () => setMenu(Boolean(menu?.hidden ?? true)));
menu?.addEventListener("click", (e) => {
  if ((e.target as Element).closest("a")) setMenu(false);
});
addEventListener("keydown", (e) => {
  if (e.key === "Escape") setMenu(false);
});

// ---- Tabs (console views and code samples): roving focus, arrow keys.
document.querySelectorAll<HTMLElement>('[role="tablist"]').forEach((list) => {
  const tabs = [...list.querySelectorAll<HTMLButtonElement>('[role="tab"]')];
  const select = (tab: HTMLButtonElement, focus: boolean) => {
    for (const t of tabs) {
      const on = t === tab;
      t.setAttribute("aria-selected", String(on));
      t.tabIndex = on ? 0 : -1;
      t.classList.toggle("on", on);
      const panel = document.getElementById(t.getAttribute("aria-controls") || "");
      if (panel) panel.hidden = !on;
    }
    if (focus) tab.focus();
  };
  tabs.forEach((tab, i) => {
    tab.addEventListener("click", () => select(tab, false));
    tab.addEventListener("keydown", (e) => {
      const step = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;
      if (step) {
        e.preventDefault();
        select(tabs[(i + step + tabs.length) % tabs.length], true);
      }
    });
  });
});

// ---- Phones: the journey steps show only their titles, with no way to
// open them (a button below leads to every feature in the docs), the
// quickstart keeps only its first step open, and the FAQ opens closed (the
// page was 16 screens long). The CSS folds them from the
// first paint (the head script's c-fold); this adds a button inside each
// heading (the disclosure pattern), and a tap on the step's number opens it
// too. Without scripts, or on a wider screen, everything is open.
const phone = matchMedia("(max-width: 760px)");
const folds: [HTMLElement | null, string][] = [
  [document.querySelector<HTMLElement>("#quickstart .c-qsteps"), ".c-step"],
];
const setOpen = (step: Element, open: boolean) => {
  step.classList.toggle("open", open);
  step.querySelector(".hd h3 button")?.setAttribute("aria-expanded", String(open));
};
const fold = (on: boolean) => {
  for (const [list, item] of folds)
    list?.querySelectorAll<HTMLElement>(item).forEach((step) => {
      const h3 = step.querySelector(".hd h3");
      const button = h3?.querySelector("button");
      if (!h3) return;
      if (on && !button) {
        const b = document.createElement("button");
        b.type = "button";
        if (step.dataset.body) b.setAttribute("aria-controls", step.dataset.body);
        b.setAttribute("aria-expanded", String(step.classList.contains("open")));
        b.append(...h3.childNodes);
        h3.append(b);
      } else if (!on && button) {
        h3.append(...button.childNodes);
        button.remove();
      }
    });
};
for (const [list, item] of folds)
  list?.addEventListener("click", (e) => {
    if (!phone.matches) return;
    const step = (e.target as Element).closest(".hd")?.closest(item);
    if (step) setOpen(step, !step.classList.contains("open"));
  });
fold(phone.matches);
phone.addEventListener("change", () => fold(phone.matches));
// The FAQ ships closed; a wide screen opens its first answer, as the design has it.
if (!phone.matches) document.querySelector(".c-faq details")?.setAttribute("open", "");

// Touch screens (hover: none, pointer: coarse): only composited motion; see
// landing.css, "Touch screens, nothing repaints while the page rests".
const touch = matchMedia("(hover: none) and (pointer: coarse)").matches;

// ---- Blocks appear as they scroll in (phones): a short
// fade and rise, once per block, a small stagger within one batch. The head
// script set c-rv only when motion is on and IntersectionObserver exists;
// the CSS hides nothing until then, and a fallback in the CSS shows
// everything if this part never runs. Opacity and transform only, so
// nothing moves the layout. A fast fling can carry a block from below the
// screen to above it between two observations, with no change for the
// observer to report: a block that appears also shows every block before it.
const REVEAL = ".c-stat,.c-js,.c-step,.c-dc,.c-ed";
let revealAll = () => {};
// If this runs after the CSS fallback has already shown the blocks (a slow
// network), they stay shown rather than hiding and fading in again.
if (root.classList.contains("c-rv") && performance.now() > 2400) root.classList.remove("c-rv");
if (root.classList.contains("c-rv")) {
  root.classList.add("c-rv-on");
  // The footer closes the list, so reaching the end shows whatever a fling skipped.
  const pending = [...document.querySelectorAll<HTMLElement>(`${REVEAL},.c-foot`)];
  const show = (el: Element) => el.classList.add("in");
  const io = new IntersectionObserver(
    (entries) => {
      let k = 0;
      let last = -1;
      for (const e of entries) {
        if (!e.isIntersecting) continue;
        (e.target as HTMLElement).style.setProperty("--rvd", `${Math.min(k++, 4) * 35}ms`);
        last = Math.max(last, pending.indexOf(e.target as HTMLElement));
      }
      for (const el of pending.splice(0, last + 1)) {
        show(el);
        io.unobserve(el);
      }
    },
    // A block starts to appear a fifth of a screen before it scrolls in,
    // so it is never blank on screen (it read as slow to appear).
    { rootMargin: "0px 0px 20% 0px" },
  );
  pending.forEach((el) => io.observe(el));
  // Motion paused: everything shows at once, with no fade.
  revealAll = () => {
    io.disconnect();
    root.classList.remove("c-rv", "c-rv-on");
  };
}

// ---- Copy buttons: the text of the element named by data-copy.
document.querySelectorAll<HTMLButtonElement>("[data-copy]").forEach((button) => {
  button.addEventListener("click", async () => {
    const node = document.getElementById(button.dataset.copy || "");
    const text = button.dataset.copyText ?? node?.textContent ?? "";
    try {
      await navigator.clipboard.writeText(text.endsWith("\n") ? text : `${text}\n`);
      button.textContent = button.dataset.done || "Copied";
      setTimeout(() => (button.textContent = button.dataset.label || "Copy"), 1600);
    } catch {
      if (node) {
        const range = document.createRange();
        range.selectNodeContents(node);
        getSelection()?.removeAllRanges();
        getSelection()?.addRange(range);
      }
    }
  });
});

// ---- Background drift (the background's own loop).
// On touch devices the background stays still: glass
// panels blur what is behind them, and a background that moves every frame
// makes a phone's GPU redo every blur on every frame, which made scrolling
// and typing stutter. The CSS drops the blur there too.
const aurora = touch ? null : document.querySelector<HTMLElement>("[data-m7-aurora]");
let raf = 0;
let clock = 0;
let last = 0;
const tick = (now: number) => {
  raf = still ? 0 : requestAnimationFrame(tick);
  if (!aurora || document.hidden) {
    last = now;
    return;
  }
  clock += last ? Math.min(0.1, (now - last) / 1000) : 0;
  last = now;
  const t = clock;
  const k = Math.max(0.45, Math.min(1, aurora.clientWidth / 1100));
  const items = aurora.children;
  for (let i = 0; i < items.length; i++) {
    const el = items[i] as HTMLElement;
    const kk = el.dataset.k ? +el.dataset.k : 1;
    const ws = el.dataset.s ? +el.dataset.s : 1;
    const p = 12 + ((i * 37) % 9);
    const q = 14 + ((i * 23) % 7);
    const a = i * 1.7;
    const x = Math.sin((t * 6.2832) / p + a) * 210 * k * kk;
    const y = Math.cos((t * 6.2832) / q + a * 1.3) * 130 * k * kk;
    const sx = 1.05 + 0.22 * ws * Math.sin((t * 6.2832) / (q + 3) + a);
    const sy = 1.05 + 0.22 * ws * Math.cos((t * 6.2832) / (p + 2) + a * 0.7);
    const r = 14 * ws * Math.sin((t * 6.2832) / (p + q) + a);
    if (!el.dataset.js) {
      el.style.animation = "none";
      el.dataset.js = "1";
    }
    el.style.transform = `translate3d(${x.toFixed(1)}px,${y.toFixed(1)}px,0) rotate(${r.toFixed(1)}deg) scale(${sx.toFixed(3)},${sy.toFixed(3)})`;
    el.style.opacity = `calc(var(--ao) * ${(0.82 + 0.18 * Math.sin((t * 6.2832) / (p - 3) + a * 2)).toFixed(3)})`;
  }
  aurora.style.transform = `translate3d(0,${(-(scrollY || 0) * 0.12).toFixed(1)}px,0)`;
};

// ---- The request path's pulses: a short light runs along each
// arrow of the hero's diagram (RequestPath.astro), the README's 2.6 s lap
// with its stagger. Each one is a box moved by transform, which the
// compositor animates without repainting the drawing, on every screen
// (touch screens get only composited motion). They run only while their
// layout is on screen, the page is visible and m7 ai is closed (nothing
// moves out of sight or behind the open panel); paused
// or under reduced motion there are none (setStill), and the CSS hides them.
const LAP = 2600;
const requestPath = document.querySelector<HTMLElement>("[data-m7-request-path]");
// The centred groups of both layouts (RequestPath.astro): measured once the
// fonts are in and whenever that layout is shown, then moved to the centre of
// their box. A hidden layout has no geometry, so it waits until it is shown.
const centreRequestPath = () => {
  for (const g of requestPath?.querySelectorAll<SVGGElement>("[data-rp-centre]") ?? []) {
    g.removeAttribute("transform");
    const box = g.getBBox();
    if (!box.width) continue;
    const dx = Number(g.dataset.rpCentre) - (box.x + box.width / 2);
    if (Math.abs(dx) >= 0.2) g.setAttribute("transform", `translate(${dx.toFixed(1)} 0)`);
  }
};
if (requestPath) {
  const phone = matchMedia("(max-width:760px)");
  void document.fonts.ready.then(centreRequestPath);
  phone.addEventListener("change", centreRequestPath);
}
type Pulse = { el: HTMLElement; path: SVGPathElement; delay: number; run?: Animation };
const pulses: Pulse[] = [];
const pulseLayouts = new Map<Element, boolean>();
const pulseFrames = (path: SVGPathElement): Keyframe[] => {
  const svg = path.ownerSVGElement!;
  const k = svg.clientWidth / svg.viewBox.baseVal.width;
  const length = path.getTotalLength();
  const frames: Keyframe[] = [];
  // Along the arrow in the first 60% of the lap, then out of sight until the next.
  const N = 12;
  for (let i = 0; i <= N; i++) {
    const at = path.getPointAtLength((length * i) / N);
    const ahead = path.getPointAtLength(Math.min(length, (length * i) / N + 1));
    const behind = path.getPointAtLength(Math.max(0, (length * i) / N - 1));
    const angle = (Math.atan2(ahead.y - behind.y, ahead.x - behind.x) * 180) / Math.PI;
    frames.push({
      offset: (0.6 * i) / N,
      opacity: i === 0 || i === N ? 0 : 1,
      transform: `translate(${(at.x * k).toFixed(1)}px,${(at.y * k).toFixed(1)}px) rotate(${angle.toFixed(1)}deg)`,
    });
  }
  frames.push({ ...frames[N], offset: 1 });
  return frames;
};
// They start with the background loop, after the load event (startLoops).
let pulsesReady = false;
const pulsesOn = () => pulsesReady && !still && !document.hidden && !root.classList.contains("c-ask-open");
function stopPulses() {
  for (const p of pulses) {
    p.run?.cancel();
    p.run = undefined;
  }
}
function syncPulses() {
  for (const p of pulses) {
    const layout = p.el.parentElement!;
    const go = pulsesOn() && pulseLayouts.get(layout) === true;
    if (go && !p.run && p.el.animate) {
      p.run = p.el.animate(pulseFrames(p.path), { duration: LAP, delay: p.delay * 1000, iterations: Infinity, easing: "linear" });
    } else if (p.run) {
      if (go) p.run.play();
      else p.run.pause();
    }
  }
}
if (requestPath) {
  for (const path of requestPath.querySelectorAll<SVGPathElement>("[data-rp-pulse]")) {
    const layout = path.closest(".c-rp-l")!;
    pulseLayouts.set(layout, false);
    for (const delay of (path.dataset.rpPulse || "0").split(" ")) {
      const el = document.createElement("i");
      el.className = "c-rp-p";
      layout.append(el);
      pulses.push({ el, path, delay: +delay });
    }
  }
  if ("IntersectionObserver" in window) {
    const seen = new IntersectionObserver((entries) => {
      for (const e of entries) pulseLayouts.set(e.target, e.isIntersecting);
      syncPulses();
    });
    pulseLayouts.forEach((_, layout) => seen.observe(layout));
  }
  // A new width redraws the drawing at another scale: the runs start again.
  let width = requestPath.clientWidth;
  new ResizeObserver(() => {
    if (requestPath.clientWidth === width) return;
    width = requestPath.clientWidth;
    stopPulses();
    syncPulses();
  }).observe(requestPath);
  document.addEventListener("visibilitychange", syncPulses);
  new MutationObserver(syncPulses).observe(root, { attributes: true, attributeFilter: ["class"] });
}

function startLoops() {
  if (still) return;
  if (aurora && !raf) {
    last = 0;
    raf = requestAnimationFrame(tick);
  }
  pulsesReady = true;
  syncPulses();
}
// After the first paint and the load event: the loop never competes with
// the page's own rendering.
const idle = (fn: () => void) => ("requestIdleCallback" in window ? requestIdleCallback(fn, { timeout: 2000 }) : setTimeout(fn, 600));
addEventListener("load", () => idle(() => setStill(still, false)), { once: true });
reduced.addEventListener("change", () => setStill(reduced.matches, false));

// The glass highlight follows the pointer across the page; not
// on touch screens, where each gesture's pointer moves would repaint every
// glass panel, the sticky header's included.
page.addEventListener(
  "pointermove",
  (e) => {
    if (reduced.matches || e.pointerType !== "mouse") return;
    const x = innerWidth ? e.clientX / innerWidth : 0.5;
    page.style.setProperty("--hx", `${(0.9 - x * 1.8).toFixed(2)}px`);
  },
  { passive: true },
);

// ---- The static m7 marks (header, footer, cards) animate only on screen.
if ("IntersectionObserver" in window) {
  const marks = new IntersectionObserver((entries) => {
    for (const e of entries) (e.target as SVGElement).style.setProperty("--m7-play", e.isIntersecting ? "running" : "paused");
  });
  document.querySelectorAll('use[href="#c-bot"]').forEach((use) => use.parentElement && marks.observe(use.parentElement));
}

// ---- The live m7: the hero (interactive, one per screen) and the launcher.
let m7: Promise<typeof import("../../../../web/src/m7/index.ts")> | null = null;
const engine = () => (m7 ??= import("../../../../web/src/m7/index.ts"));
let launcherBot: { poke(): void } | null = null;
addEventListener(
  "load",
  () =>
    idle(async () => {
      try {
        // Touch screens draw the big m7 with composited CSS only and the
        // launcher's mark as it is; the engine rewrites an SVG outline every
        // frame, a full repaint on a phone.
        if (touch) return;
        const { mountM7 } = await engine();
        const hero = document.querySelector<SVGSVGElement>('[data-m7-live="hero"]');
        const launcher = document.querySelector<SVGSVGElement>('[data-m7-live="launcher"]');
        if (hero) {
          // Shown before mounting, so the first layout has the element's size.
          hero.closest(".c-m7w")?.classList.add("live");
          const bot = mountM7(hero, { fit: 0.8 });
          // Its frame loop runs only while it is on screen.
          if ("IntersectionObserver" in window)
            new IntersectionObserver((entries) => {
              if (entries.some((e) => e.isIntersecting)) bot.resume();
              else bot.pause();
            }).observe(hero);
        }
        if (launcher) {
          launcher.closest(".c-m7w")?.classList.add("live");
          launcherBot = mountM7(launcher, { fit: 0.94, interactive: false });
        }
      } catch {
        // The static mark stays.
      }
    }),
  { once: true },
);

// The big m7 on touch screens: its layers move only while it is on screen,
// and a tap makes it hop (a composited transform of its outer box).
const lite = touch ? document.querySelector<HTMLElement>(".c-m7t") : null;
if (lite) {
  const box = lite.closest<HTMLElement>(".c-botbig");
  if (box && "IntersectionObserver" in window)
    new IntersectionObserver((entries) => {
      box.style.setProperty("--m7-play", entries.some((e) => e.isIntersecting) ? "running" : "paused");
    }).observe(box);
  lite.addEventListener("click", () => {
    if (reduced.matches || still || !lite.animate) return;
    lite.animate(
      [
        { transform: "none" },
        { transform: "translateY(3%) scale(1.05,.93)", offset: 0.18 },
        { transform: "translateY(-9%) scale(.97,1.04)", offset: 0.5 },
        { transform: "none" },
      ],
      { duration: 520, easing: "cubic-bezier(.3,.7,.3,1)" },
    );
  });
}

// ---- m7 ai and the contact form: loaded on first use.
const openAsk = async (focus: boolean) => {
  const mod = await import("./m7ai.ts");
  mod.open(analytics, focus);
  if (!reduced.matches) launcherBot?.poke();
};
const launcher = document.querySelector<HTMLButtonElement>("[data-m7ai-open]");
launcher?.addEventListener("click", () => {
  if (launcher.getAttribute("aria-expanded") === "true") import("./m7ai.ts").then((m) => m.close());
  else void openAsk(true);
});
// Other buttons on the page that open m7 ai, such as the FAQ note.
for (const b of document.querySelectorAll<HTMLElement>("[data-m7ai-also]")) b.addEventListener("click", () => void openAsk(true));

const contact = document.querySelector<HTMLFormElement>("[data-m7-contact]");
if (contact) {
  const load = () => import("./contact.ts").then((m) => m.mount(contact, analytics));
  contact.addEventListener("focusin", () => void load(), { once: true });
  contact.addEventListener("submit", (e) => {
    e.preventDefault();
    void load().then((m) => m?.submit());
  });
}

// ---- The tour in a pop-up: the hero's link opens a
// modal dialog with the video playing; Esc, the close button or a click
// outside the video closes it and pauses the video.
const tour = document.querySelector<HTMLDialogElement>("[data-m7-tour]");
const tourVideo = tour?.querySelector<HTMLVideoElement>("video");
if (tour && tourVideo && typeof tour.showModal === "function") {
  for (const a of document.querySelectorAll<HTMLAnchorElement>("[data-m7-tour-open]")) {
    a.addEventListener("click", (e) => {
      e.preventDefault();
      if (!tourVideo.src) tourVideo.src = tourVideo.dataset.src || "";
      tour.showModal();
      tourVideo.focus();
      void tourVideo.play().catch(() => {});
    });
  }
  tour.querySelector("[data-m7-tour-close]")?.addEventListener("click", () => tour.close());
  tour.addEventListener("click", (e) => {
    if (e.target === tour) tour.close();
  });
  tour.addEventListener("close", () => tourVideo.pause());
}
