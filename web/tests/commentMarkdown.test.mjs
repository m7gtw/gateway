import assert from "node:assert/strict";
import test from "node:test";
import { parseComment, parseInline } from "../src/commentMarkdown.ts";

const id = "usr_" + "a".repeat(32);

test("inline marks, links and mentions", () => {
  assert.deepEqual(
    parseInline(
      `**Paris** is *right*, see \`expected\` at [docs](https://x.example/a) cc @[Ana](user:${id})`,
    ),
    [
      { t: "strong", c: [{ t: "text", v: "Paris" }] },
      { t: "text", v: " is " },
      { t: "em", c: [{ t: "text", v: "right" }] },
      { t: "text", v: ", see " },
      { t: "code", v: "expected" },
      { t: "text", v: " at " },
      { t: "link", href: "https://x.example/a", c: [{ t: "text", v: "docs" }] },
      { t: "text", v: " cc " },
      { t: "mention", name: "Ana", id },
    ],
  );
  assert.deepEqual(parseInline("**a _b_**"), [
    {
      t: "strong",
      c: [
        { t: "text", v: "a " },
        { t: "em", c: [{ t: "text", v: "b" }] },
      ],
    },
  ]);
});

test("unsafe or ambiguous text stays text", () => {
  for (const s of [
    "[x](javascript:alert(1))",
    "[x](data:text/html,hi)",
    "<script>alert(1)</script>",
    "run_item_id and target_id",
    "2 * 3 = 6",
    "2 * 3 * 4",
    "a _ b _ c",
    "the field user_id_ is set",
  ])
    assert.deepEqual(
      parseInline(s).every((p) => p.t === "text"),
      true,
      s,
    );
  // Code keeps its markers literal.
  assert.deepEqual(parseInline("`**not bold**`"), [
    { t: "code", v: "**not bold**" },
  ]);
});

test("blocks: paragraphs, lists and fenced code", () => {
  const blocks = parseComment(
    "First line\nsecond line\n\n- one\n- **two**\n1. a\n2) b\n```\nx = *1*\n```\nafter",
  );
  assert.deepEqual(
    blocks.map((b) => b.t),
    ["p", "ul", "ol", "pre", "p"],
  );
  assert.equal(blocks[0].lines.length, 2);
  assert.equal(blocks[1].items.length, 2);
  assert.equal(blocks[2].items.length, 2);
  assert.equal(blocks[3].v, "x = *1*");
  // An unclosed fence keeps the rest as code; blank lines make no blocks.
  assert.deepEqual(parseComment("```\na\n\nb"), [{ t: "pre", v: "a\n\nb" }]);
  assert.deepEqual(parseComment("\n\n"), []);
});
