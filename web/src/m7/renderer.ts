/**
 * Renderer: the only module that touches the DOM.
 *
 * It builds the SVG nodes once (a gradient, the body path, a sheen over it,
 * two eye paths) and from then on only rewrites attributes: the body's `d`
 * every frame the mesh moved, and each eye's transform. It reads the mesh and
 * the eye outputs and holds no simulation state of its own.
 */
import type { Eyes } from "./eyes.ts";

const NS = "http://www.w3.org/2000/svg";
let instances = 0;

function node<K extends keyof SVGElementTagNameMap>(
  name: K,
  attrs: Record<string, string>,
): SVGElementTagNameMap[K] {
  const el = document.createElementNS(NS, name);
  for (const key in attrs) el.setAttribute(key, attrs[key]);
  return el;
}

/** Two decimals: a hundredth of a pixel is finer than any screen. */
function r2(v: number): number {
  return Math.round(v * 100) / 100;
}

export class Renderer {
  private readonly root: SVGGElement;
  private readonly body: SVGPathElement;
  private readonly sheen: SVGPathElement;
  private readonly eyes: [SVGPathElement, SVGPathElement];
  private lastD = "";
  private readonly lastEyeT: [string, string] = ["", ""];
  private readonly lastEyeD: [string, string] = ["", ""];
  private lastStroke = -1;
  private lastW = -1;
  private lastH = -1;

  private readonly svg: SVGSVGElement;

  constructor(svg: SVGSVGElement, interactive: boolean) {
    this.svg = svg;
    const id = `m7-${++instances}`;
    const root = node("g", { "data-m7": "" });
    const defs = node("defs", {});

    // The brand gradient. Each stop reads a design token
    // (design-tokens/tokens.json), so the console carries no color of its own.
    const fill = node("linearGradient", {
      id: `${id}-fill`,
      x1: "0.1",
      y1: "0.05",
      x2: "0.9",
      y2: "0.95",
    });
    const stops: Array<[string, string]> = [
      ["0", "var(--color-brand-light)"],
      ["0.42", "var(--color-brand-strong)"],
      ["1", "var(--color-brand-blue)"],
    ];
    for (const [offset, color] of stops) {
      const stop = node("stop", { offset });
      stop.style.setProperty("stop-color", color);
      fill.appendChild(stop);
    }
    const sheen = node("linearGradient", {
      id: `${id}-sheen`,
      x1: "0.2",
      y1: "0",
      x2: "0.55",
      y2: "0.6",
    });
    const sheenStops: Array<[string, string]> = [
      ["0", "0.34"],
      ["0.5", "0.05"],
      ["1", "0"],
    ];
    for (const [offset, opacity] of sheenStops) {
      const stop = node("stop", { offset, "stop-opacity": opacity });
      stop.style.setProperty("stop-color", "var(--color-brand-sheen)");
      sheen.appendChild(stop);
    }
    defs.appendChild(fill);
    defs.appendChild(sheen);

    this.body = node("path", { fill: `url(#${id}-fill)`, "data-m7-body": "" });
    this.sheen = node("path", {
      fill: `url(#${id}-sheen)`,
      "pointer-events": "none",
    });
    if (interactive) {
      this.body.style.touchAction = "none";
      this.body.style.cursor = "grab";
    }
    const eye = (side: string): SVGPathElement => {
      const p = node("path", {
        fill: "none",
        "stroke-linecap": "round",
        "pointer-events": "none",
        "data-m7-eye": side,
      });
      p.style.setProperty("stroke", "var(--color-brand-eyes)");
      return p;
    };
    this.eyes = [eye("left"), eye("right")];

    root.appendChild(defs);
    root.appendChild(this.body);
    root.appendChild(this.sheen);
    root.appendChild(this.eyes[0]);
    root.appendChild(this.eyes[1]);
    svg.appendChild(root);
    this.root = root;
  }

  /** Match the viewBox to the element's pixel size, so one unit is one CSS pixel. */
  resize(width: number, height: number): void {
    if (width === this.lastW && height === this.lastH) return;
    this.lastW = width;
    this.lastH = height;
    this.svg.setAttribute("viewBox", `0 0 ${r2(width)} ${r2(height)}`);
  }

  setGrabbing(on: boolean): void {
    this.body.style.cursor = on ? "grabbing" : "grab";
  }

  /**
   * Draw one frame. `x`/`y` are the mesh in body units, relative to the body
   * centre (cx, cy); (ox, oy) is the origin in pixels and `scale` the pixels
   * per body unit. `eyeScale` enlarges the eyes on small bodies.
   */
  draw(
    x: Float32Array,
    y: Float32Array,
    n: number,
    cx: number,
    cy: number,
    ox: number,
    oy: number,
    scale: number,
    eyes: Eyes,
    eyeScale: number,
  ): void {
    // A closed quadratic B-spline: each mesh point is a control point and the
    // curve passes through the midpoints, so it is smooth however the mesh is
    // pulled.
    const bx = ox + cx * scale;
    const by = oy + cy * scale;
    let px = bx + x[n - 1] * scale;
    let py = by + y[n - 1] * scale;
    let qx = bx + x[0] * scale;
    let qy = by + y[0] * scale;
    let d = "M" + r2((px + qx) / 2) + " " + r2((py + qy) / 2);
    for (let i = 0; i < n; i++) {
      const j = i === n - 1 ? 0 : i + 1;
      px = qx;
      py = qy;
      qx = bx + x[j] * scale;
      qy = by + y[j] * scale;
      d +=
        "Q" +
        r2(px) +
        " " +
        r2(py) +
        " " +
        r2((px + qx) / 2) +
        " " +
        r2((py + qy) / 2);
    }
    d += "Z";
    if (d !== this.lastD) {
      this.lastD = d;
      this.body.setAttribute("d", d);
      this.sheen.setAttribute("d", d);
    }

    // Eye geometry is drawn a little larger on a small body, so it survives the pixel grid.
    const es = scale * eyeScale;
    const stroke = r2(eyes.width * es);
    if (stroke !== this.lastStroke) {
      this.lastStroke = stroke;
      const s = String(stroke);
      this.eyes[0].setAttribute("stroke-width", s);
      this.eyes[1].setAttribute("stroke-width", s);
    }
    for (let i = 0; i < 2; i++) {
      const el = this.eyes[i];
      const ed =
        "M" +
        r2(eyes.p0x[i] * es) +
        " " +
        r2(eyes.p0y[i] * es) +
        "Q0 " +
        r2(eyes.qy[i] * es) +
        " " +
        r2(eyes.p1x[i] * es) +
        " " +
        r2(eyes.p1y[i] * es);
      if (ed !== this.lastEyeD[i]) {
        this.lastEyeD[i] = ed;
        el.setAttribute("d", ed);
      }
      const t =
        "translate(" +
        r2(ox + eyes.x[i] * scale) +
        " " +
        r2(oy + eyes.y[i] * scale) +
        ") rotate(" +
        r2((eyes.rot[i] * 180) / Math.PI) +
        ") scale(" +
        r2(eyes.scaleX[i]) +
        " " +
        r2(eyes.scaleY[i]) +
        ")";
      if (t !== this.lastEyeT[i]) {
        this.lastEyeT[i] = t;
        el.setAttribute("transform", t);
      }
    }
  }

  destroy(): void {
    this.root.remove();
  }
}
