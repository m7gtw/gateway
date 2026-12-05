import { test } from "node:test";
import assert from "node:assert/strict";
import { matchesSearch, credentialStatus } from "../src/listFilters.ts";

test("inventory search composes case-insensitive terms across authorized metadata", () => {
  assert.equal(
    matchesSearch(
      "  RESEARCH   BGE ",
      "research-bot",
      [["BAAI/bge-large"]],
      undefined,
    ),
    true,
  );
  assert.equal(
    matchesSearch("research private", "research-bot", ["BAAI/bge-large"]),
    false,
  );
  assert.equal(matchesSearch("   ", undefined), true);
});

test("credential status handles expiry at the exact boundary and revocation precedence", () => {
  const now = Date.parse("2026-10-23T15:00:00Z");
  assert.equal(
    credentialStatus({ expires_at: "2026-10-23T15:00:00Z" }, now),
    "Expired",
  );
  assert.equal(
    credentialStatus({ expires_at: "2026-10-23T15:00:01Z" }, now),
    "Active",
  );
  assert.equal(
    credentialStatus(
      {
        revoked_at: "2026-10-23T14:59:00Z",
        expires_at: "2020-01-01T00:00:00Z",
      },
      now,
    ),
    "Revoked",
  );
});
