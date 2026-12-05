// The m7 engine specs (ported from its research folder) run against a
// stage page that mounts the console's own engine source (web/src/m7),
// bundled here with Vite, and paints it with the console's tokens.
import { expect } from "@playwright/test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { build } from "vite";

const src = (path) =>
  fileURLToPath(new URL(`../../src/${path}`, import.meta.url));

let html;
async function stagePage() {
  if (html) return html;
  const out = await build({
    configFile: false,
    logLevel: "silent",
    build: {
      write: false,
      minify: false,
      lib: { entry: src("m7/index.ts"), formats: ["iife"], name: "M7" },
    },
  });
  const bundle = [out].flat()[0].output[0].code;
  if (bundle.includes("</script"))
    throw new Error("bundle closes its own script tag");
  // Only the :root token block: the font faces point at files a blank page has no base for.
  const tokens = /^:root \{\n[\s\S]*?^\}\n/m.exec(
    readFileSync(src("tokens.css"), "utf8"),
  )[0];
  html = `<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>m7 stage</title>
<style>${tokens}
body{margin:0;background:var(--color-bg);color:var(--color-text);font-family:system-ui}
.wrap{max-width:1160px;margin:0 auto;padding:32px 32px 64px}
.stage{height:480px}
.stage svg{display:block;width:100%;height:100%;-webkit-user-select:none;user-select:none;-webkit-touch-callout:none}
.tail{height:1600px}
@media (max-width:760px){.wrap{padding:20px 16px 48px}.stage{height:400px}}
</style></head><body><div class="wrap">
<section class="stage"><svg id="m7-stage" role="img" aria-label="m7 Bot, interactive"></svg></section>
<p>Expression: <output id="expr" aria-live="polite">curious</output></p>
<div class="tail"></div></div>
<script>${bundle}
window.m7 = M7.mountM7(document.getElementById("m7-stage"), {
  fit: 0.52,
  onExpression: (e) => { document.getElementById("expr").textContent = e; },
});
</script></body></html>`;
  return html;
}

/** Open the stage. Returns the console errors seen. */
export async function open(page, opts = {}) {
  const errors = [];
  page.on("console", (m) => {
    if (m.type() === "error") errors.push(m.text());
  });
  page.on("pageerror", (e) => errors.push(String(e)));
  await page.emulateMedia({
    colorScheme: opts.theme ?? "dark",
    reducedMotion: opts.reducedMotion ? "reduce" : "no-preference",
  });
  await page.setContent(await stagePage());
  await expect(page.locator("#m7-stage [data-m7-body]")).toHaveAttribute(
    "d",
    /^M/,
  );
  // Centre the stage, so every pointer target around the bot is inside the viewport.
  await page.evaluate(() =>
    document.getElementById("m7-stage").scrollIntoView({ block: "center" }),
  );
  return errors;
}

export const state = (page) =>
  page.evaluate(() => ({ ...window.m7.getState() }));
export const bodyD = (page) =>
  page.evaluate(() =>
    document.querySelector("#m7-stage [data-m7-body]").getAttribute("d"),
  );

/** Page coordinates of the bot's origin on the stage. */
export async function origin(page) {
  return page.evaluate(() => {
    const r = document.getElementById("m7-stage").getBoundingClientRect();
    const s = window.m7.getState();
    return { x: r.left + s.originX, y: r.top + s.originY, scale: s.scale };
  });
}

/** A pointer that is a mouse on desktop and a real touch on the phone profile. */
export async function pointer(page, isMobile) {
  if (!isMobile) {
    return {
      down: async (x, y) => {
        await page.mouse.move(x, y);
        await page.mouse.down();
      },
      move: async (x, y) => {
        await page.mouse.move(x, y);
      },
      up: async () => {
        await page.mouse.up();
      },
    };
  }
  const cdp = await page.context().newCDPSession(page);
  const send = (type, touchPoints) =>
    cdp.send("Input.dispatchTouchEvent", { type, touchPoints });
  return {
    down: (x, y) => send("touchStart", [{ x, y }]),
    move: (x, y) => send("touchMove", [{ x, y }]),
    up: () => send("touchEnd", []),
  };
}

/** Drag from one point to another in `steps` moves, holding at the end. */
export async function dragTo(p, page, from, to, steps = 12) {
  await p.down(from.x, from.y);
  for (let i = 1; i <= steps; i++) {
    await p.move(
      from.x + ((to.x - from.x) * i) / steps,
      from.y + ((to.y - from.y) * i) / steps,
    );
    await page.waitForTimeout(16);
  }
}

/** Centre of one eye in stage pixels, read from the DOM rather than from engine state. */
export const eyeAt = (page, side) =>
  page.evaluate((s) => {
    const t = document
      .querySelector(`#m7-stage [data-m7-eye="${s}"]`)
      .getAttribute("transform");
    const m =
      /translate\(([-\d.]+) ([-\d.]+)\).*scale\(([-\d.]+) ([-\d.]+)\)/.exec(t);
    return { x: Number(m[1]), y: Number(m[2]), sy: Number(m[4]) };
  }, side);

/** The numbers of a path `d`, for comparing two outlines point by point. */
export const numbers = (d) => (d.match(/-?\d+(\.\d+)?/g) ?? []).map(Number);

export function maxDelta(a, b) {
  const na = numbers(a);
  const nb = numbers(b);
  if (na.length !== nb.length) return Infinity;
  let m = 0;
  for (let i = 0; i < na.length; i++) m = Math.max(m, Math.abs(na[i] - nb[i]));
  return m;
}

/** Printed by every spec so the run log carries the measured values. */
export function measured(name, value) {
  console.log(`MEASURED ${name} = ${value}`);
}
