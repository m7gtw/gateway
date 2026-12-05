import test from "node:test";
import assert from "node:assert/strict";
import {
  applyCompletion,
  catalogueOf,
  completions,
  joinQuery,
  logFilterTerms,
  partKind,
  partPieces,
  topParts,
  viewGroups,
} from "../src/queryLanguage.ts";
import { removeTerm, toggleTerm } from "../src/traceModel.ts";

// The query bar's pure model.

test("a query is cut into the parts joined by AND at its top level", () => {
  assert.deepEqual(topParts(""), []);
  assert.deepEqual(
    topParts('status:error AND name:"POST /v1/chat"  -cache:hit'),
    ["status:error", 'name:"POST /v1/chat"', "-cache:hit"],
  );
  assert.deepEqual(
    topParts(
      "status:error (model:a OR model:b) model:(c OR d) duration:[1s TO 5s] NOT fell_back:true",
    ),
    [
      "status:error",
      "(model:a OR model:b)",
      "model:(c OR d)",
      "duration:[1s TO 5s]",
      "NOT fell_back:true",
    ],
  );
  // OR at the top level: the whole query is one part, so a term added to
  // it narrows all of it.
  assert.deepEqual(topParts("status:error OR fell_back:true"), [
    "(status:error OR fell_back:true)",
  ]);
  assert.deepEqual(topParts('name:"a OR b" x:1'), ['name:"a OR b"', "x:1"]);
  assert.equal(
    toggleTerm("status:error OR fell_back:true", "model", "chat"),
    "(status:error OR fell_back:true) model:chat",
  );
  assert.equal(
    removeTerm("(model:a OR model:b) status:error", "(model:a OR model:b)"),
    "status:error",
  );
  // A value that would read as a keyword or a group is quoted.
  assert.equal(toggleTerm("", "model", "or"), 'model:"or"');
  assert.equal(toggleTerm("", "name", "a (b)"), 'name:"a (b)"');
});

test("chips know what a part is", () => {
  assert.equal(partKind("status:error"), "term");
  assert.equal(partKind("-status:error"), "negated");
  assert.equal(partKind("NOT (a:1 OR b:2)"), "negated");
  assert.equal(partKind("(a:1 OR b:2)"), "group");
  assert.equal(partKind("refund"), "text");
  assert.equal(partKind('"charged twice"'), "text");
  assert.deepEqual(partPieces("-duration>=2s"), {
    negated: true,
    field: "duration",
    op: ">=",
    value: "2s",
  });
  assert.deepEqual(partPieces("model:(a OR b)"), {
    negated: false,
    field: "model",
    op: ":",
    value: "(a OR b)",
  });
});

const catalogue = {
  language: "full",
  fields: [
    {
      name: "status",
      type: "enum",
      values: ["ok", "error", "unset"],
      scopes: ["traces", "spans", "logs"],
      help: "Status",
    },
    {
      name: "model",
      type: "text",
      scopes: ["traces", "spans", "logs"],
      help: "Model",
    },
    {
      name: "fell_back",
      type: "bool",
      scopes: ["traces", "spans"],
      help: "Fell back",
    },
    {
      name: "span.kind",
      type: "enum",
      values: ["request", "tool"],
      scopes: ["spans"],
      help: "Kind",
    },
    {
      name: "tag",
      type: "tag",
      pattern: "tag.<name>",
      scopes: ["spans", "logs"],
      help: "Tag",
    },
  ],
  span_fields: [
    {
      name: "canary.side",
      type: "text",
      scopes: ["spans"],
      help: "Canary side",
    },
  ],
  evaluation_fields: [
    { name: "evaluation.<name>.assessment", help: "Assessment" },
  ],
  syntax: [],
  examples: [],
};

test("completion proposes fields, values and joining words", () => {
  const labels = (draft, scope = "traces") =>
    completions(draft, draft.length, catalogue, scope).options.map(
      (o) => o.label,
    );
  assert.deepEqual(labels("st"), ["status"]);
  assert.deepEqual(labels("status:"), [
    "status:ok",
    "status:error",
    "status:unset",
  ]);
  assert.deepEqual(labels("model:x status:e"), ["status:error"]);
  assert.deepEqual(labels("-fell_back:"), [
    "fell_back:true",
    "fell_back:false",
  ]);
  // A span field is offered in the traces scope, through a span.
  assert.deepEqual(labels("can"), ["canary.side"]);
  assert.deepEqual(labels("child.sp"), ["child.span.kind"]);
  assert.deepEqual(labels("child.span.kind:t"), ["child.span.kind:tool"]);
  assert.deepEqual(labels("parent.", "traces"), []);
  assert.deepEqual(labels("parent.sp", "spans"), ["parent.span.kind"]);
  assert.deepEqual(labels("ta", "spans"), ["tag.<name>"]);
  assert.deepEqual(labels("eval"), ["evaluation.<name>.assessment"]);
  assert.deepEqual(labels("status:ok o"), ["OR"]);
  // A field of the same letters comes first, unless capitals ask for the
  // joining word.
  assert.deepEqual(labels("status:ok n", "spans").slice(0, 1), ["NOT"]);
  assert.deepEqual(labels("status:ok m"), ["model"]);
  assert.deepEqual(labels("status:ok s", "spans"), ["status", "span.kind"]);
  assert.deepEqual(labels("o"), []);
  // Nothing while the word is empty, and no keywords in the first subset.
  assert.deepEqual(labels("status:ok "), []);
  assert.deepEqual(
    completions(
      "status:ok o",
      11,
      { ...catalogue, language: "basic", span_fields: [] },
      "traces",
    ).options,
    [],
  );
  // Applying one replaces the word at the caret and keeps the rest.
  const c = completions("st model:a", 2, catalogue, "traces");
  assert.deepEqual(
    applyCompletion("st model:a", c.from, c.to, c.options[0].insert),
    {
      text: "status: model:a",
      caret: 7,
    },
  );
  const v = completions("(status:e OR model:a)", 9, catalogue, "traces");
  assert.equal(
    applyCompletion("(status:e OR model:a)", v.from, v.to, v.options[0].insert)
      .text,
    "(status:error OR model:a)",
  );
  const k = completions("ta", 2, catalogue, "logs");
  assert.equal(k.options[0].insert, "tag.");
});

test("the request log's form filters are terms of the query", () => {
  assert.deepEqual(
    logFilterTerms({
      status: "error",
      status_code: "502",
      model: "chat default",
      key_id: "k1",
      session_id: "s 1",
      team: "org:acme",
      origin: "evaluation",
      owner: "user:usr_1",
      provider: "",
    }).map((t) => t.term),
    [
      "status:error",
      "http_status:502",
      "key:k1",
      'model:"chat default"',
      'session:"s 1"',
      "owner:user:usr_1",
      "origin:evaluation",
    ],
  );
  assert.deepEqual(logFilterTerms({ status: "all" }), []);
  assert.equal(logFilterTerms({ status: "success" })[0].term, "status:ok");
  assert.equal(
    joinQuery("status:error OR timeout:*", ["model:chat", "model:chat"]),
    "(status:error OR timeout:*) model:chat",
  );
});

test("views are grouped by who they belong to", () => {
  const view = (name, visibility, query = "") => ({
    id: name,
    name,
    visibility,
    definition: { schema: 1, scope: "traces", query, range: "24h" },
  });
  const views = [
    view("Errors", "private", "status:error"),
    view("Team slow", "team", "duration>2s"),
    view("Org canary", "organization", "canary.side:canary"),
  ];
  assert.deepEqual(
    viewGroups(views, "").map((g) => [g.title, g.views.length]),
    [
      ["Mine", 1],
      ["Team", 1],
      ["Organization", 1],
    ],
  );
  assert.deepEqual(
    viewGroups(views, "canary").map((g) => g.title),
    ["Organization"],
  );
  assert.deepEqual(viewGroups(views, "nothing"), []);
});

test("a partial catalogue still draws a bar", () => {
  const cat = catalogueOf({ fields: catalogue.fields });
  assert.deepEqual(cat.evaluation_fields, []);
  assert.deepEqual(cat.examples, []);
  assert.deepEqual(
    completions("st", 2, cat, "traces").options.map((o) => o.label),
    ["status"],
  );
  assert.deepEqual(completions("st", 2, null, "traces").options, []);
});
