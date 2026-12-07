// The m7 engine acceptance specs, ported from its research folder:
// one test per item of the brief, each printing what it measured. They run
// the console's own engine (web/src/m7) on a desktop and an iPhone profile.
import { devices, expect, test } from "./audited.mjs";
import {
  bodyD,
  dragTo,
  eyeAt,
  maxDelta,
  measured,
  open,
  origin,
  pointer,
  state,
} from "./m7-helpers.mjs";

// WebKit is not installed for the console suite, so the iPhone profile runs
// the iPhone 14 viewport, scale, touch and user agent on Chromium.
const iphone = devices["iPhone 14"];
const PROFILES = [
  { name: "desktop-chromium", use: { viewport: { width: 1440, height: 900 } } },
  {
    name: "iphone",
    use: {
      viewport: iphone.viewport,
      deviceScaleFactor: iphone.deviceScaleFactor,
      isMobile: true,
      hasTouch: true,
      userAgent: iphone.userAgent,
    },
  },
];
const DIRECTIONS = [
  ["right", 1, 0],
  ["down-right", 1, 1],
  ["down", 0, 1],
  ["down-left", -1, 1],
  ["left", -1, 0],
  ["up-left", -1, -1],
  ["up", 0, -1],
  ["up-right", 1, -1],
];

for (const profile of PROFILES)
  test.describe(`m7 engine, ${profile.name}`, () => {
    test.use(profile.use);
    test.describe.configure({ timeout: 90_000 });
    test("eyes move on their own, with no input", async ({ page }) => {
      const errors = await open(page);
      const seen = [];
      for (let i = 0; i < 45; i++) {
        seen.push(await eyeAt(page, "left"));
        await page.waitForTimeout(100);
      }
      const xs = seen.map((p) => p.x);
      const ys = seen.map((p) => p.y);
      const range = Math.hypot(
        Math.max(...xs) - Math.min(...xs),
        Math.max(...ys) - Math.min(...ys),
      );
      const distinct = new Set(
        seen.map((p) => `${p.x.toFixed(1)},${p.y.toFixed(1)}`),
      ).size;
      let path = 0;
      for (let i = 1; i < seen.length; i++)
        path += Math.hypot(
          seen[i].x - seen[i - 1].x,
          seen[i].y - seen[i - 1].y,
        );
      const s = await state(page);
      measured(
        `[${profile.name}] spontaneous eye travel over 4.5s`,
        `${path.toFixed(1)}px path, ${range.toFixed(1)}px range, ${distinct}/45 distinct positions, gaze state "${s.gaze}"`,
      );
      expect(s.gaze).toBe("wander");
      expect(range).toBeGreaterThan(s.scale * 0.05);
      expect(distinct).toBeGreaterThan(8);
      expect(errors).toEqual([]);
    });
    test("eyes follow the pointer in all 8 directions", async ({
      page,
      isMobile,
    }) => {
      const errors = await open(page);
      const o = await origin(page);
      const p = await pointer(page, isMobile);
      const reach = o.scale * (isMobile ? 1.25 : 1.5);
      const got = [];
      for (const [name, dx, dy] of DIRECTIONS) {
        const len = Math.hypot(dx, dy);
        const tx = o.x - o.scale * 0.25 + (dx / len) * reach;
        const ty = o.y + o.scale * 0.05 + (dy / len) * reach;
        if (isMobile) {
          await dragTo(
            p,
            page,
            { x: o.x - o.scale * 0.2, y: o.y },
            { x: tx, y: ty },
            10,
          );
        } else {
          await p.move(tx, ty);
        }
        await page.waitForTimeout(420);
        const eye = await eyeAt(page, "left");
        const s = await state(page);
        got.push({
          name,
          dx: dx / len,
          dy: dy / len,
          x: eye.x,
          y: eye.y,
          gx: s.gazeX,
          gy: s.gazeY,
        });
        if (isMobile) {
          await p.up();
          await expect
            .poll(async () => (await state(page)).atRest, { timeout: 6e3 })
            .toBe(true);
        }
      }
      const cx = got.reduce((a, g) => a + g.x, 0) / got.length;
      const cy = got.reduce((a, g) => a + g.y, 0) / got.length;
      const report = [];
      for (const g of got) {
        const ex = g.x - cx;
        const ey = g.y - cy;
        const eyeAngle =
          (Math.acos((ex * g.dx + ey * g.dy) / (Math.hypot(ex, ey) || 1)) *
            180) /
          Math.PI;
        const gazeAngle =
          (Math.acos(
            (g.gx * g.dx + g.gy * g.dy) / (Math.hypot(g.gx, g.gy) || 1),
          ) *
            180) /
          Math.PI;
        report.push(
          `${g.name}: eye ${Math.hypot(ex, ey).toFixed(1)}px off by ${eyeAngle.toFixed(0)}\xB0, gaze off by ${gazeAngle.toFixed(0)}\xB0`,
        );
        expect(Math.hypot(ex, ey), `${g.name}: the eye moved`).toBeGreaterThan(
          o.scale * 0.06,
        );
        expect(
          eyeAngle,
          `${g.name}: the eye moved toward the pointer`,
        ).toBeLessThan(40);
        expect(gazeAngle, `${g.name}: gaze points at the pointer`).toBeLessThan(
          40,
        );
      }
      measured(`[${profile.name}] 8-direction tracking`, report.join("; "));
      expect(errors).toEqual([]);
    });
    test("blinks are not periodic", async ({ page }) => {
      const errors = await open(page);
      const starts = await page.evaluate(() => {
        const m7 = window.m7;
        m7.pause();
        const out = [];
        let count = m7.getState().blinkCount;
        for (let i = 0; i < 300 * 60; i++) {
          m7.step(1 / 60);
          const s = m7.getState();
          if (s.blinkCount !== count) {
            count = s.blinkCount;
            out.push(s.lastBlinkAt);
          }
        }
        m7.resume();
        return out;
      });
      const gaps = starts.slice(1).map((t, i) => t - starts[i]);
      const mean = gaps.reduce((a, b) => a + b, 0) / gaps.length;
      const sd = Math.sqrt(
        gaps.reduce((a, b) => a + (b - mean) ** 2, 0) / gaps.length,
      );
      const cv = sd / mean;
      const doubles = gaps.filter((g) => g < 0.6).length;
      const distinct = new Set(gaps.map((g) => g.toFixed(2))).size;
      measured(
        `[${profile.name}] blink intervals`,
        `${gaps.length} gaps in 300s, mean ${mean.toFixed(2)}s, sd ${sd.toFixed(2)}s, CV ${cv.toFixed(2)}, min ${Math.min(...gaps).toFixed(2)}s, max ${Math.max(...gaps).toFixed(2)}s, ${doubles} double blinks, ${distinct} distinct gaps`,
      );
      expect(gaps.length).toBeGreaterThan(40);
      expect(cv).toBeGreaterThan(0.35);
      expect(doubles).toBeGreaterThan(2);
      // Gaps are whole frames (1/60 s) and the seed is random per page, so
      // about 117 gaps fall on some 240 possible values: about 79% distinct on
      // average, 81 of 117 (69%) seen once under load. A periodic blink gives
      // a handful; half is far from both.
      expect(distinct).toBeGreaterThan(gaps.length * 0.5);
      const before = (await state(page)).blinkCount;
      let lowest = 1;
      await expect
        .poll(
          async () => {
            lowest = Math.min(lowest, (await eyeAt(page, "left")).sy);
            return (await state(page)).blinkCount > before && lowest < 0.6;
          },
          { timeout: 15e3, intervals: [25] },
        )
        .toBe(true);
      measured(
        `[${profile.name}] real-time blink, lowest lid scale seen`,
        lowest.toFixed(2),
      );
      expect(errors).toEqual([]);
    });
    test("dragging deforms the path and the body returns to its rest shape", async ({
      page,
      isMobile,
    }) => {
      const errors = await open(page, { reducedMotion: true });
      const o = await origin(page);
      const p = await pointer(page, isMobile);
      const rest = await bodyD(page);
      const reach = o.scale * (isMobile ? 1.3 : 2.2);
      await dragTo(
        p,
        page,
        { x: o.x + o.scale * 0.55, y: o.y - o.scale * 0.2 },
        { x: o.x + reach, y: o.y - reach * 0.45 },
        14,
      );
      await page.waitForTimeout(350);
      const mid = await bodyD(page);
      const s = await state(page);
      const delta = maxDelta(rest, mid);
      expect(s.dragging).toBe(true);
      expect(mid).not.toBe(rest);
      expect(delta).toBeGreaterThan(o.scale * 0.5);
      await p.up();
      const t0 = Date.now();
      await expect
        .poll(async () => (await state(page)).atRest, {
          timeout: 8e3,
          intervals: [50],
        })
        .toBe(true);
      const settle = Date.now() - t0;
      const after = await bodyD(page);
      const back = maxDelta(rest, after);
      measured(
        `[${profile.name}] drag`,
        `path moved ${delta.toFixed(1)}px at most (body ${(o.scale * 2).toFixed(0)}px wide), centre detached ${Math.hypot(s.centerX, s.centerY).toFixed(1)}px; after release max deviation from rest ${back}px, identical d: ${after === rest}, settled in ${settle}ms`,
      );
      expect(back).toBeLessThanOrEqual(0.01);
      expect(after).toBe(rest);
      expect(errors).toEqual([]);
    });
    test("release overshoots and oscillates, then rests exactly, with the idle sway on", async ({
      page,
      isMobile,
    }) => {
      const errors = await open(page);
      const o = await origin(page);
      const p = await pointer(page, isMobile);
      const from = o.x + o.scale * (isMobile ? -0.5 : 0.5);
      const reach = o.scale * (isMobile ? 1.7 : 2.4);
      const before = await bodyD(page);
      await dragTo(
        p,
        page,
        { x: from, y: o.y },
        { x: o.x + reach, y: o.y + reach * 0.1 },
        14,
      );
      await page.waitForTimeout(450);
      const held = await state(page);
      expect(maxDelta(before, await bodyD(page))).toBeGreaterThan(
        o.scale * 0.4,
      );
      expect(held.centerX).toBeGreaterThan(1);
      await p.up();
      let minX = Infinity;
      let crossings = 0;
      let lastSign = 1;
      const t0 = Date.now();
      let rested = -1;
      while (Date.now() - t0 < 8e3) {
        const s = await state(page);
        if (s.atRest) {
          rested = Date.now() - t0;
          break;
        }
        minX = Math.min(minX, s.centerX);
        const sign = s.centerX >= 0 ? 1 : -1;
        if (sign !== lastSign && Math.abs(s.centerX) > 0.05) {
          crossings++;
          lastSign = sign;
        }
        await page.waitForTimeout(8);
      }
      const end = await state(page);
      measured(
        `[${profile.name}] release`,
        `held centre ${held.centerX.toFixed(1)}px, overshoot to ${minX.toFixed(1)}px (${((-minX / held.centerX) * 100).toFixed(0)}% of the pull), ${crossings} zero crossings, at rest after ${rested}ms, residual displacement ${end.maxDisplacement}px, centre ${end.centerX},${end.centerY}`,
      );
      expect(rested).toBeGreaterThan(0);
      expect(minX).toBeLessThan(-0.5);
      expect(crossings).toBeGreaterThanOrEqual(1);
      expect(end.maxDisplacement).toBe(0);
      expect(end.centerX).toBe(0);
      expect(end.centerY).toBe(0);
      expect(errors).toEqual([]);
    });
    test("a click without a drag cycles the expression", async ({
      page,
      isMobile,
    }) => {
      const errors = await open(page);
      const o = await origin(page);
      const seen = [(await state(page)).expression];
      for (let i = 0; i < 4; i++) {
        if (isMobile) await page.touchscreen.tap(o.x - o.scale * 0.2, o.y);
        else await page.mouse.click(o.x - o.scale * 0.2, o.y);
        await page.waitForTimeout(150);
        const e = (await state(page)).expression;
        seen.push(e);
        await expect(page.locator("#expr")).toHaveText(e);
        await expect(page.locator("#m7-stage")).toHaveAttribute(
          "data-m7-expression",
          e,
        );
      }
      measured(`[${profile.name}] click cycle`, seen.join(" -> "));
      expect(seen).toEqual([
        "curious",
        "happy",
        "surprised",
        "sleepy",
        "curious",
      ]);
      const p = await pointer(page, isMobile);
      await dragTo(
        p,
        page,
        { x: o.x, y: o.y },
        { x: o.x + o.scale, y: o.y },
        8,
      );
      await p.up();
      expect((await state(page)).expression).toBe("curious");
      expect(errors).toEqual([]);
    });
    test("touch works on the iPhone profile", async ({
      page,
      isMobile,
      hasTouch,
    }) => {
      test.skip(!isMobile, "touch is exercised on the iPhone project");
      const errors = await open(page);
      expect(hasTouch).toBe(true);
      await page.evaluate(() => {
        window.__types = [];
        window.addEventListener(
          "pointerdown",
          (e) => window.__types.push(e.pointerType),
          true,
        );
        window.__scrolled = 0;
        window.addEventListener("scroll", () => window.__scrolled++, true);
      });
      const o = await origin(page);
      const p = await pointer(page, true);
      const before = await bodyD(page);
      const scroll0 = await page.evaluate(() => window.scrollY);
      await dragTo(
        p,
        page,
        { x: o.x - o.scale * 0.2, y: o.y },
        { x: o.x - o.scale * 0.2, y: o.y + o.scale * 1.4 },
        12,
      );
      await page.waitForTimeout(300);
      const s = await state(page);
      const delta = maxDelta(before, await bodyD(page));
      const scrollY = (await page.evaluate(() => window.scrollY)) - scroll0;
      await p.up();
      const types = await page.evaluate(() => window.__types);
      const ua = await page.evaluate(() => navigator.userAgent);
      measured(
        `[${profile.name}] touch drag`,
        `pointerType ${JSON.stringify(types)}, path moved ${delta.toFixed(1)}px, dragging ${s.dragging}, page scrolled ${scrollY}px, viewport ${page.viewportSize().width}px, UA iPhone: ${/iPhone/.test(ua)}`,
      );
      expect(types).toEqual(["touch"]);
      expect(s.dragging).toBe(true);
      expect(delta).toBeGreaterThan(o.scale * 0.4);
      expect(scrollY).toBe(0);
      await expect
        .poll(async () => (await state(page)).atRest, { timeout: 8e3 })
        .toBe(true);
      expect(errors).toEqual([]);
    });
    test("the loop pauses while the page is hidden", async ({ page }) => {
      const errors = await open(page);
      expect((await state(page)).running).toBe(true);
      const setHidden = (hidden) =>
        page.evaluate((h) => {
          Object.defineProperty(document, "hidden", {
            configurable: true,
            get: () => h,
          });
          Object.defineProperty(document, "visibilityState", {
            configurable: true,
            get: () => (h ? "hidden" : "visible"),
          });
          document.dispatchEvent(new Event("visibilitychange"));
        }, hidden);
      await setHidden(true);
      const a = await state(page);
      await page.waitForTimeout(500);
      const b = await state(page);
      await setHidden(false);
      await page.waitForTimeout(500);
      const c = await state(page);
      measured(
        `[${profile.name}] visibility`,
        `hidden: running ${b.running}, ${b.frames - a.frames} frames in 500ms; visible again: running ${c.running}, ${c.frames - b.frames} frames in 500ms (${((c.frames - b.frames) * 2).toFixed(0)} fps)`,
      );
      expect(a.running).toBe(false);
      expect(b.frames).toBe(a.frames);
      expect(c.running).toBe(true);
      expect(c.frames - b.frames).toBeGreaterThan(15);
      expect(errors).toEqual([]);
    });
    // A slow phone once drew the landing's m7 at a few frames a second and
    // the clock, capped per frame, slowed with it: blinks dragged.
    // At about 7 frames a second the engine keeps wall time.
    test("the clock keeps wall time when frames drop", async ({ page }) => {
      const errors = await open(page);
      await page.evaluate(() => {
        window.m7.pause();
        window.requestAnimationFrame = (cb) =>
          setTimeout(() => cb(performance.now()), 150);
        window.m7.resume();
      });
      const a = await state(page);
      await page.waitForTimeout(2000);
      const b = await state(page);
      const seconds = b.time - a.time;
      measured(
        `[${profile.name}] slow frames`,
        `${b.frames - a.frames} frames in 2 s of wall time advanced the clock ${seconds.toFixed(2)} s`,
      );
      expect(b.frames - a.frames).toBeLessThan(18);
      // Capped at 50 ms a frame, the clock advanced about 0.65 s here.
      expect(seconds).toBeGreaterThan(1.4);
      expect(seconds).toBeLessThan(2.4);
      expect(errors).toEqual([]);
    });
    test("reduced motion: no sway, no gaze, blinks only, and a release settles", async ({
      page,
      isMobile,
    }) => {
      const errors = await open(page, { reducedMotion: true });
      const s0 = await state(page);
      expect(s0.reducedMotion).toBe(true);
      const o = await origin(page);
      if (!isMobile) await page.mouse.move(o.x + o.scale * 2, o.y - o.scale);
      const d0 = await bodyD(page);
      const e0 = await eyeAt(page, "left");
      const ds = /* @__PURE__ */ new Set();
      const es = /* @__PURE__ */ new Set();
      for (let i = 0; i < 15; i++) {
        await page.waitForTimeout(100);
        ds.add(await bodyD(page));
        const e = await eyeAt(page, "left");
        es.add(`${e.x},${e.y}`);
      }
      const blinks = await page.evaluate(() => {
        const m7 = window.m7;
        const a = m7.getState().blinkCount;
        m7.step(40);
        return m7.getState().blinkCount - a;
      });
      const sAfter = await state(page);
      const p = await pointer(page, isMobile);
      const from = o.x + o.scale * (isMobile ? -0.5 : 0.5);
      const reach = o.scale * (isMobile ? 1.7 : 2.4);
      await dragTo(
        p,
        page,
        { x: from, y: o.y },
        { x: o.x + reach, y: o.y },
        12,
      );
      await page.waitForTimeout(400);
      const held = await state(page);
      await p.up();
      let minX = Infinity;
      const t0 = Date.now();
      while (Date.now() - t0 < 8e3) {
        const s = await state(page);
        if (s.atRest) break;
        minX = Math.min(minX, s.centerX);
        await page.waitForTimeout(8);
      }
      measured(
        `[${profile.name}] reduced motion`,
        `${ds.size} distinct outline(s) and ${es.size} distinct eye position(s) in 1.5s, gaze state "${sAfter.gaze}", ${blinks} blinks in 40 simulated seconds, release from ${held.centerX.toFixed(1)}px bottomed at ${minX.toFixed(2)}px (no overshoot)`,
      );
      expect(ds.size).toBe(1);
      expect([...ds][0]).toBe(d0);
      expect(es.size).toBe(1);
      expect([...es][0]).toBe(`${e0.x},${e0.y}`);
      expect(sAfter.gaze).toBe("still");
      expect(blinks).toBeGreaterThan(4);
      expect(held.centerX).toBeGreaterThan(1);
      expect(minX).toBeGreaterThan(-0.3);
      expect((await state(page)).atRest).toBe(true);
      expect(errors).toEqual([]);
    });
    test("all behaviours together: eyes and blinks stay alive during a drag", async ({
      page,
      isMobile,
    }) => {
      const errors = await open(page);
      const o = await origin(page);
      const p = await pointer(page, isMobile);
      const reach = o.scale * (isMobile ? 1.3 : 2);
      const before = await bodyD(page);
      await dragTo(
        p,
        page,
        { x: o.x + o.scale * 0.4, y: o.y },
        { x: o.x + reach, y: o.y - reach * 0.3 },
        12,
      );
      const blinks0 = (await state(page)).blinkCount;
      const gaze = /* @__PURE__ */ new Set();
      let stretched = 0;
      let blinked = false;
      const t0 = Date.now();
      while (Date.now() - t0 < 12e3) {
        const s = await state(page);
        gaze.add(`${s.gazeX.toFixed(2)},${s.gazeY.toFixed(2)}`);
        stretched = Math.max(stretched, maxDelta(before, await bodyD(page)));
        if (s.blinkCount > blinks0) blinked = true;
        if (blinked && Date.now() - t0 > 3500) break;
        await page.waitForTimeout(60);
      }
      const held = await state(page);
      await p.up();
      await expect
        .poll(async () => (await state(page)).atRest, { timeout: 8e3 })
        .toBe(true);
      if (isMobile) await page.touchscreen.tap(o.x - o.scale * 0.2, o.y);
      else await page.mouse.click(o.x - o.scale * 0.2, o.y);
      await expect
        .poll(async () => (await state(page)).expression)
        .toBe("happy");
      measured(
        `[${profile.name}] together`,
        `while held ${((Date.now() - t0) / 1e3).toFixed(1)}s: dragging ${held.dragging}, outline ${stretched.toFixed(1)}px from rest, ${gaze.size} distinct gaze samples, blinked ${blinked}; then rest, then click -> happy`,
      );
      expect(held.dragging).toBe(true);
      expect(stretched).toBeGreaterThan(o.scale * 0.4);
      expect(gaze.size).toBeGreaterThan(6);
      expect(blinked).toBe(true);
      expect(errors).toEqual([]);
    });
  });
