/**
 * m7: the procedural, physics-driven mascot of m7gtw.
 *
 *   const m7 = mountM7(document.querySelector('svg'), { size: 220 });
 *   m7.destroy();
 *
 * Five modules, wired here and nowhere else:
 *   shape        vector geometry of the silhouette and its idle pose
 *   physics      the damped mass-spring mesh
 *   eyes         gaze, lid and expression state machines
 *   interaction  Pointer Events
 *   renderer     SVG attribute updates
 *
 * This file owns the clock: one requestAnimationFrame loop with a clamped
 * step, paused while the page is hidden.
 */
import {
  type Expression,
  EXPRESSIONS,
  Eyes,
  type EyeInput,
  FACE_X,
  type GazeState,
  type LidState,
} from "./eyes.ts";
import { createInteraction } from "./interaction.ts";
import {
  DAMPING_RATIO,
  DETACH_DISTANCE,
  Physics,
  STIFFNESS,
} from "./physics.ts";
import { Renderer } from "./renderer.ts";
import {
  aspect,
  contains,
  createShape,
  idlePose,
  MESH_POINTS,
} from "./shape.ts";

export type { Expression, GazeState, LidState };
export { EXPRESSIONS, MESH_POINTS, STIFFNESS, DAMPING_RATIO, DETACH_DISTANCE };

/** One simulation step never advances by more than this, in seconds. */
export const MAX_FRAME = 0.05;
/** Wall-clock time a single frame may catch up, in seconds; beyond it the bot slows down. */
export const MAX_GAP = 0.25;
/** Narrowest body, in CSS pixels, at which the eyes and humps still read. */
export const MIN_LEGIBLE_SIZE = 24;

export interface M7Params {
  /** Spring stiffness multiplier, 0.25 to 2.5. Default 1. */
  elasticity: number;
  /** Damping multiplier, 0.25 to 2.5. Default 1. Higher settles sooner. */
  damping: number;
  /** How far the eyes travel, 0 to 1.5. Default 1. */
  gaze: number;
  /** Clock multiplier, 0.25 to 2. Default 1. */
  speed: number;
}

export interface M7Options extends Partial<M7Params> {
  /** Body width in CSS pixels. Default: fitted to the element by `fit`. */
  size?: number;
  /** Share of the element the body fills when `size` is not given. Default 0.8. */
  fit?: number;
  /** Mesh points, 64 to 128. Default 96. */
  points?: number;
  /** Press, drag and click. Default true. False leaves the eyes tracking only. */
  interactive?: boolean;
  /** Follow the pointer anywhere on the page, not only over the element. Default true. */
  trackWindow?: boolean;
  expression?: Expression;
  /** 'auto' follows prefers-reduced-motion. Default 'auto'. */
  reducedMotion?: "auto" | boolean;
  /** Seed for the gaze and blink schedule. Default: a new one per mount. */
  seed?: number;
  /** Start the loop on mount. Default true. */
  autoStart?: boolean;
  onExpression?(expression: Expression): void;
}

/** A snapshot for readouts and tests. The same object is reused every call. */
export interface M7State {
  expression: Expression;
  gaze: GazeState;
  lid: LidState;
  /** Smoothed gaze direction, -1 to 1. */
  gazeX: number;
  gazeY: number;
  /** Eye centres in element pixels. */
  leftEyeX: number;
  leftEyeY: number;
  rightEyeX: number;
  rightEyeY: number;
  blinkCount: number;
  /** Engine time of the last blink start, seconds. */
  lastBlinkAt: number;
  dragging: boolean;
  /** True when the outline is exactly its idle pose. */
  atRest: boolean;
  /** Largest mesh displacement, in pixels. */
  maxDisplacement: number;
  /** Body centre offset from its origin, in pixels. */
  centerX: number;
  centerY: number;
  /** Pixels per body unit: half the body width. */
  scale: number;
  originX: number;
  originY: number;
  running: boolean;
  reducedMotion: boolean;
  frames: number;
  /** Engine time, seconds. */
  time: number;
}

export interface M7Handle {
  destroy(): void;
  setParams(params: Partial<M7Params>): void;
  getParams(): M7Params;
  setExpression(expression: Expression): void;
  getExpression(): Expression;
  getState(): M7State;
  /** Stop the loop. `resume` starts it again. */
  pause(): void;
  resume(): void;
  /** Advance by dt seconds and draw, whether or not the loop runs. */
  step(dt: number): void;
  /** Tap the bot from code: a press and a hop, without changing expression. */
  poke(): void;
}

function mulberry32(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

const clamp = (v: number, lo: number, hi: number): number =>
  v < lo ? lo : v > hi ? hi : v;

/** How each expression breathes: depth and rate of the idle pose, and the tap response. */
const MOODS: Record<Expression, { depth: number; rate: number; kick: number }> =
  {
    curious: { depth: 1, rate: 1, kick: 0.9 },
    happy: { depth: 1.15, rate: 1.25, kick: 1.5 },
    surprised: { depth: 0.8, rate: 1.5, kick: 2.6 },
    sleepy: { depth: 1.7, rate: 0.55, kick: -0.7 },
  };

export function mountM7(svg: SVGSVGElement, options: M7Options = {}): M7Handle {
  const interactive = options.interactive !== false;
  const shape = createShape(options.points ?? MESH_POINTS);
  const n = shape.n;
  const physics = new Physics(shape);
  const seed = options.seed ?? (Math.random() * 0xffffffff) >>> 0;
  const eyes = new Eyes(mulberry32(seed));
  const renderer = new Renderer(svg, interactive);

  const params: M7Params = {
    elasticity: clamp(options.elasticity ?? 1, 0.25, 2.5),
    damping: clamp(options.damping ?? 1, 0.25, 2.5),
    gaze: clamp(options.gaze ?? 1, 0, 1.5),
    speed: clamp(options.speed ?? 1, 0.25, 2),
  };
  physics.elasticity = params.elasticity;
  physics.damping = params.damping;

  // Preallocated working memory: the frame loop allocates nothing but the
  // attribute strings SVG requires.
  const poseX = new Float32Array(n);
  const poseY = new Float32Array(n);
  const meshX = new Float32Array(n);
  const meshY = new Float32Array(n);
  const eyeInput: EyeInput = {
    hasPointer: false,
    px: 0,
    py: 0,
    pointerAge: Infinity,
    bodyX: 0,
    bodyY: 0,
    gain: params.gaze,
    still: false,
  };

  let originX = 0;
  let originY = 0;
  let scale = 1;
  let eyeScale = 1;
  let time = 0;
  let frames = 0;
  let raf = 0;
  let last = 0;
  let running = false;
  let paused = options.autoStart === false;
  let destroyed = false;
  let grabX = 0;
  let grabY = 0;

  const motionQuery =
    typeof matchMedia === "function"
      ? matchMedia("(prefers-reduced-motion: reduce)")
      : null;
  let reduced = false;
  const applyMotion = (): void => {
    const pref = options.reducedMotion ?? "auto";
    reduced = pref === "auto" ? !!motionQuery && motionQuery.matches : pref;
    physics.critical = reduced;
    svg.setAttribute("data-m7-motion", reduced ? "reduced" : "full");
  };

  const layout = (): void => {
    const w = svg.clientWidth || svg.getBoundingClientRect().width;
    const h = svg.clientHeight || svg.getBoundingClientRect().height;
    if (!w || !h) return;
    originX = w / 2;
    originY = h / 2;
    // The body is 2 units wide and 2 * aspect units tall.
    scale = options.size
      ? options.size / 2
      : Math.min(w / 2, h / (2 * aspect(shape))) * (options.fit ?? 0.8);
    // Below a 40px body the eyes grow, up to 1.3 times at the smallest size.
    eyeScale = 1 + clamp((20 - scale) / 20, 0, 0.6) * 0.5;
    renderer.resize(w, h);
    interaction.invalidate();
  };

  const setExpression = (e: Expression, notify: boolean): void => {
    eyes.setExpression(e);
    svg.setAttribute("data-m7-expression", e);
    if (notify && options.onExpression) options.onExpression(e);
  };

  const interaction = createInteraction(
    svg,
    {
      hit(x, y) {
        const lx = (x - originX) / scale - physics.cx;
        const ly = (y - originY) / scale - physics.cy;
        // At small sizes the body is a tighter target than a fingertip, so the
        // hit area never shrinks below a 22px radius.
        return (
          contains(meshX, meshY, n, lx, ly) ||
          Math.hypot(lx - FACE_X * 0.5, ly) < Math.max(0.45, 22 / scale)
        );
      },
      press(x, y) {
        grabX = (x - originX) / scale - physics.cx;
        grabY = (y - originY) / scale - physics.cy;
        physics.grab(grabX, grabY, poseX, poseY);
        physics.pressTarget = 1;
        physics.atRest = false;
      },
      drag(x, y, startX, startY) {
        physics.pressTarget = 0.25;
        physics.drag((x - startX) / scale, (y - startY) / scale);
        renderer.setGrabbing(true);
      },
      release(vx, vy) {
        physics.pressTarget = 0;
        physics.release(
          clamp((vx / scale) * 0.3, -7, 7),
          clamp((vy / scale) * 0.3, -7, 7),
        );
        renderer.setGrabbing(false);
      },
      tap() {
        physics.pressTarget = 0;
        const next =
          EXPRESSIONS[
            (EXPRESSIONS.indexOf(eyes.expression) + 1) % EXPRESSIONS.length
          ];
        setExpression(next, true);
        physics.kick(MOODS[next].kick);
      },
    },
    interactive,
    options.trackWindow !== false,
  );

  const tick = (dt: number): void => {
    advance(dt);
    draw();
  };

  const advance = (dt: number): void => {
    time += dt;
    const mood = MOODS[eyes.expression];
    idlePose(shape, time, reduced ? 0 : 1, mood.depth, mood.rate, poseX, poseY);
    physics.update(dt, poseX, poseY);
    const { ux, uy } = physics;
    for (let i = 0; i < n; i++) {
      meshX[i] = poseX[i] + ux[i];
      meshY[i] = poseY[i] + uy[i];
    }

    const p = interaction.pointer;
    eyeInput.hasPointer = p.present || p.down;
    eyeInput.pointerAge = (performance.now() - p.movedAt) / 1000;
    eyeInput.px = (p.x - originX) / scale;
    eyeInput.py = (p.y - originY) / scale;
    eyeInput.bodyX = physics.cx + physics.meanX * 0.9;
    eyeInput.bodyY = physics.cy + physics.meanY * 0.9;
    eyeInput.gain = params.gaze;
    eyeInput.still = reduced;
    eyes.update(dt, eyeInput);
  };

  const draw = (): void => {
    renderer.draw(
      meshX,
      meshY,
      n,
      physics.cx,
      physics.cy,
      originX,
      originY,
      scale,
      eyes,
      eyeScale,
    );
    frames++;
  };

  const frame = (now: number): void => {
    raf = requestAnimationFrame(frame);
    // The clock follows the wall clock, so a blink lasts its own fraction of
    // a second however many frames a slow device drops: a frame that took
    // longer than MAX_FRAME is simulated in MAX_FRAME pieces and drawn once.
    // Clamped at MAX_GAP: a stalled tab or a breakpoint must not arrive as
    // one giant catch-up.
    let dt = Math.min((now - last) / 1000, MAX_GAP) * params.speed;
    last = now;
    if (dt <= 0) return;
    while (dt > 0) {
      const piece = Math.min(dt, MAX_FRAME);
      advance(piece);
      dt -= piece;
    }
    draw();
  };
  const start = (): void => {
    if (running || paused || destroyed || document.hidden) return;
    running = true;
    last = performance.now();
    raf = requestAnimationFrame(frame);
  };
  const stop = (): void => {
    running = false;
    cancelAnimationFrame(raf);
  };

  const onVisibility = (): void => {
    if (document.hidden) stop();
    else start();
  };
  const onResize = (): void => layout();
  const onMotion = (): void => applyMotion();

  document.addEventListener("visibilitychange", onVisibility);
  window.addEventListener("resize", onResize);
  window.addEventListener("orientationchange", onResize);
  const observer =
    typeof ResizeObserver === "function" ? new ResizeObserver(onResize) : null;
  if (observer) observer.observe(svg);
  if (motionQuery) motionQuery.addEventListener("change", onMotion);

  const hadViewBox = svg.getAttribute("viewBox");
  svg.setAttribute("data-m7", "");
  if (!svg.style.overflow) svg.style.overflow = "visible";
  applyMotion();
  layout();
  setExpression(options.expression ?? "curious", false);
  tick(0);
  start();

  const state = {} as M7State;

  return {
    destroy() {
      if (destroyed) return;
      destroyed = true;
      stop();
      document.removeEventListener("visibilitychange", onVisibility);
      window.removeEventListener("resize", onResize);
      window.removeEventListener("orientationchange", onResize);
      if (observer) observer.disconnect();
      if (motionQuery) motionQuery.removeEventListener("change", onMotion);
      interaction.destroy();
      renderer.destroy();
      svg.removeAttribute("data-m7");
      svg.removeAttribute("data-m7-expression");
      svg.removeAttribute("data-m7-motion");
      if (hadViewBox === null) svg.removeAttribute("viewBox");
      else svg.setAttribute("viewBox", hadViewBox);
    },
    setParams(next) {
      if (next.elasticity !== undefined)
        params.elasticity = clamp(next.elasticity, 0.25, 2.5);
      if (next.damping !== undefined)
        params.damping = clamp(next.damping, 0.25, 2.5);
      if (next.gaze !== undefined) params.gaze = clamp(next.gaze, 0, 1.5);
      if (next.speed !== undefined) params.speed = clamp(next.speed, 0.25, 2);
      physics.elasticity = params.elasticity;
      physics.damping = params.damping;
    },
    getParams() {
      return { ...params };
    },
    setExpression(e) {
      if (EXPRESSIONS.indexOf(e) !== -1) setExpression(e, true);
    },
    getExpression() {
      return eyes.expression;
    },
    getState() {
      state.expression = eyes.expression;
      state.gaze = eyes.gaze;
      state.lid = eyes.lid;
      state.gazeX = eyes.gx;
      state.gazeY = eyes.gy;
      state.leftEyeX = originX + eyes.x[0] * scale;
      state.leftEyeY = originY + eyes.y[0] * scale;
      state.rightEyeX = originX + eyes.x[1] * scale;
      state.rightEyeY = originY + eyes.y[1] * scale;
      state.blinkCount = eyes.blinkCount;
      state.lastBlinkAt = eyes.lastBlinkAt;
      state.dragging = physics.dragging;
      state.atRest = physics.atRest;
      state.maxDisplacement = physics.maxDisplacement * scale;
      state.centerX = physics.cx * scale;
      state.centerY = physics.cy * scale;
      state.scale = scale;
      state.originX = originX;
      state.originY = originY;
      state.running = running;
      state.reducedMotion = reduced;
      state.frames = frames;
      state.time = time;
      return state;
    },
    pause() {
      paused = true;
      stop();
    },
    resume() {
      paused = false;
      start();
    },
    step(dt) {
      // Cut into 60 Hz pieces, each drawn: deterministic for tests and readouts
      // (the loop itself simulates in MAX_FRAME pieces and draws once a frame).
      let left = Math.max(0, dt);
      while (left > 0) {
        const piece = Math.min(left, 1 / 60);
        tick(piece);
        left -= piece;
      }
    },
    poke() {
      physics.kick(MOODS[eyes.expression].kick);
    },
  };
}
