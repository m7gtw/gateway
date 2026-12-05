import { expect } from "@playwright/test";

// Measure the rendered result, so removing the component styles is detectable.
export async function insightPresentation(panel) {
  return panel.evaluate((element) => {
    const heading = element.querySelector("h2");
    const action = element.querySelector("header button");
    const h = heading.getBoundingClientRect();
    const b = action.getBoundingClientRect();
    const style = getComputedStyle(action);
    const rect = element.getBoundingClientRect();
    const previous = element.previousElementSibling?.getBoundingClientRect();
    return {
      radius: parseFloat(style.borderRadius),
      height: b.height,
      native: style.borderTopStyle === "outset",
      titleSize: parseFloat(getComputedStyle(heading).fontSize),
      titleMargin: parseFloat(getComputedStyle(heading).marginTop),
      headingOverlap:
        Math.min(h.right, b.right) - Math.max(h.left, b.left) > 0 &&
        Math.min(h.bottom, b.bottom) - Math.max(h.top, b.top) > 0,
      previousGap: previous ? rect.top - previous.bottom : 0,
      clipped: element.scrollWidth > element.clientWidth + 1,
    };
  });
}

export async function expectInsightPresentation(panel) {
  const result = await insightPresentation(panel);
  expect(result.native).toBe(false);
  expect(result.radius).toBeGreaterThanOrEqual(8);
  expect(result.height).toBeGreaterThanOrEqual(36);
  expect(result.titleSize).toBe(16);
  expect(result.titleMargin).toBe(0);
  expect(result.headingOverlap).toBe(false);
  expect(result.previousGap).toBeGreaterThanOrEqual(20);
  expect(result.clipped).toBe(false);
}
