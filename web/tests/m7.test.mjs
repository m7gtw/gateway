import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  STATIC_VIEWBOX,
  staticGeometry,
  staticMarkSVG,
} from "../src/m7/staticMark.ts";
import { animatedMarkSVG } from "../src/m7/animatedMark.ts";
import { aspect, contains, createShape, MESH_POINTS } from "../src/m7/shape.ts";

const root = new URL("../../", import.meta.url);
const read = (path) => readFileSync(new URL(path, root), "utf8");
const roles = JSON.parse(read("design-tokens/tokens.json")).color.roles;
const colors = {
  light: roles["brand-light"].dark,
  strong: roles["brand-strong"].dark,
  blue: roles["brand-blue"].dark,
  eyes: roles["brand-eyes"].dark,
};

test("the static mark has the live body, two eyes and no script", () => {
  const g = staticGeometry();
  assert.equal(g.viewBox, STATIC_VIEWBOX);
  // One quadratic segment per mesh point, as the renderer draws the body.
  assert.equal((g.body.match(/Q/g) || []).length, MESH_POINTS);
  assert.match(g.body, /^M[-\d. ]+Q.*Z$/);
  // The eyes sit left of centre, on the m (the face is at -0.25 body units).
  const xs = g.eyes.map((e) =>
    Number(/translate\(([-\d.]+)/.exec(e.transform)[1]),
  );
  assert.ok(xs[0] < xs[1] && xs[0] < 0 && xs[1] < 13, xs.join(","));
  assert.ok(g.eyeWidth > 5 && g.eyeWidth < 8, String(g.eyeWidth));
  const animated = animatedMarkSVG(colors);
  // The still mark (the one the console bundle builds) carries no style element.
  assert.doesNotMatch(staticMarkSVG(colors), /<style/);
  assert.doesNotMatch(animated, /<script/i);
  // Under reduced motion the float stops and only the blink remains.
  assert.match(
    animated,
    /@media \(prefers-reduced-motion:reduce\)\{\.m7-float\{animation:none\}\}/,
  );
  assert.match(animated, /m7-blink 4\.8s/);
  assert.match(animated, /m7-float 3s/);
});

test("the shape is one soft lump wider than tall, centred on its box", () => {
  const shape = createShape();
  assert.equal(shape.n, 96);
  const a = aspect(shape);
  assert.ok(a > 0.6 && a < 0.85, String(a));
  assert.ok(contains(shape.x, shape.y, shape.n, 0, 0));
  assert.ok(!contains(shape.x, shape.y, shape.n, 1.2, 0.9));
  assert.throws(() => createShape(40), /64 to 128/);
});

test("/favicon.ico holds the mark at 16, 32, 48 and 64 px", () => {
  const ico = readFileSync(
    new URL("favicon.ico", new URL("../", import.meta.url)),
  );
  assert.equal(ico.readUInt16LE(2), 1);
  const count = ico.readUInt16LE(4);
  const sizes = [];
  for (let i = 0; i < count; i++) {
    const at = 6 + 16 * i;
    const offset = ico.readUInt32LE(at + 12);
    // Each entry is a PNG of its stated size.
    assert.equal(ico.subarray(offset + 1, offset + 4).toString(), "PNG");
    assert.equal(ico.readUInt32BE(offset + 16), ico[at] || 256);
    sizes.push(ico[at]);
  }
  assert.deepEqual(sizes, [16, 32, 48, 64]);
});
