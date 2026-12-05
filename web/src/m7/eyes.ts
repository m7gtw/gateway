/**
 * Eye Engine: gaze, blinks and expressions, as two state machines that never
 * read the mesh.
 *
 * Gaze: `wander` (spontaneous glances), `track` (follows the pointer),
 * `glance` (a short look away while tracking a pointer that has stopped) and
 * `still` (reduced motion). Micro-saccades run over all but `still`.
 * Lids: `open`, `closing`, `closed`, `opening`, on an irregular schedule with
 * the occasional double blink.
 *
 * The eyes sit on an anchor that follows the body through a spring of its
 * own, so they lag and settle independently of the outline.
 */

export type Expression = "curious" | "happy" | "surprised" | "sleepy";
export const EXPRESSIONS: ReadonlyArray<Expression> = [
  "curious",
  "happy",
  "surprised",
  "sleepy",
];

export type GazeState = "wander" | "track" | "glance" | "still";
export type LidState = "open" | "closing" | "closed" | "opening";

/** Where the face sits on the body, in body units. */
export const FACE_X = -0.25;
export const FACE_Y = 0.05;
/** Half the angle between the eyes on the imaginary head, in radians. */
const EYE_SEPARATION = 0.3;
const EYE_SPREAD = 0.86;
/** How far full gaze slides the eyes. */
const RANGE_X = 0.16;
const RANGE_Y = 0.22;
/** Head turn at full sideways gaze, in radians: what narrows the far eye. */
const TURN = 0.22;
/** Pointer distance (body units) that gives full gaze. */
const TRACK_REACH = 1.6;
/** Seconds the eyes keep tracking after the pointer last moved. */
const TRACK_HOLD = 2.4;
/** Seconds of a still pointer before the first glance away. */
const BORED_AFTER = 0.9;

interface Look {
  /** Half-length of the capsule's spine, left and right eye. */
  lenL: number;
  lenR: number;
  /** Capsule width. */
  width: number;
  /** 0 is a capsule, 1 is an arc. */
  arc: number;
  /** The arc: half-width, how far its ends sit below the eye centre, and how far its crown rises (negative sags). */
  half: number;
  foot: number;
  crown: number;
  /** Head tilt in radians. */
  tilt: number;
  /** Outer corners turned down, in radians. */
  droop: number;
  /** Vertical offset of both eyes. */
  dy: number;
  /** Seconds between spontaneous glances. */
  glanceMin: number;
  glanceMax: number;
  /** How wide spontaneous glances go, 0 to 1. */
  range: number;
  /** Vertical bias of spontaneous glances. */
  biasY: number;
  /** Blink duration multiplier. */
  blinkSlow: number;
}

const LOOKS: Record<Expression, Look> = {
  curious: {
    lenL: 0.092,
    lenR: 0.118,
    width: 0.128,
    arc: 0,
    half: 0.08,
    foot: 0,
    crown: 0,
    tilt: 0.07,
    droop: 0,
    dy: 0,
    glanceMin: 0.7,
    glanceMax: 2.1,
    range: 0.95,
    biasY: -0.08,
    blinkSlow: 1,
  },
  happy: {
    lenL: 0.1,
    lenR: 0.1,
    width: 0.1,
    arc: 1,
    half: 0.082,
    foot: 0.036,
    crown: 0.118,
    tilt: 0,
    droop: 0,
    dy: -0.01,
    glanceMin: 1.0,
    glanceMax: 2.6,
    range: 0.7,
    biasY: -0.1,
    blinkSlow: 1,
  },
  surprised: {
    lenL: 0.15,
    lenR: 0.15,
    width: 0.158,
    arc: 0,
    half: 0.08,
    foot: 0,
    crown: 0,
    tilt: 0,
    droop: 0,
    dy: -0.045,
    glanceMin: 0.5,
    glanceMax: 1.3,
    range: 0.55,
    biasY: -0.05,
    blinkSlow: 0.85,
  },
  sleepy: {
    lenL: 0.03,
    lenR: 0.03,
    width: 0.085,
    arc: 1,
    half: 0.085,
    foot: -0.012,
    crown: -0.05,
    tilt: 0,
    droop: 0.16,
    dy: 0.07,
    glanceMin: 1.8,
    glanceMax: 4.2,
    range: 0.5,
    biasY: 0.3,
    blinkSlow: 2.3,
  },
};

export interface EyeInput {
  /** A pointer exists and has moved recently enough to matter. */
  hasPointer: boolean;
  /** Pointer position in body units, relative to the body's origin. */
  px: number;
  py: number;
  /** Seconds since the pointer last moved. */
  pointerAge: number;
  /** Where the body is: centre plus mean mesh displacement, body units. */
  bodyX: number;
  bodyY: number;
  /** Gaze intensity, 0 to 1.5. */
  gain: number;
  /** Reduced motion: no gaze, no saccades, blinks only. */
  still: boolean;
}

export class Eyes {
  /** Per-eye output, index 0 is the left eye. Body units and radians. */
  readonly x = new Float32Array(2);
  readonly y = new Float32Array(2);
  readonly rot = new Float32Array(2);
  /** Perspective: the far eye narrows when the head turns. */
  readonly scaleX = new Float32Array(2);
  /** Lid: 1 open, near 0 closed. */
  readonly scaleY = new Float32Array(2);
  /** Stroke path of each eye, eye-local body units: P0, control, P1. */
  readonly p0x = new Float32Array(2);
  readonly p0y = new Float32Array(2);
  readonly qy = new Float32Array(2);
  readonly p1x = new Float32Array(2);
  readonly p1y = new Float32Array(2);
  width = LOOKS.curious.width;

  expression: Expression = "curious";
  gaze: GazeState = "wander";
  lid: LidState = "open";
  /** Smoothed gaze, -1 to 1 on each axis, before the gain. */
  gx = 0;
  gy = 0;
  blinkCount = 0;
  /** Engine time of the last blink start, seconds. */
  lastBlinkAt = -1;

  private gvx = 0;
  private gvy = 0;
  private targetX = 0;
  private targetY = 0;
  private glanceX = 0;
  private glanceY = 0;
  private jitterX = 0;
  private jitterY = 0;
  private jitterToX = 0;
  private jitterToY = 0;
  private nextGlance = 0.6;
  private nextSaccade = 0.3;
  private glanceEnd = 0;
  private nextBlink = 1.2;
  private lidT = 0;
  private lidClose = 0.07;
  private lidHold = 0.04;
  private lidOpen = 0.13;
  private open = 1;
  private doublePending = false;
  private holdBlinksUntil = 0;
  private ax = 0;
  private ay = 0;
  private avx = 0;
  private avy = 0;
  private time = 0;
  // Smoothed look parameters.
  private lenL = LOOKS.curious.lenL;
  private lenR = LOOKS.curious.lenR;
  private arc = 0;
  private half = LOOKS.curious.half;
  private foot = 0;
  private crown = 0;
  private tilt = LOOKS.curious.tilt;
  private droop = 0;
  private dy = 0;

  private readonly random: () => number;

  constructor(random: () => number) {
    this.random = random;
    this.nextBlink = 0.9 + random() * 1.6;
    this.write(1);
  }

  private rand(a: number, b: number): number {
    return a + this.random() * (b - a);
  }

  setExpression(e: Expression): void {
    if (e === this.expression) return;
    this.expression = e;
    // A new face earns a fresh glance, and wide eyes hold open for a moment.
    this.nextGlance = this.time + 0.25;
    if (e === "surprised") this.holdBlinksUntil = this.time + 1.1;
  }

  /** Start a blink now, unless one is running. */
  blink(): void {
    if (this.lid !== "open") return;
    const slow = LOOKS[this.expression].blinkSlow;
    this.lid = "closing";
    this.lidT = 0;
    this.lidClose = this.rand(0.055, 0.085) * slow;
    this.lidHold = this.rand(0.02, 0.06) * slow;
    this.lidOpen = this.rand(0.1, 0.16) * slow;
    this.blinkCount++;
    this.lastBlinkAt = this.time;
  }

  update(dt: number, input: EyeInput): void {
    this.time += dt;
    const now = this.time;
    const look = LOOKS[this.expression];

    // ---- gaze state machine ----
    const wasTracking = this.gaze === "track" || this.gaze === "glance";
    if (input.still) {
      this.gaze = "still";
    } else if (input.hasPointer && input.pointerAge < TRACK_HOLD) {
      if (!wasTracking) {
        this.gaze = "track";
      } else if (this.gaze === "glance") {
        // A moving pointer wins the eyes back at once.
        if (now >= this.glanceEnd || input.pointerAge < 0.12) {
          this.gaze = "track";
          this.nextGlance = now + this.rand(0.7, 1.5);
        }
      } else if (input.pointerAge > BORED_AFTER && now >= this.nextGlance) {
        this.gaze = "glance";
        this.glanceX = this.rand(-0.8, 0.8);
        this.glanceY = this.rand(-0.6, 0.6);
        this.glanceEnd = now + this.rand(0.28, 0.5);
      }
    } else {
      if (this.gaze !== "wander") {
        this.gaze = "wander";
        this.nextGlance = now + this.rand(0.15, 0.5);
      }
      if (now >= this.nextGlance) {
        const previousX = this.glanceX;
        if (this.random() < 0.22) {
          this.glanceX = 0;
          this.glanceY = 0;
        } else {
          this.glanceX = this.rand(-1, 1) * look.range;
          this.glanceY = Math.max(
            -1,
            Math.min(1, this.rand(-0.85, 0.85) * look.range + look.biasY),
          );
        }
        this.nextGlance = now + this.rand(look.glanceMin, look.glanceMax);
        // People often blink on a large gaze shift.
        if (Math.abs(this.glanceX - previousX) > 0.9 && this.random() < 0.35)
          this.blink();
      }
    }

    if (this.gaze === "still") {
      this.targetX = 0;
      this.targetY = 0;
      this.jitterToX = this.jitterToY = 0;
    } else {
      if (this.gaze === "track") {
        const dx = input.px - (this.ax + FACE_X);
        const dy = input.py - (this.ay + FACE_Y);
        this.targetX = Math.max(-1, Math.min(1, dx / TRACK_REACH));
        this.targetY = Math.max(-1, Math.min(1, dy / TRACK_REACH));
      } else {
        this.targetX = this.glanceX;
        this.targetY = this.glanceY;
      }
      if (now >= this.nextSaccade) {
        this.jitterToX = this.rand(-0.07, 0.07);
        this.jitterToY = this.rand(-0.06, 0.06);
        this.nextSaccade = now + this.rand(0.22, 0.95);
      }
    }
    const js = Math.min(1, dt * 26);
    this.jitterX += (this.jitterToX - this.jitterX) * js;
    this.jitterY += (this.jitterToY - this.jitterY) * js;

    // Critically damped spring, integrated implicitly: quick, never bouncy.
    const f =
      (this.gaze === "wander" ? 11 : 15) *
      (this.expression === "sleepy" ? 0.55 : 1);
    this.gvx = springV(this.gx, this.gvx, this.targetX + this.jitterX, f, dt);
    this.gx = springX;
    this.gvy = springV(this.gy, this.gvy, this.targetY + this.jitterY, f, dt);
    this.gy = springX;

    // ---- lid state machine ----
    if (this.lid === "open") {
      this.open = 1;
      if (now >= this.nextBlink && now >= this.holdBlinksUntil) this.blink();
    } else {
      this.lidT += dt;
      if (this.lid === "closing") {
        const p = Math.min(1, this.lidT / this.lidClose);
        this.open = 1 - 0.94 * Math.sin((p * Math.PI) / 2);
        if (p >= 1) {
          this.lid = "closed";
          this.lidT = 0;
        }
      } else if (this.lid === "closed") {
        this.open = 0.06;
        if (this.lidT >= this.lidHold) {
          this.lid = "opening";
          this.lidT = 0;
        }
      } else {
        const p = Math.min(1, this.lidT / this.lidOpen);
        this.open = 0.06 + 0.94 * Math.pow(Math.sin((p * Math.PI) / 2), 0.82);
        if (p >= 1) {
          this.lid = "open";
          this.open = 1;
          if (this.doublePending) {
            this.doublePending = false;
            this.nextBlink = now + this.rand(1.8, 5.2);
          } else if (this.random() < 0.22) {
            // A double blink: the second follows within a quarter second.
            this.doublePending = true;
            this.nextBlink = now + this.rand(0.09, 0.24);
          } else {
            // Exponential tail on top of a floor: no two gaps alike.
            this.nextBlink =
              now +
              1.3 +
              Math.min(6, -Math.log(1 - this.random() * 0.98) * 1.7);
          }
        }
      }
    }

    // ---- look parameters ease toward the expression ----
    const ls = Math.min(1, dt * 15);
    this.lenL += (look.lenL - this.lenL) * ls;
    this.lenR += (look.lenR - this.lenR) * ls;
    this.width += (look.width - this.width) * ls;
    this.arc += (look.arc - this.arc) * ls;
    this.half += (look.half - this.half) * ls;
    this.foot += (look.foot - this.foot) * ls;
    this.crown += (look.crown - this.crown) * ls;
    this.tilt += (look.tilt - this.tilt) * ls;
    this.droop += (look.droop - this.droop) * ls;
    this.dy += (look.dy - this.dy) * ls;

    // ---- anchor follows the body, with its own lag ----
    if (input.still) {
      this.ax = input.bodyX;
      this.ay = input.bodyY;
      this.avx = this.avy = 0;
    } else {
      this.avx = springV(this.ax, this.avx, input.bodyX, 22, dt);
      this.ax = springX;
      this.avy = springV(this.ay, this.avy, input.bodyY, 22, dt);
      this.ay = springX;
    }

    this.write(input.gain);
  }

  private write(gain: number): void {
    const gx = Math.max(-1.3, Math.min(1.3, this.gx * gain));
    const gy = Math.max(-1.3, Math.min(1.3, this.gy * gain));
    const turn = gx * TURN;
    const arc = this.arc;
    for (let i = 0; i < 2; i++) {
      const side = i === 0 ? -1 : 1;
      const lon = side * EYE_SEPARATION + turn;
      this.x[i] = this.ax + FACE_X + Math.sin(lon) * EYE_SPREAD + gx * RANGE_X;
      this.y[i] =
        this.ay + FACE_Y + this.dy + gy * RANGE_Y + side * gx * gy * 0.02;
      this.scaleX[i] = Math.max(0.55, Math.min(1.04, Math.cos(lon * 1.9)));
      this.scaleY[i] = this.open;
      this.rot[i] =
        side * (0.055 + this.droop) + gx * 0.16 - gy * 0.07 + this.tilt;
      const len = i === 0 ? this.lenL : this.lenR;
      // Capsule spine (0,-len)..(0,len) morphing into the arc (-a,b)..(a,b).
      this.p0x[i] = -this.half * arc;
      this.p0y[i] = -len * (1 - arc) + this.foot * arc;
      this.p1x[i] = this.half * arc;
      this.p1y[i] = len * (1 - arc) + this.foot * arc;
      this.qy[i] = -this.crown * arc;
    }
  }
}

/** Result slot for springV, so the pair comes back without an allocation. */
let springX = 0;

/**
 * One implicit step of a critically damped spring of angular frequency f.
 * Returns the new velocity and leaves the new position in `springX`.
 */
function springV(
  x: number,
  v: number,
  target: number,
  f: number,
  dt: number,
): number {
  const fd = f * dt;
  const det = 1 / (1 + 2 * fd + fd * fd);
  springX = ((1 + 2 * fd) * x + dt * v + fd * fd * target) * det;
  return (v + f * f * dt * (target - x)) * det;
}
