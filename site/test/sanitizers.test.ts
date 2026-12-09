// The site's text scrubbers and its script scanner, on the inputs a
// single-pass regular expression gets wrong: a tag or a comment rebuilt from
// the text around a removed one, and script elements written in other legal
// HTML forms than the build's own.
import { test } from "node:test";
import assert from "node:assert/strict";
import { scriptElements, inlineScripts } from "../../docs-site/scripts/html-scripts.mjs";
import { stripComments, render } from "../landing/src/markdown.ts";
import { screenAnswer } from "../api/answer.ts";

test("every script element is found, in the forms the HTML tokenizer accepts", () => {
  const html = [
    '<script type="module">a()</script>',
    "<SCRIPT>b()</SCRIPT >",
    '<script data-x="1>2">c()</script\n>',
    "<script>d('</scriptx>')</script/>",
    '<script src="/e.js"></script>',
    '<script type="application/ld+json">{"@context":"https://schema.org"}</script>',
    "<scripts>not one</scripts>",
  ].join("\n");
  assert.deepEqual(
    scriptElements(html).map(({ body }) => body),
    ["a()", "b()", "c()", "d('</scriptx>')", "", '{"@context":"https://schema.org"}'],
  );
  assert.equal(scriptElements(html)[2].attrs, ' data-x="1>2"');
  assert.deepEqual(inlineScripts(html), ["a()", "b()", "c()", "d('</scriptx>')"]);
});

test("a script's body runs to the tokenizer's end: escaped forms and a missing end tag", () => {
  // Inside "<!-- <script> ... -->" a "</script>" does not end the element.
  const escaped = "<script>x = '<!-- <script> </script> -->'; y()</script><p>after</p>";
  assert.deepEqual(inlineScripts(escaped), ["x = '<!-- <script> </script> -->'; y()"]);
  assert.deepEqual(inlineScripts("<script>open("), ["open("]);
});

test("comments go entirely, even when removing one would rebuild another", () => {
  assert.equal(stripComments("a<!-- x -->b"), "ab");
  assert.equal(stripComments("<!<!-- -->-- hidden -->text"), "text");
  assert.equal(render("# T\n<!<!-- -->-- hidden -->\nWords.").html, "<p>Words.</p>");
});

test("an answer keeps no tag that a removed one would leave behind", () => {
  const r = screenAnswer("Budgets stop spend. <<b>script>alert(1)<</b>/script> Done.");
  assert.equal(r.ok, true);
  if (r.ok) assert.doesNotMatch(r.text, /<\/?script/i);
});
