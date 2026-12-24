import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { skillFixture } from "./skill-fixture.mjs";

// Signature status in the skill detail and signature fields in the
// draft editor. Synthetic API only.
async function setup(page, { status, required, writes }) {
  const config = structuredClone(fixtures.config),
    value = skillFixture();
  config.admin_role = "admin";
  config.can_manage = true;
  config.features.skill_registry = true;
  config.features.skill_management = true;
  config.permissions = [
    ...config.permissions.filter((p) => !p.startsWith("skills:")),
    "skills:read",
    "skills:manage",
  ];
  const detail = {
    ...value.detail,
    signature_status: status,
    signature_key_id: status === "unsigned" ? undefined : "publisher-1",
    signing_required: required,
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (route.request().method() === "PUT") {
      writes.push(route.request().postDataJSON());
      return route.fulfill({ status: 200, json: value.detail.entry });
    }
    const json =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/skills"
              ? value.page
              : path === "/skills/review-request/versions"
                ? value.history
                : path === "/skills/review-request"
                  ? detail
                  : { data: [], items: [] };
    return route.fulfill({ json });
  });
  await page.goto("/ui/");
  if (page.viewportSize().width < 800)
    await page
      .getByRole("button", { name: "Open navigation", exact: true })
      .click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Skill registry", exact: true })
    .click();
  await page
    .getByRole("button")
    .filter({ hasText: "Request review and release readiness" })
    .click();
}

for (const width of [1440, 390])
  test(`untrusted signature blocks download while signing is required at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await setup(page, { status: "untrusted_key", required: true, writes: [] });
    const status = page.getByTestId("skill-signature-status");
    await expect(status).toHaveText(
      "Signed by a key that is not trusted · key publisher-1 · signing is required to publish and download",
    );
    await expect(status).toHaveClass(/error-banner/);
    await expect(
      page.getByRole("button", { name: "Download JSON bundle", exact: true }),
    ).toBeDisabled();
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width + 1);
  });

test("verified signature is informational and the editor sends a pasted signature", async ({
  page,
}) => {
  const writes = [];
  await setup(page, { status: "verified", required: true, writes });
  await expect(page.getByTestId("skill-signature-status")).toHaveText(
    "Signature verified · key publisher-1 · signing is required to publish and download",
  );
  await expect(
    page.getByRole("button", { name: "Download JSON bundle", exact: true }),
  ).toBeEnabled();
  await page
    .getByRole("button", { name: "Edit skill draft", exact: true })
    .click();
  await page
    .getByText("Description, reader grants and signing", { exact: true })
    .click();
  await page
    .getByRole("textbox", { name: "Skill signature key ID", exact: true })
    .fill("publisher-1");
  await page
    .getByRole("textbox", { name: "Skill signature", exact: true })
    .fill("not-a-signature");
  await page
    .getByRole("button", { name: "Save draft revision", exact: true })
    .click();
  await expect(
    page.getByRole("alert").filter({ hasText: "base64 Ed25519 signature" }),
  ).toBeVisible();
  expect(writes).toEqual([]);
  const value = "A".repeat(86) + "==";
  await page
    .getByRole("textbox", { name: "Skill signature", exact: true })
    .fill(value);
  await page
    .getByRole("button", { name: "Save draft revision", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].skill.signature).toEqual({
    key_id: "publisher-1",
    value,
  });
});
