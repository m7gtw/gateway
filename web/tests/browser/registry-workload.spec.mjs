import { test, expect } from "./audited.mjs";
import {
  metadata,
  family,
  imageFamily,
  familyID,
  otherID,
} from "../registryFixtures.mjs";
import { workloadResponse } from "../registryWorkloadFixtures.mjs";
async function setup(
  page,
  {
    path = "/registry/calculator",
    mode = "available",
    compatibility = "compatible",
    enabled = true,
    long = false,
  } = {},
) {
  const state = {
    mode,
    compatibility,
    enabled,
    requests: [],
    private: [],
    hold: false,
    release: null,
    paginate: false,
  };
  await page.context().addCookies([
    {
      name: "operator-test",
      value: "PRIVATE_COOKIE",
      url: process.env.PLAYWRIGHT_TEST_BASE_URL,
    },
  ]);
  await page.route(
    (url) => url.pathname.startsWith("/registry/calculator"),
    async (route) => route.fulfill({ response: await page.request.get("/ui") }),
  );
  await page.route("**/api/v1/admin/**", async (route) => {
    state.private.push(route.request().url());
    await route.fulfill({ status: 401, json: {} });
  });
  await page.route("**/v1/registry/**", async (route) => {
    const url = new URL(route.request().url());
    state.requests.push({
      path: url.pathname,
      headers: route.request().headers(),
      body: route.request().postDataJSON(),
    });
    if (url.pathname === "/v1/registry/models") {
      const q = url.searchParams.get("q") || "",
        models = [family, imageFamily].filter((model) =>
          model.name.toLowerCase().includes(q.toLowerCase()),
        );
      return route.fulfill({
        json: {
          ...metadata,
          cost_comparison_enabled: state.enabled,
          providers_enabled: true,
          compare_enabled: true,
          filters_enabled: false,
          facets: {
            providers: [],
            modes: [],
            input_modalities: [],
            output_modalities: [],
          },
          models,
          total: models.length,
          limit: 12,
          offset: 0,
        },
      });
    }
    if (url.pathname !== "/v1/registry/cost-comparison")
      return route.fulfill({ status: 404, json: {} });
    if (state.mode === "conflict")
      return route.fulfill({ status: 409, json: { secret: "PRIVATE_CANARY" } });
    if (state.mode === "error")
      return route.fulfill({ status: 503, json: { secret: "PRIVATE_CANARY" } });
    const body = route.request().postDataJSON();
    const json = workloadResponse(body, {
      status: state.mode,
      compatibility: state.compatibility,
      long,
    });
    if (state.paginate) {
      json.total = 51;
      if (body.offset === 50) {
        json.rows[0].rank = 51;
        json.rows[0].offer_id = "lab-one/page-two";
        json.rows[0].quote.model_id = "lab-one/page-two";
      }
    }
    if (state.hold) await new Promise((resolve) => (state.release = resolve));
    await route.fulfill({ json }).catch(() => {});
  });
  await page.goto(path);
  return state;
}
test("all-source exact amounts, scope coverage, share URL and public-only request boundary", async ({
  page,
}) => {
  const state = await setup(page);
  await expect(
    page.getByRole("heading", { name: "Compare the same workload." }),
  ).toBeVisible();
  expect(
    state.requests.filter((r) => r.path.endsWith("cost-comparison")),
  ).toHaveLength(0);
  await page.getByLabel("Input tokens / request").fill("999999999999999999");
  await page.getByLabel("Requests / day", { exact: true }).fill("100");
  await page
    .getByRole("button", { name: "Compare base costs", exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Workload cost results" }),
  ).toBeVisible();
  await expect(
    page.getByText("$0.000000123456789123456789", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("Base-cost rank #1", { exact: false }),
  ).toBeVisible();
  expect(state.requests.find((r) => r.body?.all_models).body.input_tokens).toBe(
    "999999999999999999",
  );
  await page
    .getByText("Captured scope, rate basis and source coverage")
    .click();
  await expect(
    page.getByText("Comparison basis " + "a".repeat(64)),
  ).toBeVisible();
  expect(state.private).toEqual([]);
  for (const r of state.requests) {
    expect(r.headers.authorization).toBeUndefined();
    expect(r.headers.cookie).toBeUndefined();
  }
  expect(await page.locator("body").innerText()).not.toContain(
    "PRIVATE_CANARY",
  );
});
test("selected models remain explicit; edit clears old quote; scalar quantities and units remain exact", async ({
  page,
}) => {
  const state = await setup(page);
  await page.getByLabel("Candidate scope").selectOption("selected");
  await page
    .getByRole("button", { name: "Compare base costs", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("one to six");
  expect(state.requests.filter((r) => r.body)).toHaveLength(0);
  await page
    .getByRole("button", { name: "Add model", exact: true })
    .first()
    .click();
  await page
    .getByRole("button", { name: "Compare base costs", exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Workload cost results" }),
  ).toBeVisible();
  expect(state.requests.find((r) => r.body).body.models).toEqual([familyID]);
  await page.getByLabel("Base profile").selectOption("media");
  await expect(
    page.getByRole("region", { name: "Workload cost results" }),
  ).toHaveCount(0);
  await page
    .getByLabel("Published media unit")
    .selectOption("per_audio_second");
  await page.getByLabel("Quantity / request").fill("1.000000001");
  await page
    .getByRole("button", { name: "Compare base costs", exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Workload cost results" }),
  ).toBeVisible();
  expect(state.requests.at(-1).body.unit).toBe("per_audio_second");
  expect(state.requests.at(-1).body.quantity).toBe("1.000000001");
  await page
    .getByRole("button", { name: "Remove Orion Research", exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Workload cost results" }),
  ).toHaveCount(0);
});
test("partial subtotal, unknown and unknown-limit total stay visibly distinct and unranked", async ({
  page,
}) => {
  const state = await setup(page, { mode: "partial" });
  await page
    .getByRole("button", { name: "Compare base costs", exact: true })
    .click();
  await expect(
    page.getByText("Known subtotal only · incomplete").first(),
  ).toBeVisible();
  await expect(page.getByText("Base-cost rank #1")).toHaveCount(0);
  state.mode = "unknown";
  await page
    .getByRole("button", { name: "Compare base costs", exact: true })
    .click();
  await expect(page.getByText("missing published rate").first()).toBeVisible();
  await expect(page.getByText("Known subtotal only · incomplete")).toHaveCount(
    0,
  );
  state.mode = "available";
  state.compatibility = "unknown";
  await page
    .getByRole("button", { name: "Compare base costs", exact: true })
    .click();
  await expect(
    page.getByText("Complete base profile · limits unknown; unranked").first(),
  ).toBeVisible();
  await expect(page.getByText("Base-cost rank #1")).toHaveCount(0);
});
test("basis drift clears previous quotes and requires explicit review rather than automatic retry", async ({
  page,
}) => {
  const state = await setup(page);
  await page
    .getByRole("button", { name: "Compare base costs", exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Workload cost results" }),
  ).toBeVisible();
  state.mode = "conflict";
  await page.getByLabel("Requests / day", { exact: true }).fill("2");
  await page
    .getByRole("button", { name: "Compare base costs", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText(
    "source rate basis changed",
  );
  await expect(
    page.getByRole("region", { name: "Workload cost results" }),
  ).toHaveCount(0);
  expect(state.requests.at(-1).body.expected_basis_id).toBe("a".repeat(64));
  const before = state.requests.length;
  await expect(
    page.getByRole("button", { name: "Review and recalculate current rates" }),
  ).toBeVisible();
  expect(state.requests.length).toBe(before);
  state.mode = "available";
  await page
    .getByRole("button", { name: "Review and recalculate current rates" })
    .click();
  await expect(
    page.getByRole("region", { name: "Workload cost results" }),
  ).toBeVisible();
  expect(state.requests.at(-1).body.expected_basis_id).toBeUndefined();
});
test("held quote cannot reappear after public flag loss or draft change", async ({
  page,
}) => {
  const state = await setup(page);
  state.hold = true;
  await page
    .getByRole("button", { name: "Compare base costs", exact: true })
    .click();
  await expect.poll(() => !!state.release).toBe(true);
  await page.getByLabel("Candidate scope").selectOption("selected");
  state.enabled = false;
  await page.getByRole("button", { name: "Refresh source selection" }).click();
  await expect(
    page.getByRole("heading", {
      name: "Public workload comparison is not enabled.",
    }),
  ).toBeVisible();
  state.release();
  await expect(
    page.getByRole("region", { name: "Workload cost results" }),
  ).toHaveCount(0);
});
test("invalid URL and unavailable source never fall into admin or invent zero totals", async ({
  page,
}) => {
  let state = await setup(page, {
    path: "/registry/calculator?all_models=true&input_tokens=01",
  });
  await expect(
    page.getByRole("heading", { name: "That calculator URL is not valid." }),
  ).toBeVisible();
  expect(state.requests).toHaveLength(0);
  await page.unrouteAll({ behavior: "wait" });
  state = await setup(page, { mode: "error" });
  await page
    .getByRole("button", { name: "Compare base costs", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("could not be verified");
  await expect(
    page.getByRole("region", { name: "Workload cost results" }),
  ).toHaveCount(0);
  expect(state.private).toEqual([]);
});
for (const width of [1440, 390, 300])
  test(`workload table contains long original fields at ${width}px`, async ({
    page,
  }, info) => {
    await page.setViewportSize({ width, height: 1000 });
    await setup(page, { long: true });
    await page
      .getByRole("button", { name: "Compare base costs", exact: true })
      .click();
    await expect(
      page.getByRole("region", { name: "Workload cost results" }),
    ).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    const overflow = await page.locator(".workload-table").evaluate((table) => {
      const failed = [];
      for (const td of table.querySelectorAll("td,th")) {
        const bound = td.getBoundingClientRect();
        for (const node of td.querySelectorAll("a,code,small,strong,span")) {
          const range = document.createRange();
          range.selectNodeContents(node);
          for (const r of range.getClientRects())
            if (
              r.width &&
              (r.left < bound.left - 1 || r.right > bound.right + 1)
            )
              failed.push(node.textContent);
        }
      }
      return failed;
    });
    expect(overflow).toEqual([]);
    await page.screenshot({
      path: info.outputPath(`workload-${width}.png`),
      fullPage: true,
    });
  });

test("shareable workload pagination preserves the global basis and full-table rank", async ({
  page,
}) => {
  const state = await setup(page);
  state.paginate = true;
  await page
    .getByRole("button", { name: "Compare base costs", exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Workload cost results" }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Next offers", exact: true }).click();
  await expect(
    page.getByText("Base-cost rank #51", { exact: false }),
  ).toBeVisible();
  expect(state.requests.at(-1).body.offset).toBe(50);
  expect(state.requests.at(-1).body.expected_basis_id).toBe("a".repeat(64));
  expect(page.url()).toContain("offset=50");
  await page.reload();
  await expect(
    page.getByText("Base-cost rank #51", { exact: false }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Previous offers", exact: true })
    .click();
  await expect(
    page.getByText("Base-cost rank #1", { exact: false }),
  ).toBeVisible();
  await page.screenshot({
    path: "test-results/evidence/rankings-workload-ui/workload-normal.png",
    fullPage: true,
  });
});

for (const mode of ["unavailable", "rejected", "synchronous throw"])
  test(`workload share URL offers manual copy when clipboard is ${mode}`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await setup(page);
    await page
      .getByRole("button", { name: "Compare base costs", exact: true })
      .click();
    await expect(
      page.getByRole("region", { name: "Workload cost results" }),
    ).toBeVisible();
    await page.evaluate((mode) => {
      Object.defineProperty(navigator, "clipboard", {
        configurable: true,
        value:
          mode === "unavailable"
            ? undefined
            : {
                writeText: () => {
                  if (mode === "synchronous throw")
                    throw new Error("Clipboard unavailable");
                  return Promise.reject(new Error("Clipboard denied"));
                },
              },
      });
    }, mode);
    await page
      .getByRole("button", { name: "Copy workload URL", exact: true })
      .click();
    await expect(page.getByRole("status")).toContainText(
      "Select and copy the workload URL below",
    );
    const fallback = page.getByLabel("Workload URL for manual copy");
    await expect(fallback).toBeVisible();
    const url = new URL(await fallback.inputValue());
    expect(url.pathname).toBe("/registry/calculator");
    expect(url.searchParams.get("basis_id")).toBe("a".repeat(64));
    expect(url.searchParams.get("input_tokens")).toBe("1000");
    await expect(fallback).toHaveAttribute("readonly", "");
    expect(errors).toEqual([]);
    await page.getByLabel("Input tokens / request").fill("2");
    await expect(fallback).toHaveCount(0);
    await expect(page.getByRole("status")).toHaveCount(0);
  });
