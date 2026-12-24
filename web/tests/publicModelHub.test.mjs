import { test } from "node:test";
import assert from "node:assert/strict";
import {
  readPublicHub,
  validHubPublication,
  filterPublicHub,
  validModelPublication,
  restoreSavedPublication,
} from "../src/publicModelHub.ts";

const row = {
  id: "published-chat",
  title: "Chat",
  description: "A shared model",
  tags: ["support"],
  capabilities: ["chat"],
};
test("public hub projects only published safe DTO fields and isolates ownership", () => {
  const payload = {
    data: [
      {
        ...row,
        provider: "private-provider",
        targets: [{ model: "secret-upstream" }],
      },
    ],
  };
  const actual = readPublicHub(payload);
  assert.deepEqual(actual, [row]);
  actual[0].tags.push("changed");
  assert.deepEqual(payload.data[0].tags, ["support"]);
  assert.deepEqual(
    filterPublicHub(readPublicHub({ data: [row] }), "SUPPORT", "chat"),
    [row],
  );
  assert.equal(filterPublicHub([row], "", "embeddings").length, 0);
});
test("malformed publication or public DTO never becomes an empty or enabled default", () => {
  assert.equal(validHubPublication(undefined), true);
  for (const value of [
    null,
    {},
    { published: "true" },
    { published: true, title: 1 },
    { published: true, description: "bad\u0000" },
    { published: false, tags: ["a", "a"] },
    { published: true, tags: [""] },
    { published: true, private: "value" },
  ])
    assert.equal(validHubPublication(value), false);
  for (const payload of [
    {},
    { data: null },
    { data: [{ ...row, tags: null }] },
    { data: [{ ...row, capabilities: [] }] },
    { data: [{ ...row, capabilities: ["chat", "chat"] }] },
    { data: [{ ...row, id: "wild/*" }] },
    { data: [row, row] },
  ])
    assert.throws(() => readPublicHub(payload));
});
test("publication bounds count Unicode runes and preserve unpublished values", () => {
  assert.equal(
    validHubPublication({
      published: false,
      title: "🌍".repeat(128),
      description: "text\n\tmore",
      tags: ["🌍".repeat(64)],
    }),
    true,
  );
  assert.equal(
    validHubPublication({ published: true, title: "🌍".repeat(129) }),
    false,
  );
  assert.equal(
    validHubPublication({ published: true, description: "x".repeat(1025) }),
    false,
  );
  assert.equal(
    validHubPublication({
      published: true,
      tags: Array.from({ length: 17 }, (_, i) => String(i)),
    }),
    false,
  );
  assert.equal(
    validHubPublication({ published: true, tags: ["x".repeat(65)] }),
    false,
  );
  assert.equal(
    validHubPublication({
      published: false,
      title: "Draft",
      tags: ["private-draft"],
    }),
    true,
  );
});

test("publication uses the exact wildcard grammar and never truncates fallback IDs", () => {
  assert.equal(
    validModelPublication({ id: "literal*name", hub: { published: true } }),
    true,
  );
  assert.equal(
    validModelPublication({ id: "prefix/*", hub: { published: true } }),
    false,
  );
  assert.equal(
    validModelPublication({ id: "a".repeat(129), hub: { published: true } }),
    false,
  );
  assert.equal(
    validModelPublication({
      id: "a".repeat(129),
      hub: { published: true, title: "Explicit" },
    }),
    true,
  );
});

test("disabling public hub discards only unsaved publication and never resurrects it", () => {
  const saved = { published: false, title: "Saved", tags: ["one"] };
  const draft = {
    id: "alias",
    disabled: true,
    hub: { published: true, title: "Unsaved", tags: ["two"] },
  };
  const restored = restoreSavedPublication(draft, saved);
  assert.equal(restored.disabled, true);
  assert.deepEqual(restored.hub, saved);
  restored.hub.tags.push("mutated");
  assert.deepEqual(saved.tags, ["one"]);
  assert.equal(restoreSavedPublication(draft, undefined).hub, undefined);
  assert.equal(draft.hub.title, "Unsaved");
});

import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
test("hub API examples keep discovery anonymous and unpublish narrow/versioned", () => {
  const read = endpoints.find((x) => x.path === "/v1/hub/models");
  const publicExample = exampleFor(read, null, "http://localhost:8080");
  assert.doesNotMatch(publicExample, /GATEWAY_API_KEY|Authorization|COOKIE/);
  const withdraw = endpoints.find(
    (x) => x.path === "/api/v1/admin/models/{id}/unpublish",
  );
  const command = exampleFor(withdraw, null, "http://localhost:8080");
  assert.match(command, /CONTROL_VERSION=\$\(curl/);
  assert.match(command, /MODEL_ALIAS/);
  assert.match(command, /\{version:\$version\}/);
  assert.doesNotMatch(command, /hub:|targets:|published:/);
});
