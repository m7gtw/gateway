/**
 * Physics Engine: a damped mass-spring mesh.
 *
 * Every outline point carries a displacement from its idle pose and a
 * velocity. Three forces act on it: a spring to its target (zero at rest, the
 * pull of the pointer while grabbed), springs to its two neighbours (what
 * keeps the curve smooth and lets a pull travel along the outline), and a
 * pressure along the normal that pushes the outline back to its rest area, so
 * a stretched body thins instead of growing. The body centre is a fourth
 * spring of its own, slower than the mesh, which is why the bulk lags behind a
 * pulled lobe.
 *
 * The engine knows nothing about SVG or pixels. Units are body units, time is
 * seconds, and nothing is allocated after construction.
 */
import { type Shape, signedArea } from "./shape.ts";

/** Fixed integration step. Frames are cut into steps of this size. */
const STEP = 1 / 120;
const MAX_STEPS = 6;

/** Spring to target, per unit mass (1/s²). Scaled by `elasticity`. */
export const STIFFNESS = 190;
/** Damping ratio of the mesh springs. Scaled by `damping`. Below 1 overshoots. */
export const DAMPING_RATIO = 0.3;
/** Neighbour coupling, as a multiple of the stiffness. */
const COUPLING = 7;
/** Pressure that restores the rest area, as a multiple of the stiffness. */
const PRESSURE = 1.5;
/** How much harder a grabbed point holds on to the pointer. */
const GRIP = 5;
const GRIP_DAMPING = 3;
/** Centre spring, as a multiple of the stiffness, and its damping ratio. */
const CENTER = 0.34;
const CENTER_DAMPING_RATIO = 0.46;
/** Pull distance (body units) past which the body leaves its origin. */
export const DETACH_DISTANCE = 0.9;
/** Share of the pull beyond that distance that the centre follows. */
const FOLLOW = 0.86;
/** Press squash: how far the top drops and the sides spread at full press. */
const PRESS_DROP = 0.085;
const PRESS_SPREAD = 0.05;
/** Below this displacement and speed the body snaps to exact rest. */
const REST_EPSILON = 0.0012;

export class Physics {
  readonly n: number;
  /** Displacement and velocity of each mesh point. */
  readonly ux: Float32Array;
  readonly uy: Float32Array;
  readonly vx: Float32Array;
  readonly vy: Float32Array;
  /** Grab weight of each point: 1 follows the pointer, 0 is free. */
  private readonly w: Float32Array;
  private readonly sx: Float32Array;
  private readonly sy: Float32Array;

  /** Body centre, relative to its origin. */
  cx = 0;
  cy = 0;
  cvx = 0;
  cvy = 0;

  press = 0;
  private pressV = 0;
  pressTarget = 0;

  dragging = false;
  private dragX = 0;
  private dragY = 0;

  /** Multipliers set from outside. */
  elasticity = 1;
  damping = 1;
  /** Reduced motion: critically damped, so the body settles without a wobble. */
  critical = false;

  /** True when every displacement and velocity is exactly zero. */
  atRest = true;
  /** Largest displacement of any point, after the last update. */
  maxDisplacement = 0;
  /** Mean displacement of the mesh, which the eyes ride on. */
  meanX = 0;
  meanY = 0;

  private acc = 0;

  private readonly shape: Shape;

  constructor(shape: Shape) {
    this.shape = shape;
    const n = shape.n;
    this.n = n;
    this.ux = new Float32Array(n);
    this.uy = new Float32Array(n);
    this.vx = new Float32Array(n);
    this.vy = new Float32Array(n);
    this.w = new Float32Array(n);
    this.sx = new Float32Array(n);
    this.sy = new Float32Array(n);
  }

  /**
   * Take hold of the body at (gx, gy), given in body units relative to the
   * current centre. Points near the grab get a weight near 1. A grab deep
   * inside the body widens the falloff, so it moves the whole lump; a grab at
   * the edge pulls out a single lobe.
   */
  grab(gx: number, gy: number, poseX: Float32Array, poseY: Float32Array): void {
    const { n, w, ux, uy } = this;
    let nearest = Infinity;
    for (let i = 0; i < n; i++) {
      const d = Math.hypot(poseX[i] + ux[i] - gx, poseY[i] + uy[i] - gy);
      w[i] = d;
      if (d < nearest) nearest = d;
    }
    const sigma = 0.34 + nearest * 0.5;
    const inv = 1 / (2 * sigma * sigma);
    for (let i = 0; i < n; i++) {
      const d = w[i] - nearest;
      w[i] = Math.exp(-d * d * inv);
    }
    this.dragX = 0;
    this.dragY = 0;
  }

  /** Pointer offset from where the grab began, in body units. */
  drag(dx: number, dy: number): void {
    this.dragging = true;
    this.atRest = false;
    this.dragX = dx;
    this.dragY = dy;
  }

  /** Let go, handing the pointer's velocity (body units per second) to the centre. */
  release(fvx: number, fvy: number): void {
    if (!this.dragging) return;
    this.dragging = false;
    this.cvx += fvx;
    this.cvy += fvy;
  }

  /** A radial kick: positive pops the outline outward. */
  kick(amount: number): void {
    const { n, vx, vy } = this;
    const { x, y } = this.shape;
    for (let i = 0; i < n; i++) {
      const len = Math.hypot(x[i], y[i]) || 1;
      vx[i] += (x[i] / len) * amount;
      vy[i] += (y[i] / len) * amount;
    }
    this.atRest = false;
  }

  /** Drop every displacement and velocity. */
  reset(): void {
    this.ux.fill(0);
    this.uy.fill(0);
    this.vx.fill(0);
    this.vy.fill(0);
    this.cx = this.cy = this.cvx = this.cvy = 0;
    this.press = this.pressV = this.pressTarget = 0;
    this.dragging = false;
    this.atRest = true;
    this.maxDisplacement = this.meanX = this.meanY = 0;
    this.acc = 0;
  }

  /** Advance by dt seconds around the given idle pose. */
  update(dt: number, poseX: Float32Array, poseY: Float32Array): void {
    if (this.pressTarget !== 0 || this.dragging) this.atRest = false;
    if (this.atRest) return;
    this.acc += dt;
    let steps = 0;
    while (this.acc >= STEP && steps < MAX_STEPS) {
      this.step(STEP, poseX, poseY);
      this.acc -= STEP;
      steps++;
    }
    if (steps === MAX_STEPS) this.acc = 0;
  }

  private step(h: number, poseX: Float32Array, poseY: Float32Array): void {
    const { n, ux, uy, vx, vy, w, sx, sy, shape } = this;
    const k = STIFFNESS * this.elasticity;
    const zeta = this.critical ? 1 : DAMPING_RATIO * this.damping;
    const c = 2 * zeta * Math.sqrt(k);
    const kn = k * COUPLING;

    // Centre: past the detach distance it follows the pull, and lags.
    let ctx = 0;
    let cty = 0;
    if (this.dragging) {
      const dist = Math.hypot(this.dragX, this.dragY);
      if (dist > DETACH_DISTANCE) {
        const f = ((dist - DETACH_DISTANCE) * FOLLOW) / dist;
        ctx = this.dragX * f;
        cty = this.dragY * f;
      }
    }
    const kc = k * CENTER;
    const cc =
      2 *
      (this.critical ? 1 : CENTER_DAMPING_RATIO * this.damping) *
      Math.sqrt(kc);
    this.cvx = (this.cvx + kc * (ctx - this.cx) * h) / (1 + cc * h);
    this.cvy = (this.cvy + kc * (cty - this.cy) * h) / (1 + cc * h);
    this.cx += this.cvx * h;
    this.cy += this.cvy * h;

    // Press: one scalar spring that drives a squash field over the mesh.
    const kp = k * 2.4;
    const cp = 2 * (this.critical ? 1 : 0.42) * Math.sqrt(kp);
    this.pressV =
      (this.pressV + kp * (this.pressTarget - this.press) * h) / (1 + cp * h);
    this.press += this.pressV * h;

    // What the grabbed points reach for: the pointer, wherever the centre is.
    const pullX = this.dragging ? this.dragX - this.cx : 0;
    const pullY = this.dragging ? this.dragY - this.cy : 0;

    // Current outline, for the area and the normals.
    for (let i = 0; i < n; i++) {
      sx[i] = poseX[i] + ux[i];
      sy[i] = poseY[i] + uy[i];
    }
    const restArea = Math.abs(signedArea(poseX, poseY, n));
    const area = Math.abs(signedArea(sx, sy, n)) || restArea;
    let pressure = PRESSURE * k * (restArea / area - 1);
    if (pressure > 2 * k) pressure = 2 * k;
    else if (pressure < -2 * k) pressure = -2 * k;
    pressure *= shape.orient;

    const baseY = shape.baseY;
    const press = this.press;
    for (let i = 0; i < n; i++) {
      const im = i === 0 ? n - 1 : i - 1;
      const ip = i === n - 1 ? 0 : i + 1;
      const wi = this.dragging ? w[i] : 0;
      const tx = wi * pullX + shape.x[i] * PRESS_SPREAD * press;
      const ty = wi * pullY + (baseY - shape.y[i]) * PRESS_DROP * press;
      const tanX = sx[ip] - sx[im];
      const tanY = sy[ip] - sy[im];
      const len = Math.hypot(tanX, tanY) || 1;
      const ke = k * (1 + GRIP * wi);
      const ce = c * (1 + GRIP_DAMPING * wi);
      const ax =
        ke * (tx - ux[i]) +
        kn * (ux[im] + ux[ip] - 2 * ux[i]) +
        (pressure * tanY) / len;
      const ay =
        ke * (ty - uy[i]) +
        kn * (uy[im] + uy[ip] - 2 * uy[i]) -
        (pressure * tanX) / len;
      // Damping is integrated implicitly, so no slider setting can blow it up.
      vx[i] = (vx[i] + ax * h) / (1 + ce * h);
      vy[i] = (vy[i] + ay * h) / (1 + ce * h);
    }
    let maxU = 0;
    let maxV = 0;
    let mx = 0;
    let my = 0;
    for (let i = 0; i < n; i++) {
      ux[i] += vx[i] * h;
      uy[i] += vy[i] * h;
      const u = Math.abs(ux[i]) + Math.abs(uy[i]);
      const v = Math.abs(vx[i]) + Math.abs(vy[i]);
      if (u > maxU) maxU = u;
      if (v > maxV) maxV = v;
      mx += ux[i];
      my += uy[i];
    }
    this.maxDisplacement = maxU;
    this.meanX = mx / n;
    this.meanY = my / n;

    // Settled: snap to zero, so the outline is the rest outline exactly and
    // the loop can stop doing mesh work until the next touch.
    const e = REST_EPSILON;
    if (
      !this.dragging &&
      this.pressTarget === 0 &&
      maxU < e &&
      maxV < e * 8 &&
      Math.abs(this.cx) + Math.abs(this.cy) < e &&
      Math.abs(this.cvx) + Math.abs(this.cvy) < e * 8 &&
      Math.abs(this.press) < e &&
      Math.abs(this.pressV) < e * 8
    ) {
      const acc = this.acc;
      this.reset();
      this.acc = acc;
    }
  }
}
