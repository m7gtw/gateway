import { test } from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";

// A browser spec that clicks Save and asserts at once that the route
// handler captured the request reads the array before the request may have
// left the page: `expect(writes).toHaveLength(1)` does not retry. It passed
// on a fast workstation and failed in the release gate on a busy 4-vCPU CI
// runner ("Expected length: 1, Received length: 0", speech.spec.mjs). The
// capture is awaited first (`await expect.poll(() => writes.length).toBe(1)`),
// then the exact assertion runs.
//
// The same race hides behind any read of the capture: an element
// (`writes[1].body`), a search (`calls.find(...)`, `findLast`, `filter`,
// `map`, `at`, `some`, `every`, ...) or the count (`requests.length`), also
// through a helper over the capture (`writesOf(calls, "PUT", path)[0]`), and
// behind a variable assigned from one of those right after the action
// (`const put = calls.find(...)`, `put = calls.findLast(...)`,
// `const created = sent(asked, "POST", path)`), which the next line asserts.
// A check that nothing was sent is a different check and is left alone: a
// count of zero or equal to a count taken before the action, an empty array,
// `some(...)` or `includes(...)` being false, an absent element, or a
// negated matcher, as long as it reads no element by position
// (`requests.at(-1).get("q")` being null right after the click can be the
// previous request's).
const action = String.raw`\.(?:click|press|fill|check|selectOption|tap|setInputFiles)\([^;]*\);[ \t]*\n[ \t]*`;
const asserted = new RegExp(String.raw`${action}expect\(\s*([^;]*);`, "g");
const assigned = new RegExp(
  String.raw`${action}(?:(?:const|let)\s+)?[\w$]+\s*=(?!\s*await\b)\s*([^;]*);`,
  "g",
);

// The capture: a name (`writes`, `calls.list`) or a helper called on one.
const capture = String.raw`(\w+(?:\.\w+)*|\w+\([^()]*\))`;
const whole = new RegExp(
  String.raw`^${capture}\)\.(?:toHaveLength\(([1-9][0-9]*)\)|toEqual\(\[[^\]])`,
);
const element = new RegExp(String.raw`^${capture}\[\d+\]`);
const search = new RegExp(
  String.raw`^${capture}\.(find|findLast|findIndex|findLastIndex|filter|map|flatMap|at|some|every|includes|slice|reduce)\(`,
);
// Any matcher on the count: only toBe/toEqual/toHaveLength of 0, or of a
// count taken before the action, prove nothing more was sent.
const count = new RegExp(
  String.raw`^${capture}(?:\.length\)\.(\w+)|\)\.(toHaveLength))\((.*)\)$`,
);
const helper = /^\w+\((\w+(?:\.\w+)*)(?:,[^()]*)?\)$/;
const absent =
  /(?:\.not\.|\.toHaveLength\(0\)$|\.(?:toEqual|toStrictEqual)\(\[\]\)$|\.toBeUndefined\(\)$|\.toBeNull\(\)$|\.toBe\((?:null|undefined)\)$)/;
const positional = /\.at\(|\[-?\d+\]/;

// Whitespace and trailing commas are dropped, so a Prettier-wrapped
// statement reads as one line.
const flat = (s) => s.replace(/\s+/g, "").replace(/,([)\]}])/g, "$1");
const escape = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

// A count the spec took before the action (`const before = calls.length;`).
const countedBefore = (value, before) =>
  /^[A-Za-z_$][\w$]*$/.test(value) &&
  new RegExp(
    String.raw`\b(?:const|let)\s+${escape(value)}\s*=[^;]*\.length\s*;`,
  ).test(before);

function unawaited(statement, before) {
  const s = flat(statement);
  let m = s.match(count);
  if (m) {
    const matcher = m[2] || m[3];
    const exact = /^(?:toBe|toEqual|toStrictEqual|toHaveLength)$/.test(matcher);
    return exact && (m[4] === "0" || countedBefore(m[4], before)) ? null : m[1];
  }
  m = s.match(whole);
  if (m) return m[1];
  if (absent.test(s) && !positional.test(s)) return null;
  m = s.match(search);
  if (m)
    return /^(?:some|includes)$/.test(m[2]) && /\.toBe\(false\)$/.test(s)
      ? null
      : m[1];
  m = s.match(element);
  return m ? m[1] : null;
}

// A read of the capture assigned to a variable, when the file pushes into
// the array read (`calls.push(...)`, `calls.writes.push(...)`): fixtures and
// imported data read right after an action are not captures. A count
// (`const before = calls.filter(...).length`) is the count taken before the
// next action, left alone like the one compared with it.
function capturedRead(expression, source) {
  const s = flat(expression);
  if (/\.length$/.test(s)) return null;
  const m = s.match(search) || s.match(element);
  const h = (m ? m[1] : s).match(helper);
  if (!m && !h) return null;
  const root = h ? h[1] : m[1];
  const pushed = new RegExp(String.raw`\b${escape(root)}(?:\.\w+)*\.push\(`);
  return pushed.test(source) ? (m ? m[1] : s) : null;
}

function offenders(source) {
  const found = [];
  const line = (index) => source.slice(0, index).split("\n").length + 1;
  for (const m of source.matchAll(asserted)) {
    const name = unawaited(m[1], source.slice(0, m.index));
    if (name)
      found.push([
        m.index,
        `${line(m.index)}: expect(${name}) right after the action`,
      ]);
  }
  for (const m of source.matchAll(assigned)) {
    const name = capturedRead(m[1], source);
    if (name)
      found.push([
        m.index,
        `${line(m.index)}: ${name} read right after the action`,
      ]);
  }
  return found.sort((a, b) => a[0] - b[0]).map(([, o]) => o);
}

test("a captured request is awaited before it is asserted", () => {
  const dir = new URL("./browser/", import.meta.url);
  const found = [];
  for (const name of readdirSync(dir).filter((n) => n.endsWith(".mjs"))) {
    for (const o of offenders(readFileSync(new URL(name, dir), "utf8")))
      found.push(`tests/browser/${name}:${o}`);
  }
  assert.deepEqual(
    found,
    [],
    "await expect.poll(() => <array>.length).toBe(<n>) before asserting the array",
  );
});

test("the check finds an unawaited capture and accepts the awaited and empty ones", () => {
  const save = `  await page.getByRole("button", { name: "Save" }).click();\n`;
  const after = (line) => offenders(`${save}${line}\n`);
  const flagged = (name) => [`2: expect(${name}) right after the action`];
  assert.deepEqual(
    after(`  expect(writes).toHaveLength(1);`),
    flagged("writes"),
  );
  assert.deepEqual(
    after(`  expect(writes).toEqual([\n    { a: 1 },\n  ]);`),
    flagged("writes"),
  );
  assert.deepEqual(
    offenders(
      `  await field.selectOption("stream");\n  expect(requests).toHaveLength(2);\n`,
    ),
    ["2: expect(requests) right after the action"],
  );
  assert.deepEqual(
    after(
      `  await expect.poll(() => writes.length).toBe(1);\n  expect(writes).toHaveLength(1);`,
    ),
    [],
  );
  assert.deepEqual(after(`  expect(writes).toHaveLength(0);`), []);
  assert.deepEqual(after(`  expect(writes).toEqual([]);`), []);
});

test("the check finds an unawaited read of an element, a search or the count", () => {
  const save = `  await panel\n    .getByRole("button", { name: "Save" })\n    .click();\n`;
  const after = (line) => offenders(`${save}${line}\n`);
  const flagged = (name) => [`4: expect(${name}) right after the action`];
  // An element of the capture.
  assert.deepEqual(
    after(`  expect(writes[0].body.read_timeout).toBe("");`),
    flagged("writes"),
  );
  assert.deepEqual(
    after(`  expect(writes[2]).toMatchObject({ method: "DELETE" });`),
    flagged("writes"),
  );
  // A search over the capture, on one line or wrapped by Prettier.
  assert.deepEqual(
    after(
      `  expect(writes.find((w) => w.method === "POST").body.name).toBe(name);`,
    ),
    flagged("writes"),
  );
  assert.deepEqual(
    after(
      `  expect(\n    calls.filter((c) => c.method === "PUT").at(-1).body,\n  ).toEqual({ a: 1 });`,
    ),
    flagged("calls"),
  );
  assert.deepEqual(
    after(`  expect(writes.map((w) => w.body.version)).toEqual([0, 1]);`),
    flagged("writes"),
  );
  assert.deepEqual(
    after(`  expect(requests.at(-1).body).toEqual({});`),
    flagged("requests"),
  );
  assert.deepEqual(
    after(`  expect(calls.some((c) => c.method === "PUT")).toBe(true);`),
    flagged("calls"),
  );
  // The count, also of a nested capture.
  assert.deepEqual(
    after(`  expect(writes.length).toBe(1);`),
    flagged("writes"),
  );
  assert.deepEqual(
    after(`  expect(calls.list.length).toBe(before + 1);`),
    flagged("calls.list"),
  );
  // Any other matcher on the count reads it too (review of fix-rel-ci-3).
  for (const line of [
    `  expect(calls.length).toBeGreaterThan(0);`,
    `  expect(calls.length).toBeGreaterThanOrEqual(1);`,
    `  expect(calls.length).toEqual(2);`,
  ])
    assert.deepEqual(after(line), flagged("calls"));
  assert.deepEqual(
    after(`  expect(writesOf(calls, "PUT").length).toBeGreaterThan(0);`),
    flagged(`writesOf(calls,"PUT")`),
  );
  // A helper over the capture.
  assert.deepEqual(
    after(
      `  expect(\n    writesOf(calls, "POST", "/merge")[0].body,\n  ).toEqual({ into: "a" });`,
    ),
    flagged(`writesOf(calls,"POST","/merge")`),
  );
  assert.deepEqual(
    after(
      `  expect(\n    sent(asked, "POST", "/cancel"),\n  ).toHaveLength(1);`,
    ),
    flagged(`sent(asked,"POST","/cancel")`),
  );
});

test("the check leaves alone a read that proves nothing was sent, or not a capture", () => {
  const save = `  await page.getByRole("button", { name: "Save" }).click();\n`;
  const after = (line) => offenders(`${save}${line}\n`);
  for (const line of [
    `  expect(calls.some((c) => c.method === "PUT")).toBe(false);`,
    `  expect(requests.filter((x) => x.method === "PUT")).toHaveLength(0);`,
    `  expect(requests.filter((r) => r.path === "/q")).toHaveLength(\n    0,\n  );`,
    `  expect(writes.map((w) => w.path)).toEqual([]);`,
    `  expect(writes.length).toBe(0);`,
    `  expect(writes.find((w) => w.method === "DELETE")).toBeUndefined();`,
    `  expect(writes.map((w) => w.path)).not.toContain("/x");`,
    `  await expect.poll(() => writes.length).toBe(2);\n  expect(writes[1].body).toEqual({});`,
    `  expect(await page.evaluate(() => innerWidth)).toBe(800);`,
    `  expect(new URL(page.url()).hash).toBe("#/x");`,
    `  expect((await download).suggestedFilename()).toBe("a.json");`,
  ])
    assert.deepEqual(after(line), [], line);
});

test("a count compared with a name was taken before the action, and an absence reads no element by position", () => {
  const save = `  await page.getByRole("button", { name: "Save" }).click();\n`;
  const flagged = (line, name) => [
    `${line}: expect(${name}) right after the action`,
  ];
  // The count taken before the action is the unchanged count.
  assert.deepEqual(
    offenders(
      `  const before = requests.length;\n${save}  expect(requests.length).toBe(before);\n`,
    ),
    [],
  );
  assert.deepEqual(
    offenders(
      `  const count = analyticsCalls(requests).length;\n${save}  expect(analyticsCalls(requests)).toHaveLength(count);\n`,
    ),
    [],
  );
  // Any other name is an expected count, read too early.
  assert.deepEqual(
    offenders(
      `  const expected = 2;\n${save}  expect(writes.length).toBe(expected);\n`,
    ),
    flagged(3, "writes"),
  );
  assert.deepEqual(
    offenders(
      `${save}  expect(analyticsCalls(requests)).toHaveLength(count);\n`,
    ),
    flagged(2, "analyticsCalls(requests)"),
  );
  // A null, absent or negated read of an element by position can be the
  // previous request's.
  assert.deepEqual(
    offenders(`${save}  expect(requests.at(-1).get("search")).toBe(null);\n`),
    flagged(2, "requests"),
  );
  assert.deepEqual(
    offenders(`${save}  expect(writes[0].body.name).toBeUndefined();\n`),
    flagged(2, "writes"),
  );
  assert.deepEqual(
    offenders(`${save}  expect(writes.at(-1).body).not.toEqual({ a: 1 });\n`),
    flagged(2, "writes"),
  );
});

test("the check finds a capture read into a variable right after the action", () => {
  const handler = `  page.route("**", (r) => { calls.push(r); asked.push(r); requests.push(r); topics.writes.push(r); });\n`;
  const save = `  await page.getByRole("button", { name: "Save" }).click();\n`;
  const after = (line) => offenders(`${handler}${save}${line}\n`);
  const flagged = (name) => [`3: ${name} read right after the action`];
  assert.deepEqual(
    after(
      `  const put = calls.find((c) => c.method === "PUT");\n  expect(put).toEqual({});`,
    ),
    flagged("calls"),
  );
  assert.deepEqual(
    after(
      `  const put = calls.find(\n    (c) => c.method === "PUT" && c.path.includes("/p/"),\n  );`,
    ),
    flagged("calls"),
  );
  assert.deepEqual(
    after(
      `  const body = requests.filter((r) => r.method === "PUT").at(-1).body\n    .model.auto_route;`,
    ),
    flagged("requests"),
  );
  assert.deepEqual(
    after(`  let first = requests[0].body;`),
    flagged("requests"),
  );
  // A second save read through a variable assigned again.
  assert.deepEqual(
    after(`  put = calls.findLast((c) => c.method === "PUT");`),
    flagged("calls"),
  );
  assert.deepEqual(
    after(`  const created = sent(asked, "POST", "/evals/evaluators");`),
    flagged(`sent(asked,"POST","/evals/evaluators")`),
  );
  assert.deepEqual(
    after(`  const removed = writesOf(topics, "DELETE", "/topics/facets/x");`),
    flagged(`writesOf(topics,"DELETE","/topics/facets/x")`),
  );
});

test("the check leaves alone a variable that is awaited, counted or not a capture", () => {
  const handler = `  page.route("**", (r) => { calls.push(r); });\n`;
  const save = `  await page.getByRole("button", { name: "Save" }).click();\n`;
  const after = (line) => offenders(`${handler}${save}${line}\n`);
  for (const line of [
    `  await expect.poll(() => calls.length).toBe(1);\n  const put = calls.find((c) => c.method === "PUT");`,
    `  const put = await waitForPut(calls);`,
    `  const before = calls.length;`,
    `  const puts = calls.filter((c) => c.method === "PUT").length;`,
    `  total = examples.reduce((n, e) => n + e.size, 0);`,
    `  const form = page.getByLabel("Alert channel form");`,
    `  const webhook = examples.find((e) => e.type === "webhook");`,
    `  const first = fixtures.config.models.find((m) => !m.disabled).id;`,
    `  const bad = structuredClone(parameterCatalog);`,
    `  const oci = await edit(page, "oci-chicago");`,
  ])
    assert.deepEqual(after(line), [], line);
});
