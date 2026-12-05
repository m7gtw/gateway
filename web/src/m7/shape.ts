/**
 * Shape Engine: the vector geometry of m7.
 *
 * The silhouette is one closed outline that reads "m7" as a ligature: the two
 * humps of a lowercase m on the left, and where the third hump would be, the
 * flat bar of a 7 that overhangs to the right and falls back to the base along
 * the 7's slanted stem. No legs, no notches in the base: one soft lump.
 *
 * The outline is authored as a coarse control polygon, smoothed by corner
 * cutting and resampled by arc length into MESH_POINTS mesh points. Everything
 * here is in body units: the bounding box is centred on the origin and its
 * longer side spans -1..1, y grows downward as in SVG.
 */

export const MESH_POINTS = 96;

/** Control polygon, clockwise on screen, starting at the base on the left. */
const CONTROL: ReadonlyArray<readonly [number, number]> = [
  [-0.6, 0.86],
  [-1.0, 0.8],
  [-1.16, 0.44],
  [-1.16, -0.06], // the m's first stem
  [-1.1, -0.48],
  [-0.92, -0.74], // hump one
  [-0.62, -0.76],
  [-0.49, -0.5], // valley
  [-0.36, -0.76], // hump two
  [-0.06, -0.78],
  [0.08, -0.5], // valley into the 7
  [0.2, -0.92],
  [0.42, -1.0], // the 7's bar
  [0.9, -1.02],
  [1.36, -1.02],
  [1.46, -0.94], // the 7's corner, blunt
  [1.46, -0.74],
  [1.2, -0.4], // the 7's slanted stem
  [1.0, 0.0],
  [0.86, 0.4],
  [0.74, 0.72],
  [0.5, 0.86],
  [0.0, 0.88],
];

export interface Shape {
  readonly n: number;
  /** Rest outline, body units. */
  readonly x: Float32Array;
  readonly y: Float32Array;
  /** Signed-positive area of the rest outline. */
  readonly area: number;
  readonly topY: number;
  readonly baseY: number;
  /** +1 or -1: turns a rotated tangent into an outward normal. */
  readonly orient: number;
}

function chaikin(px: number[], py: number[]): void {
  const n = px.length;
  const qx: number[] = [];
  const qy: number[] = [];
  for (let i = 0; i < n; i++) {
    const j = (i + 1) % n;
    qx.push(px[i] * 0.75 + px[j] * 0.25, px[i] * 0.25 + px[j] * 0.75);
    qy.push(py[i] * 0.75 + py[j] * 0.25, py[i] * 0.25 + py[j] * 0.75);
  }
  px.length = 0;
  py.length = 0;
  for (let i = 0; i < qx.length; i++) {
    px.push(qx[i]);
    py.push(qy[i]);
  }
}

/** Shoelace area of a closed polygon. Sign follows the winding. */
export function signedArea(
  x: Float32Array,
  y: Float32Array,
  n: number,
): number {
  let a = 0;
  let j = n - 1;
  for (let i = 0; i < n; i++) {
    a += x[j] * y[i] - x[i] * y[j];
    j = i;
  }
  return a * 0.5;
}

export function createShape(n: number = MESH_POINTS): Shape {
  if (n < 64 || n > 128) throw new Error("m7: the mesh takes 64 to 128 points");
  const px = CONTROL.map((p) => p[0]);
  const py = CONTROL.map((p) => p[1]);
  for (let k = 0; k < 4; k++) chaikin(px, py);

  // Resample by arc length so the springs between neighbours are all the same
  // length at rest.
  const m = px.length;
  const cum: number[] = [0];
  for (let i = 0; i < m; i++) {
    const j = (i + 1) % m;
    cum.push(cum[i] + Math.hypot(px[j] - px[i], py[j] - py[i]));
  }
  const total = cum[m];
  const x = new Float32Array(n);
  const y = new Float32Array(n);
  let seg = 0;
  for (let i = 0; i < n; i++) {
    const s = (i / n) * total;
    while (cum[seg + 1] < s) seg++;
    const t = (s - cum[seg]) / (cum[seg + 1] - cum[seg] || 1);
    const j = (seg + 1) % m;
    x[i] = px[seg] + (px[j] - px[seg]) * t;
    y[i] = py[seg] + (py[j] - py[seg]) * t;
  }

  // Centre the bounding box and scale its longer side to -1..1.
  let minX = Infinity;
  let maxX = -Infinity;
  let minY = Infinity;
  let maxY = -Infinity;
  for (let i = 0; i < n; i++) {
    if (x[i] < minX) minX = x[i];
    if (x[i] > maxX) maxX = x[i];
    if (y[i] < minY) minY = y[i];
    if (y[i] > maxY) maxY = y[i];
  }
  const cx = (minX + maxX) / 2;
  const cy = (minY + maxY) / 2;
  const scale = 2 / Math.max(maxX - minX, maxY - minY);
  for (let i = 0; i < n; i++) {
    x[i] = (x[i] - cx) * scale;
    y[i] = (y[i] - cy) * scale;
  }
  const signed = signedArea(x, y, n);
  return {
    n,
    x,
    y,
    area: Math.abs(signed),
    topY: (minY - cy) * scale,
    baseY: (maxY - cy) * scale,
    orient: signed > 0 ? 1 : -1,
  };
}

/** Height of the bounding box over its width; the width is always 2. */
export function aspect(shape: Shape): number {
  return (shape.baseY - shape.topY) / 2;
}

/**
 * The idle pose: breathing and a gentle sway, written into outX/outY.
 *
 * Breathing lifts the top while the sides draw in by about the same fraction,
 * so the area barely changes. The sway is a shear that grows with height: the
 * base stays planted. `amount` 0 returns the rest outline exactly.
 */
export function idlePose(
  shape: Shape,
  t: number,
  amount: number,
  depth: number,
  rate: number,
  outX: Float32Array,
  outY: Float32Array,
): void {
  const { n, x, y, baseY, topY } = shape;
  if (amount === 0) {
    outX.set(x);
    outY.set(y);
    return;
  }
  const breath = Math.sin(t * 1.9 * rate) * 0.024 * depth * amount;
  const sway = Math.sin(t * 0.83 * rate + 0.6) * 0.045 * amount;
  const ripple = 0.006 * amount;
  const height = baseY - topY;
  const k = (Math.PI * 2 * 3) / n;
  for (let i = 0; i < n; i++) {
    const h = (baseY - y[i]) / height; // 0 at the base, 1 at the top
    const w = Math.sin(i * k + t * 1.3 * rate) * ripple;
    outX[i] = x[i] * (1 - breath * 0.8 + w) + sway * h * h;
    outY[i] = baseY + (y[i] - baseY) * (1 + breath + w);
  }
}

/** Even-odd point-in-polygon test. */
export function contains(
  x: Float32Array,
  y: Float32Array,
  n: number,
  px: number,
  py: number,
): boolean {
  let inside = false;
  let j = n - 1;
  for (let i = 0; i < n; i++) {
    if (
      y[i] > py !== y[j] > py &&
      px < ((x[j] - x[i]) * (py - y[i])) / (y[j] - y[i]) + x[i]
    ) {
      inside = !inside;
    }
    j = i;
  }
  return inside;
}
