/**
 * The static m7 mark: the engine's rest pose, frozen, for every place that
 * cannot run the live bot (the favicon, the documentation site's title,
 * docs/images/brand/). It is computed from the same shape and eye modules
 * the live bot draws from, so the two can never drift apart.
 *
 * Geometry only: the colors are the design tokens (brand-light,
 * brand-strong, brand-blue, brand-eyes), passed in by whoever renders it.
 */
import { Eyes } from "./eyes.ts";
import { createShape } from "./shape.ts";

/** Pixels per body unit: the body is 100 units wide in a 104-unit square. */
const SCALE = 50;
export const STATIC_VIEWBOX = "-52 -52 104 104";

const r2 = (v: number): number => Math.round(v * 100) / 100;

export interface StaticEye {
  /** The capsule's spine, eye-local. */
  d: string;
  /** Where the eye sits, its tilt and its perspective narrowing. */
  transform: string;
}

export interface StaticGeometry {
  viewBox: string;
  /** The rest outline: a closed quadratic B-spline through the mesh midpoints, as the renderer draws it. */
  body: string;
  eyes: [StaticEye, StaticEye];
  eyeWidth: number;
}

export interface StaticColors {
  light: string;
  strong: string;
  blue: string;
  eyes: string;
}

export function staticGeometry(): StaticGeometry {
  const shape = createShape();
  const { n, x, y } = shape;
  let px = x[n - 1] * SCALE;
  let py = y[n - 1] * SCALE;
  let qx = x[0] * SCALE;
  let qy = y[0] * SCALE;
  let body = `M${r2((px + qx) / 2)} ${r2((py + qy) / 2)}`;
  for (let i = 0; i < n; i++) {
    const j = i === n - 1 ? 0 : i + 1;
    px = qx;
    py = qy;
    qx = x[j] * SCALE;
    qy = y[j] * SCALE;
    body += `Q${r2(px)} ${r2(py)} ${r2((px + qx) / 2)} ${r2((py + qy) / 2)}`;
  }
  body += "Z";
  // A fresh eye engine holds the rest pose: centred gaze, open lids, the
  // default (curious) expression.
  const e = new Eyes(() => 0.5);
  const eye = (i: number): StaticEye => ({
    d: `M${r2(e.p0x[i] * SCALE)} ${r2(e.p0y[i] * SCALE)}Q0 ${r2(e.qy[i] * SCALE)} ${r2(e.p1x[i] * SCALE)} ${r2(e.p1y[i] * SCALE)}`,
    transform: `translate(${r2(e.x[i] * SCALE)} ${r2(e.y[i] * SCALE)}) rotate(${r2((e.rot[i] * 180) / Math.PI)}) scale(${r2(e.scaleX[i])} ${r2(e.scaleY[i])})`,
  });
  return {
    viewBox: STATIC_VIEWBOX,
    body,
    eyes: [eye(0), eye(1)],
    eyeWidth: r2(e.width * SCALE),
  };
}

/**
 * The mark as a standalone SVG document, with the given token values.
 * `motion` is a stylesheet element animating the classes m7-float (the body
 * and eyes) and m7-blink (each eye); animatedMark.ts supplies it, so the
 * console bundle, which only needs the still mark, carries no style element
 * in its script (the gateway hashes the page's first style element).
 */
export function staticMarkSVG(
  colors: StaticColors,
  options: { motion?: string; label?: string } = {},
): string {
  const g = staticGeometry();
  const animated = !!options.motion;
  // Escaped: the label lands in an attribute of the SVG markup.
  const label = (options.label ?? "m7").replace(
    /[&<>"']/g,
    (c) => `&#${c.charCodeAt(0)};`,
  );
  const eyes = g.eyes
    .map((e) => {
      const path = `<path transform="${e.transform}" d="${e.d}"/>`;
      return animated ? `<g class="m7-blink">${path}</g>` : path;
    })
    .join("");
  return (
    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="${g.viewBox}" role="img" aria-label="${label}">` +
    (options.motion ?? "") +
    '<defs><linearGradient id="m7-fill" x1="0.1" y1="0.05" x2="0.9" y2="0.95">' +
    `<stop offset="0" stop-color="${colors.light}"/>` +
    `<stop offset="0.42" stop-color="${colors.strong}"/>` +
    `<stop offset="1" stop-color="${colors.blue}"/>` +
    "</linearGradient></defs>" +
    (animated ? '<g class="m7-float">' : "<g>") +
    `<path fill="url(#m7-fill)" d="${g.body}"/>` +
    `<g fill="none" stroke="${colors.eyes}" stroke-width="${g.eyeWidth}" stroke-linecap="round">${eyes}</g>` +
    "</g></svg>\n"
  );
}
