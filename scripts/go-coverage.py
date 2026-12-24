#!/usr/bin/env python3
"""Merge Go coverage profiles and report statement coverage per package.

The push workflow runs the fast gate with GATEWAY_GO_COVERAGE_DIR, so
scripts/go-test-shards.py writes one profile per `go test` invocation: one for
every package but the gateway, and one per gateway group. A group's profile
covers only that group's tests, so the gateway package is merged block by
block here: a block counts as covered when any group covered it. The report
is informational (no floor); packages whose tests need PostgreSQL show those
paths as uncovered, because the fast gate runs without a database.

Usage: go-coverage.py PROFILE_DIR --merged FILE --markdown FILE [--json FILE]
Standard library only.
"""
import argparse
import json
import re
import sys
from pathlib import Path

BLOCK = re.compile(r"^(?P<file>.+):(?P<range>\d+\.\d+,\d+\.\d+) (?P<stmts>\d+) (?P<count>\d+)$")
MODES = ("set", "count", "atomic")


class ProfileError(Exception):
    pass


def read_profiles(paths):
    """Merged blocks {(file, range): [statements, count]} and the mode."""
    mode, blocks = None, {}
    for path in paths:
        lines = path.read_text(encoding="utf-8").splitlines()
        if not lines or not lines[0].startswith("mode: "):
            raise ProfileError(f"{path.name}: not a Go coverage profile")
        this = lines[0][len("mode: "):].strip()
        if this not in MODES or (mode and this != mode):
            raise ProfileError(f"{path.name}: mode {this!r} differs or is unknown")
        mode = this
        for number, line in enumerate(lines[1:], 2):
            if not line.strip():
                continue
            match = BLOCK.match(line)
            if not match:
                raise ProfileError(f"{path.name}:{number}: malformed block")
            key = (match["file"], match["range"])
            stmts, count = int(match["stmts"]), int(match["count"])
            if key in blocks:
                if blocks[key][0] != stmts:
                    raise ProfileError(f"{path.name}:{number}: block statements differ between profiles")
                # Set mode records 0/1; count and atomic add the runs up.
                blocks[key][1] = max(blocks[key][1], count) if mode == "set" else blocks[key][1] + count
            else:
                blocks[key] = [stmts, count]
    if mode is None:
        raise ProfileError("no coverage profile found")
    return mode, blocks


def per_package(blocks):
    packages = {}
    for (file, _), (stmts, count) in blocks.items():
        package = file.rpartition("/")[0] or file
        total = packages.setdefault(package, [0, 0])
        total[0] += stmts
        if count:
            total[1] += stmts
    return dict(sorted(packages.items()))


def percent(covered, statements):
    return 100.0 * covered / statements if statements else 0.0


def markdown(packages, profiles):
    statements = sum(s for s, _ in packages.values())
    covered = sum(c for _, c in packages.values())
    lines = ["## Go coverage per package", "",
             f"Informational, no floor. {len(packages)} packages from {profiles} profiles; "
             f"total **{percent(covered, statements):.1f}%** of {statements:,} statements. "
             "The fast gate runs without PostgreSQL, so database paths count as uncovered.", "",
             "| Package | Statements | Covered | Coverage |", "| --- | ---: | ---: | ---: |"]
    for package, (stmts, cov) in packages.items():
        lines.append(f"| `{package}` | {stmts:,} | {cov:,} | {percent(cov, stmts):.1f}% |")
    return "\n".join(lines) + "\n"


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("profiles", type=Path)
    parser.add_argument("--merged", type=Path, required=True, help="merged profile, readable by go tool cover")
    parser.add_argument("--markdown", type=Path, required=True)
    parser.add_argument("--json", type=Path)
    args = parser.parse_args(argv)
    paths = sorted(args.profiles.glob("*.out"))
    try:
        mode, blocks = read_profiles(paths)
    except (OSError, UnicodeDecodeError, ProfileError) as error:
        print(f"go coverage: {error}", file=sys.stderr)
        return 1
    with args.merged.open("w", encoding="utf-8") as out:
        out.write(f"mode: {mode}\n")
        for (file, span), (stmts, count) in sorted(blocks.items()):
            out.write(f"{file}:{span} {stmts} {count}\n")
    packages = per_package(blocks)
    args.markdown.write_text(markdown(packages, len(paths)), encoding="utf-8")
    if args.json:
        args.json.write_text(json.dumps({p: {"statements": s, "covered": c, "percent": round(percent(c, s), 2)}
                                         for p, (s, c) in packages.items()}, indent=2) + "\n", encoding="utf-8")
    statements = sum(s for s, _ in packages.values())
    covered = sum(c for _, c in packages.values())
    print(f"go coverage: {len(packages)} packages, {percent(covered, statements):.1f}% of {statements} statements")
    return 0


def _self_test():
    import contextlib
    import io
    import json
    from pathlib import Path
    import tempfile
    import unittest

    module = sys.modules[__name__]

    class GoCoverage(unittest.TestCase):

        def run_on(self, profiles):
            with tempfile.TemporaryDirectory() as temporary:
                base = Path(temporary)
                (base / "profiles").mkdir()
                for name, text in profiles.items():
                    (base / "profiles" / name).write_text(text)
                err = io.StringIO()
                with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(err):
                    status = module.main([str(base / "profiles"), "--merged", str(base / "merged.out"),
                                          "--markdown", str(base / "summary.md"), "--json", str(base / "summary.json")])
                if status:
                    return status, err.getvalue(), None, None
                return (status, (base / "merged.out").read_text(), (base / "summary.md").read_text(),
                        json.loads((base / "summary.json").read_text()))

        def test_gateway_groups_merge_into_one_package(self):
            # Two groups of the same package: a block either group covered counts once.
            status, merged, summary, data = self.run_on({
                "gateway-001.out": "mode: set\ngithub.com/m7gtw/gateway/internal/gateway/a.go:1.1,2.2 3 1\ngithub.com/m7gtw/gateway/internal/gateway/a.go:3.1,4.2 2 0\n",
                "gateway-002.out": "mode: set\ngithub.com/m7gtw/gateway/internal/gateway/a.go:1.1,2.2 3 0\ngithub.com/m7gtw/gateway/internal/gateway/a.go:3.1,4.2 2 1\n",
                "packages.out": "mode: set\ngithub.com/m7gtw/gateway/internal/config/c.go:1.1,2.2 4 0\ngithub.com/m7gtw/gateway/internal/config/c.go:3.1,4.2 1 1\n",
            })
            self.assertEqual(status, 0)
            self.assertEqual(data["github.com/m7gtw/gateway/internal/gateway"], {"statements": 5, "covered": 5, "percent": 100.0})
            self.assertEqual(data["github.com/m7gtw/gateway/internal/config"], {"statements": 5, "covered": 1, "percent": 20.0})
            self.assertEqual(merged.splitlines()[0], "mode: set")
            self.assertEqual(len(merged.splitlines()), 5)
            self.assertIn("total **60.0%** of 10 statements", summary)
            self.assertIn("| `github.com/m7gtw/gateway/internal/gateway` | 5 | 5 | 100.0% |", summary)

        def test_inconsistent_or_malformed_profiles_fail(self):
            for profiles in ({"a.out": "mode: set\nm/p/f.go:1.1,2.2 1 1\n", "b.out": "mode: atomic\nm/p/f.go:1.1,2.2 1 1\n"},
                             {"a.out": "m/p/f.go:1.1,2.2 1 1\n"},
                             {"a.out": "mode: set\nnot a block\n"},
                             {"a.out": "mode: set\nm/p/f.go:1.1,2.2 1 1\n", "b.out": "mode: set\nm/p/f.go:1.1,2.2 2 1\n"},
                             {}):
                status, error, _, _ = self.run_on(profiles)
                self.assertEqual(status, 1, profiles)
                self.assertIn("go coverage:", error)

    suite = unittest.TestSuite([
        GoCoverage('test_gateway_groups_merge_into_one_package'),
        GoCoverage('test_inconsistent_or_malformed_profiles_fail'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
