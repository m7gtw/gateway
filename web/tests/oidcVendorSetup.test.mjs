import test from "node:test";
import assert from "node:assert/strict";
import {
  oidcVendorSetup,
  oidcVendorSignInState,
} from "../src/oidcVendorSetup.ts";
import { readOIDCProviders } from "../src/oidcProviders.ts";
import { oidcCatalog } from "./oidcProvidersFixtures.mjs";
const tenant = "12345678-1234-1234-1234-123456789abc";
const microsoft = `https://login.microsoftonline.com/${tenant}/v2.0`;
test("vendor setup recognizes only exact official named issuer forms", () => {
  assert.equal(
    oidcVendorSetup("https://accounts.google.com", {}).name,
    "Google",
  );
  assert.equal(oidcVendorSetup(microsoft, {}).tenant, tenant);
  for (const issuer of [
    "accounts.google.com",
    "https://accounts.google.com/",
    "https://ACCOUNTS.GOOGLE.COM",
    "https://accounts.google.com.evil.invalid",
    "https://accounts.google.com?x=1",
    "https://accounts.google.com\n",
    microsoft + "/",
    microsoft + "\n",
    microsoft.replace(tenant, "common"),
    microsoft.replace(tenant, "organizations"),
    microsoft.replace(tenant, "consumers"),
    microsoft.replace(tenant, "9188040d-6c67-4c5b-b112-36a304b66dad"),
    microsoft.replace("login.microsoftonline.com", "login.microsoftonline.us"),
    microsoft.replace("https:", "http:"),
    microsoft.replace("/v2.0", "/v1.0"),
    microsoft.replace(tenant, tenant.toUpperCase()),
  ])
    assert.equal(oidcVendorSetup(issuer, {}), null, issuer);
});
test("vendor admission defaults true, explicit false wins, unrelated switches do not deny", () => {
  const google = "https://accounts.google.com";
  for (const [issuer, flag] of [
    [google, "google_oidc_login"],
    [microsoft, "microsoft_oidc_login"],
  ]) {
    assert.equal(oidcVendorSetup(issuer, {}).enabled, true);
    assert.equal(oidcVendorSetup(issuer, { [flag]: true }).enabled, true);
    assert.equal(oidcVendorSetup(issuer, { [flag]: false }).enabled, false);
  }
  assert.equal(
    oidcVendorSetup(google, { microsoft_oidc_login: false }).enabled,
    true,
  );
});
test("existing producer DTO stays unchanged and configured admission never claims live vendor health", () => {
  const catalog = oidcCatalog(),
    item = catalog.items[0];
  item.trust.issuer_url = "https://accounts.google.com";
  assert.ok(readOIDCProviders(catalog));
  assert.equal(
    oidcVendorSignInState(item, catalog, {}),
    "staged (named sign-in disabled)",
  );
  catalog.enabled.runtime = true;
  assert.equal(
    oidcVendorSignInState(item, catalog, { google_oidc_login: false }),
    "unavailable (google_oidc_login disabled)",
  );
  assert.equal(
    oidcVendorSignInState(item, catalog, {}),
    "sign-in enabled by configuration",
  );
  catalog.base_mismatch = true;
  assert.equal(
    oidcVendorSignInState(item, catalog, {}),
    "unavailable until YAML base adoption",
  );
  item.effective.disabled = true;
  assert.equal(
    oidcVendorSignInState(item, catalog, {}),
    "disabled by provider policy",
  );
});
