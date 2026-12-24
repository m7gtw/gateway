import assert from "node:assert/strict";
import test from "node:test";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
import {
  accentContrast,
  brandingPayload,
  pngHeaderOK,
  productName,
} from "../src/branding.ts";

test("accent contrast mirrors the server 4.5:1 rule against console ink", () => {
  assert.ok(accentContrast("#9ca8ff") >= 4.5);
  assert.ok(accentContrast("#1a1f3a") < 4.5);
  assert.equal(accentContrast("blue"), 0);
});

test("payload trims and omits empty optional fields", () => {
  assert.deepEqual(
    brandingPayload({ product_name: "  Acme ", support_url: " " }, 7),
    {
      version: 7,
      branding: { product_name: "Acme" },
    },
  );
});

test("only PNG signatures pass the client check", () => {
  const png = new Uint8Array([
    0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0,
  ]);
  assert.ok(pngHeaderOK(png));
  assert.ok(!pngHeaderOK(new TextEncoder().encode("<svg onload=x>")));
});

test("default product name when branding is absent", () => {
  assert.equal(productName(null), "m7gtw");
  assert.equal(productName({ product_name: "Acme" }), "Acme");
});

test("public branding example needs no admin session", () => {
  const entry = endpoints.find(
    (e) => e.method === "GET" && e.path === "/api/v1/admin/branding/public",
  );
  const example = exampleFor(
    entry,
    { version: 1, models: [], features: {} },
    "https://g.example.com",
  );
  assert.doesNotMatch(example, /GATEWAY_ADMIN_TOKEN|CSRF/);
});
