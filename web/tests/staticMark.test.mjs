import test from "node:test";
import assert from "node:assert/strict";
import { staticMarkSVG } from "../src/m7/staticMark.ts";

const colors = {
  light: "#6de2f1",
  strong: "#29bfd4",
  blue: "#066778",
  eyes: "#07222a",
};

// The label lands in an SVG attribute: markup in it must arrive as text
// (found reading the first Semgrep run of m7gtw/gateway).
test("a label cannot break out of the aria-label attribute", () => {
  const svg = staticMarkSVG(colors, {
    label: `x" onload="alert(1)"><script>1</script>&`,
  });
  assert.ok(!svg.includes(`" onload=`), svg);
  assert.ok(!svg.includes("<script>"), svg);
  assert.ok(
    svg.includes(
      `aria-label="x&#34; onload=&#34;alert(1)&#34;&#62;&#60;script&#62;1&#60;/script&#62;&#38;"`,
    ),
    svg,
  );
});

test("the default label is m7", () => {
  assert.ok(staticMarkSVG(colors).includes(`aria-label="m7"`));
});
