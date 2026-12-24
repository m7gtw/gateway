import { expect } from "@playwright/test";
import { controlHeight } from "./fixtures.mjs";

// Measure the rendered result, so removing the component styles is detectable.
export async function insightPresentation(panel) {
  return panel.evaluate((element) => {
    const heading = element.querySelector("h2");
    const action = element.querySelector("header > button");
    const h = heading.getBoundingClientRect();
    const b = action.getBoundingClientRect();
    const style = getComputedStyle(action);
    const rect = element.getBoundingClientRect();
    const previous = element.previousElementSibling?.getBoundingClientRect();
    const rem = parseFloat(getComputedStyle(document.documentElement).fontSize);
    return {
      radius: parseFloat(style.borderRadius),
      height: b.height,
      native: style.borderTopStyle === "outset",
      titleSize: parseFloat(getComputedStyle(heading).fontSize),
      titleMargin: parseFloat(getComputedStyle(heading).marginTop),
      headingOverlap:
        Math.min(h.right, b.right) - Math.max(h.left, b.left) > 0 &&
        Math.min(h.bottom, b.bottom) - Math.max(h.top, b.top) > 0,
      previousGap: previous ? rect.top - previous.bottom : null,
      minimumGap: 0.5 * rem,
      clipped: element.scrollWidth > element.clientWidth + 1,
    };
  });
}

export async function expectInsightPresentation(panel) {
  const result = await insightPresentation(panel);
  expect(result.native).toBe(false);
  expect(result.radius).toBeGreaterThanOrEqual(8);
  expect(result.height).toBeGreaterThanOrEqual(
    await controlHeight(panel.page()),
  );
  expect(result.titleSize).toBeGreaterThanOrEqual(
    await panel
      .page()
      .evaluate(
        () =>
          0.9375 *
          parseFloat(getComputedStyle(document.documentElement).fontSize),
      ),
  );
  expect(result.titleMargin).toBe(0);
  expect(result.headingOverlap).toBe(false);
  if (result.previousGap !== null)
    expect(result.previousGap).toBeGreaterThanOrEqual(result.minimumGap - 0.5);
  expect(result.clipped).toBe(false);
}
