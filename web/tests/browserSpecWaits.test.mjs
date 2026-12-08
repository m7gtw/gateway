import { test } from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";

// A browser spec that clicks Save and asserts at once that the route
// handler captured the request reads the array before the request may have
// left the page: `expect(writes).toHaveLength(1)` does not retry. It passed
// on a fast workstation and failed in the release gate on a busy 4-vCPU CI
// runner ("Expected length: 1, Received length: 0", speech.spec.mjs). The
// count is awaited first (`await expect.poll(() => writes.length).toBe(1)`),
// then the exact assertion runs. A count of zero right after an action is a
// different check (nothing was sent) and is left alone.
const action =
  /\.(?:click|press|fill|check|selectOption|tap|setInputFiles)\([^;]*\);[ \t]*\n[ \t]*expect\((\w+)\)\.(?:toHaveLength\(([1-9][0-9]*)\)|toEqual\(\[\s*[^\]\s])/g;

function offenders(source) {
  const found = [];
  for (const m of source.matchAll(action)) {
    const line = source.slice(0, m.index).split("\n").length + 1;
    found.push(`${line}: expect(${m[1]}) right after the action`);
  }
  return found;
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
  assert.deepEqual(offenders(`${save}  expect(writes).toHaveLength(1);\n`), [
    "2: expect(writes) right after the action",
  ]);
  assert.deepEqual(
    offenders(`${save}  expect(writes).toEqual([\n    { a: 1 },\n  ]);\n`),
    ["2: expect(writes) right after the action"],
  );
  assert.deepEqual(
    offenders(
      `  await field.selectOption("stream");\n  expect(requests).toHaveLength(2);\n`,
    ),
    ["2: expect(requests) right after the action"],
  );
  assert.deepEqual(
    offenders(
      `${save}  await expect.poll(() => writes.length).toBe(1);\n  expect(writes).toHaveLength(1);\n`,
    ),
    [],
  );
  assert.deepEqual(offenders(`${save}  expect(writes).toHaveLength(0);\n`), []);
  assert.deepEqual(offenders(`${save}  expect(writes).toEqual([]);\n`), []);
});
