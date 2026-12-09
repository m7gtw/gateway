#!/usr/bin/env python3
"""scripts/console_fields.py reads the fields a console module uses.

Each probe is a TypeScript form that names a key: in running code it is a
field use, in a string, a comment, a type annotation, a type literal or a
ternary's colon it is not. The parent named inside a template's ${...} is
code; a 'src/*' string does not open a comment. JSX text is prose while its
{...} children and attributes are code; a string in an array (one element or
several) is a value, not a field; a generic call's type arguments are a type;
a regex is a literal even with // or a quote in it, and a division is not a
regex. The whole console is read well inside the parity gate's budget.
Offline.
"""
from pathlib import Path
import sys
import time
import unittest

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))
import console_fields  # noqa: E402

USED = {"pool_size"}
NOT_USED = set()


class ConsoleFields(unittest.TestCase):
    def fields(self, code):
        fields, _ = console_fields.analyze(code)
        return fields & {"pool_size"}

    def test_field_uses_and_names_that_are_not(self):
        probes = {
            # Not a use: the key is only named.
            "help text in a string": ("const help = 'set pool_size in cache_backend';", NOT_USED),
            "a comment": ("// c.pool_size is set in YAML\nconst x = 1;", NOT_USED),
            "a parameter annotation": ("function f(pool_size: number) { return 1 }", NOT_USED),
            "a type alias with an intersection literal": ("type A = B & { pool_size: number };\nconst x = 1;", NOT_USED),
            "an inline intersection literal": ("let v: B & { pool_size: number } = y;", NOT_USED),
            "a union of literals": ("let v: { a: 1 } | { pool_size: number } = y;", NOT_USED),
            "an as literal": ("const v = y as { pool_size: number };", NOT_USED),
            "an inline parameter type": ("const f = (c: { pool_size: number }) => c;", NOT_USED),
            "a ternary's colon": ("const v = ok ? a : pool_size;", NOT_USED),
            "an interface": ("interface P { pool_size: number }\nexport const z = 1;", NOT_USED),
            "a JSX attribute string": ("<Input value={count} name='pool_size' />", NOT_USED),
            "template text": ("const s = `set pool_size: 4`;", NOT_USED),
            # A use, in code that runs.
            "an object value of a ternary": ("const v = ok ? { pool_size: 1 } : null;", USED),
            "a property read inside ${}": ("const s = `${cache_backend.pool_size} items`;", USED),
            "a read after a 'src/*' string": ("const g = 'src/*'; const v = c.pool_size; // */", USED),
            "an object key": ("const body = { pool_size: n };", USED),
            "a quoted object key": ("const body = { 'pool_size': n };", USED),
            "a bracket read": ("const v = c['pool_size'];", USED),
            "a destructured name": ("const { pool_size } = c;", USED),
            "an optional read": ("const v = c?.pool_size;", USED),
            "a read after a switch label": ("switch (b) { case 'x': return c.pool_size; }", USED),
            "a read after an annotated parameter": ("const f = (c: Cache) => c.pool_size;", USED),
            "a read after a type alias": ("type A = { pool_size: number };\nconst v = c.pool_size;", USED),
            # JSX text is prose; its {...} children and attributes are code.
            "JSX text": ("const v = <p>Set cache.pool_size under models</p>;", NOT_USED),
            "nested JSX text": ("return (\n  <div>\n    <b>c.pool_size</b> and <i/> more\n  </div>\n);", NOT_USED),
            "a JSX child expression": ("const v = <p>Total {c.pool_size}</p>;", USED),
            "a JSX child after a colon in text": ("const v = <span>Size: {c.pool_size}</span>;", USED),
            "a JSX child after an apostrophe and a URL in text": ("const v = <p>Don't use https://x, {c.pool_size}</p>;", USED),
            "a JSX attribute expression": ("const v = <Input value={c.pool_size} name='x' />;", USED),
            "JSX in a JSX attribute": ("const v = <A icon={<b>pool_size: x</b>} n={c.pool_size} />;", USED),
            "a generic arrow is not JSX": ("const set = <K extends keyof D>(key: K) => c.pool_size;", USED),
            # A string is a field only as an object key or a bracket access.
            "a one-element string array": ('const cols = ["pool_size"];', NOT_USED),
            "a returned one-element array": ('function f() { return ["pool_size"]; }', NOT_USED),
            "a one-element array argument": ('pick(row, ["pool_size"]);', NOT_USED),
            "a multi-element string array": ('const cols = ["pool_size", "mode"];', NOT_USED),
            "an optional bracket read": ('const v = c?.["pool_size"];', USED),
            "a bracket read on an element": ('const v = rows[0]["pool_size"];', USED),
            "a bracket read after a non-null assertion": ('const v = c!["pool_size"];', USED),
            # A generic call's type arguments are a type position.
            "a type literal in a generic call": ("const [s, set] = useState<{ pool_size: number } | null>(null);", NOT_USED),
            "a type literal in a generic constructor": ("const m = new Map<string, { pool_size: number }>();", NOT_USED),
            "a comparison is not a type argument": ("if (a < b && d > e) { f(c.pool_size); }", USED),
            "a loop bound is not a type argument": ("for (let i = 0; i < n; i++) { f(c.pool_size); }", USED),
            # A regex is a literal, even with // or a quote in it.
            "a read after a regex with //": ("const ok = /https?:\\/\\//.test(u) && c.pool_size;", USED),
            "a read after a regex with a quote": ("const r = /'/; const v = c.pool_size; const q = 'x';", USED),
            "a name inside a regex": ("const r = /c.pool_size/;", NOT_USED),
            "a read between divisions": ("const v = a / b / c.pool_size;", USED),
        }
        for label, (code, want) in probes.items():
            with self.subTest(label):
                self.assertEqual(self.fields(code), want)

    def test_identifiers_are_code_only(self):
        # The parent counts inside ${...}, never in a string, comment or type.
        cases = {
            "const s = `${cache_backend.pool_size}`;": True,
            "const s = 'cache_backend';": False,
            "// cache_backend\nconst x = 1;": False,
            "let v: cache_backend = y;": False,
            "const v = cache_backend.mode;": True,
            "const v = <p>Set cache_backend.mode in YAML</p>;": False,
            "const v = <p>Mode: {cache_backend.mode}</p>;": True,
            "const [s] = useState<{ cache_backend: number }>(null);": False,
            "const r = /cache_backend/;": False,
        }
        for code, want in cases.items():
            with self.subTest(code):
                _, identifiers = console_fields.analyze(code)
                self.assertEqual("cache_backend" in identifiers, want)

    def test_the_real_console_is_read_quickly(self):
        files = [p for p in (ROOT / "web/src").rglob("*.ts*") if ".test." not in p.name]
        self.assertGreater(len(files), 100)
        # CPU time, not wall clock: the gate runs beside other builds, and
        # waiting for a core is not slowness in the scanner. The bound grows
        # with the console (half a second per MiB, never under 2 s): a linear
        # scan reads 6 MiB in about 0.8 s on a developer machine and 2.1 s on
        # a CI runner, while a quadratic one would take minutes.
        sources = [path.read_text() for path in files]
        mebibytes = sum(len(text) for text in sources) / 2**20
        start = time.process_time()
        for text in sources:
            console_fields.analyze(text)
        self.assertLess(time.process_time() - start, max(2.0, 0.5 * mebibytes))


if __name__ == "__main__":
    unittest.main()
