import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  gatewayPath,
  readHubListing,
  toggleHubListing,
  readHubCachePolicy,
  effectiveHubCachePolicy,
} from "../src/publicHubListings.ts";

const agent = {
  id: "helper",
  title: "Helper",
  description: "Answers questions",
  tags: [],
  endpoint: "/a2a/helper",
  card_path: "/a2a/helper/.well-known/agent-card.json",
};

test("empty configured cache durations preserve the server defaults", () => {
  assert.deepEqual(effectiveHubCachePolicy({ ttl: "", error_ttl: "0s" }), {
    ttl: "30s",
    error_ttl: "0s",
    read_timeout: "5s",
  });
  assert.deepEqual(
    effectiveHubCachePolicy(undefined, {
      ttl: "40s",
      error_ttl: "2s",
      read_timeout: "1s",
    }),
    { ttl: "40s", error_ttl: "2s", read_timeout: "1s" },
  );
});

test("hub listings render published text as text only", () => {
  // No HTML injection sink or markdown renderer in any hub surface.
  for (const file of [
    "src/PublicHubPage.tsx",
    "src/PublicHubListingCards.tsx",
    "src/AIHubPage.tsx",
    "src/publicHubListings.ts",
  ]) {
    const source = readFileSync(new URL(`../${file}`, import.meta.url), "utf8");
    assert.doesNotMatch(
      source,
      /dangerouslySetInnerHTML|innerHTML|marked|markdown/i,
      file,
    );
    // The only links are the fixed /hub URL; item data never becomes an href.
    for (const href of source.matchAll(/href=\{?([^\s>}]+)/g))
      assert.match(href[1], /^"\/hub"$|^\{?hubURL/, `${file}: ${href[1]}`);
  }
});

test("hub paths are gateway-relative and text is bounded", () => {
  for (const bad of [
    "//evil.example/x",
    "https://evil.example",
    "javascript:alert(1)",
    "/a b",
    "",
  ])
    assert.equal(gatewayPath(bad), false, bad);
  assert.equal(gatewayPath("/a2a/helper/.well-known/agent-card.json"), true);
  assert.throws(() =>
    readHubListing("agents", {
      data: [{ ...agent, endpoint: "//evil.example/a2a" }],
    }),
  );
  assert.throws(() =>
    readHubListing("agents", { data: [{ ...agent, title: "t".repeat(129) }] }),
  );
  assert.throws(() =>
    readHubListing("agents", {
      data: [{ ...agent, description: "d".repeat(2049) }],
    }),
  );
  assert.throws(() =>
    readHubListing("agents", { data: [{ ...agent, tags: ["x".repeat(65)] }] }),
  );
  const [row] = readHubListing("agents", {
    data: [{ ...agent, url: "https://internal.example", teams: ["t"] }],
  });
  assert.deepEqual(Object.keys(row).sort(), [
    "card_path",
    "description",
    "endpoint",
    "id",
    "tags",
    "title",
  ]);
});

test("publication toggles preserve independent typed cache policy", () => {
  const cache = { ttl: "1m", error_ttl: "0s", read_timeout: "2s" };
  const original = {
    mcp_servers: [],
    agents: [{ id: "helper", published: false }],
    skills: [],
    cache,
  };
  const changed = toggleHubListing(original, "agents", "helper", true);
  assert.deepEqual(changed.cache, cache);
  changed.cache.ttl = "30s";
  assert.equal(cache.ttl, "1m");
  assert.equal(original.agents[0].published, false);
  assert.equal(changed.agents[0].published, true);
  assert.deepEqual(readHubCachePolicy(cache), cache);
  for (const bad of [
    null,
    {},
    { ...cache, ttl: 5 },
    { ...cache, ttl: null },
    { ...cache, extra: "1s" },
  ])
    assert.throws(() => readHubCachePolicy(bad));
});
