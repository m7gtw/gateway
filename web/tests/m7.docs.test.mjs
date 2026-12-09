import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { staticMarkSVG } from "../src/m7/staticMark.ts";
import { animatedMarkSVG } from "../src/m7/animatedMark.ts";

// The exported brand files live in the private repository's docs and site,
// so this file is not exported (*.docs.test.mjs).
// the static m7 everywhere script cannot run is the live engine's rest
// pose. The files under docs/images/brand/ and the site favicon are written
// from web/src/m7/staticMark.ts with the brand tokens; a hand edit, a token
// change without a re-export, or an engine change that moves the rest pose
// makes them differ here.
const root = new URL("../../", import.meta.url);
const read = (path) => readFileSync(new URL(path, root), "utf8");
const roles = JSON.parse(read("design-tokens/tokens.json")).color.roles;
const colors = {
  light: roles["brand-light"].dark,
  strong: roles["brand-strong"].dark,
  blue: roles["brand-blue"].dark,
  eyes: roles["brand-eyes"].dark,
};

test("the brand files are the engine's rest pose in the brand tokens", () => {
  const still = staticMarkSVG(colors);
  assert.equal(read("docs/images/brand/logo.svg"), still);
  assert.equal(read("docs-site/public/favicon.svg"), still);
  assert.equal(
    read("docs/images/brand/logo-animated.svg"),
    animatedMarkSVG(colors),
  );
});
