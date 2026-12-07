// Model answers, tool results, logged prompts and provider errors reach the
// console as data. React escapes text it renders; the sinks below would not,
// and one of them fed a model's answer is script running in an
// administrator's session. The console has none, and none may come back.
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";

const SINKS = [
  ["dangerouslySetInnerHTML", /dangerouslySetInnerHTML/],
  ["innerHTML or outerHTML assignment", /\.(inner|outer)HTML\s*(\+?=)(?!=)/],
  ["insertAdjacentHTML", /insertAdjacentHTML\s*\(/],
  ["document.write", /document\.write(ln)?\s*\(/],
  ["iframe srcdoc", /srcdoc\s*=|srcDoc\s*=/],
  ["eval", /(^|[^.\w])eval\s*\(/],
  ["new Function", /new\s+Function\s*\(/],
  ["string timer", /set(Timeout|Interval)\s*\(\s*["'`]/],
  ["createContextualFragment", /createContextualFragment\s*\(/],
  ["DOMParser of markup", /parseFromString\s*\([^)]*text\/html/],
];

function sinksIn(source) {
  return SINKS.filter(([, pattern]) => pattern.test(source)).map(
    ([name]) => name,
  );
}

function sources(directory) {
  return readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const path = new URL(
      entry.name + (entry.isDirectory() ? "/" : ""),
      directory,
    );
    if (entry.isDirectory()) return sources(path);
    return /\.(ts|tsx|js|jsx|mjs)$/.test(entry.name) ? [path] : [];
  });
}

test("no console source writes markup from a string or evaluates one", () => {
  const files = sources(new URL("../src/", import.meta.url));
  // An empty walk would pass for the wrong reason.
  assert.ok(files.length > 100, `read only ${files.length} source files`);
  const found = files.flatMap((file) =>
    sinksIn(readFileSync(file, "utf8")).map(
      (name) => `${file.pathname.split("/web/").pop()}: ${name}`,
    ),
  );
  assert.deepEqual(found, []);
});

test("each sink is recognised, and safe look-alikes are not", () => {
  for (const [planted, name] of [
    [
      "<div dangerouslySetInnerHTML={{ __html: answer }} />",
      "dangerouslySetInnerHTML",
    ],
    ["node.innerHTML = answer;", "innerHTML or outerHTML assignment"],
    ["node.outerHTML += answer;", "innerHTML or outerHTML assignment"],
    ["node.insertAdjacentHTML('beforeend', answer)", "insertAdjacentHTML"],
    ["document.write(answer)", "document.write"],
    ["<iframe srcDoc={answer} />", "iframe srcdoc"],
    ["const value = eval(answer)", "eval"],
    ["const run = new Function(answer)", "new Function"],
    ['setTimeout("render()", 10)', "string timer"],
    ["range.createContextualFragment(answer)", "createContextualFragment"],
    [
      'new DOMParser().parseFromString(answer, "text/html")',
      "DOMParser of markup",
    ],
  ])
    assert.deepEqual(sinksIn(planted), [name], planted);
  for (const safe of [
    "node.textContent = answer;",
    "if (node.innerHTML === expected) {}",
    "setTimeout(() => render(), 10)",
    "const retrieval = await evaluate(run)",
    'new DOMParser().parseFromString(answer, "application/xml")',
  ])
    assert.deepEqual(sinksIn(safe), [], safe);
});
