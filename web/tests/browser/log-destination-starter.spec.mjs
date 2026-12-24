import { test, expect } from "./audited.mjs";
import { openSettingsGroup, fixtures } from "./fixtures.mjs";
import examples from "../../src/logDestinationExamples.json" with { type: "json" };

// With no log destination, the panel gives the next step: the YAML block
// for the chosen destination (each block passes the gateway's own boot
// check, internal/config/log_destination_examples_test.go) and the
// variables its credentials go in.

for (const width of [1440, 390])
  test(`an empty log destinations panel offers a block to paste at ${width}`, async ({
    page,
    context,
  }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    await page.setViewportSize({ width, height: 900 });
    const config = structuredClone(fixtures.config);
    config.features.log_destinations = true;
    await page.route("**/api/v1/admin/**", async (route) => {
      const request = route.request(),
        path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
      if (request.method() !== "GET")
        return route.fulfill({ status: 405, json: {} });
      const value =
        path === "/log-destinations"
          ? { data: [], dropped_during_reconfiguration: 0 }
          : path === "/session"
            ? { csrf_token: "synthetic-csrf" }
            : path === "/config"
              ? config
              : path === "/price-book"
                ? { version: 1, source: "yaml", prices: [] }
                : path === "/analytics"
                  ? fixtures.report
                  : { items: [], data: [] };
      return route.fulfill({ json: value });
    });
    await page.goto("/ui/#/configuration");
    await openSettingsGroup(page, "Observability");
    await page.locator(".app-shell").waitFor();
    const starter = page.locator(".log-destination-starter");
    await expect(starter).toContainText("No destination declared.");
    const block = (label) =>
      starter.getByLabel(`${label} destination block`, { exact: true });
    await expect(block("Amazon S3")).toContainText("type: s3");
    // The block holds only log_destinations: the flag is a step of its own,
    // since a second features: key would break the YAML it is pasted into.
    await expect(block("Amazon S3")).not.toContainText("features:");
    await expect(starter).toContainText("set features.log_destinations: true");
    await starter
      .getByLabel("Send request metadata to")
      .selectOption("datadog");
    const datadog = examples.find((e) => e.type === "datadog");
    await expect(block("Datadog Logs")).toHaveText(datadog.yaml.trimEnd());
    await expect(starter).toContainText("Set the variable DD_API_KEY");
    await starter.getByRole("button", { name: "Copy block" }).click();
    await expect(starter.getByRole("button", { name: "Copied" })).toBeVisible();
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(
      datadog.yaml,
    );
    await starter
      .getByLabel("Send request metadata to")
      .selectOption("langfuse");
    await expect(starter).toContainText(
      "Set the variables LANGFUSE_PUBLIC_KEY and LANGFUSE_SECRET_KEY",
    );
  });
