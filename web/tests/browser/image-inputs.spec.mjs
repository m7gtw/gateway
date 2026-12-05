import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

function status(download = true) {
  return {
    image_input_translation: true,
    image_url_download: download,
    image_inputs: {
      download: {
        max_bytes: 5242880,
        timeout: "10s",
        max_redirects: 3,
        max_images: 8,
      },
      reference_prefixes: download ? ["gs://images-bucket/"] : [],
    },
    references: {
      anthropic: "https URL",
      gemini: "gs:// or Gemini Files API URI",
      bedrock: "s3:// with an image extension",
    },
  };
}

async function open(page, { features, answer }) {
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    weighted_routing: false,
    destination_limits: false,
    latency_routing: false,
    adaptive_routing: false,
    routing_affinity: false,
    shared_routing_state: false,
    ...features,
  });
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    calls.push({ path, method: req.method() });
    if (path === "/image-inputs") return route.fulfill(answer());
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/catalog/models"
              ? fixtures.catalog
              : path === "/teams"
                ? { data: fixtures.teams }
                : { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const button = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await button.isVisible()) await button.click();
  await page.getByRole("button", { name: "Providers", exact: true }).click();
  if (await page.getByRole("tab", { name: "Resilience", exact: true }).count())
    await page.getByRole("tab", { name: "Resilience", exact: true }).click();
  return calls;
}

for (const width of [1440, 390])
  test(`image inputs panel at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    await open(page, {
      features: { image_input_translation: true, image_url_download: true },
      answer: () => ({ json: status() }),
    });
    const region = page.getByRole("region", { name: "Image inputs" });
    await expect(region).toContainText("anthropic: https URL");
    await expect(region).toContainText("gemini: gs:// or Gemini Files API URI");
    await expect(region).toContainText("Server-side download on");
    await expect(region).toContainText(
      "Approved storage prefixes: gs://images-bucket/",
    );
    await expect(region).toContainText(
      "At most 5242880 bytes per image, 8 images per request, 3 redirects, 10s per image",
    );
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - window.innerWidth,
      ),
    ).toBeLessThanOrEqual(0);
    expect(errors).toEqual([]);
  });

test("image inputs panel: download off, a malformed answer, flags off", async ({
  page,
}) => {
  let answer = () => ({ json: status(false) });
  await open(page, {
    features: { image_input_translation: true },
    answer: () => answer(),
  });
  const region = page.getByRole("region", { name: "Image inputs" });
  await expect(region).toContainText("Server-side download off");
  await expect(region).toContainText(
    "No storage prefix approved: gs:// and s3:// references are refused.",
  );
  await expect(region).toContainText(
    "refused with 400 image_url_requires_download",
  );
  answer = () => ({ json: { image_input_translation: "yes" } });
  await region.getByRole("button", { name: "Refresh image inputs" }).click();
  await expect(region.getByRole("alert")).toContainText(
    "Image inputs unavailable: unexpected answer",
  );
  await expect(region).not.toContainText("Server-side download");
});

test("image inputs panel is not mounted with both flags off", async ({
  page,
}) => {
  const calls = await open(page, {
    features: { image_input_translation: false, image_url_download: false },
    answer: () => ({ json: status() }),
  });
  await expect(page.getByRole("region", { name: "Image inputs" })).toHaveCount(
    0,
  );
  expect(calls.some((c) => c.path === "/image-inputs")).toBe(false);
});
