#!/usr/bin/env python3
"""Report the health of every direct dependency and fail on the documented rule.

A dependency can be free of known vulnerabilities and still be a risk: nobody
maintains it, anyone can push to its default branch, or its repository runs
workflows that hand a stranger's pull request the release credentials. The
OpenSSF Scorecard measures those practices per source repository. This check
reads a pinned snapshot of its results for every direct dependency (the Go
modules go.mod requires without "// indirect" and the packages each
package.json names) and applies one rule.

The rule. A direct dependency fails when its repository

  unscored            has no Scorecard result (not on a host Scorecard reads,
                      or never analysed): its practices are unknown
  archived            is archived: nobody will fix the next vulnerability
  dangerous-workflow  scores 0 on Dangerous-Workflow: a workflow runs
                      untrusted pull-request code with write access or
                      secrets, the pattern behind hijacked releases
  low-score           scores below MIN_SCORE overall

unless scripts/dependency-health-allow.txt accepts that dependency and rule
with a reason. An accepted entry that no longer applies fails as stale.

Why these and no more. The overall score mixes in repository hygiene
(fuzzing, badges, pinned CI actions) that says little about the risk to a
consumer, so it is only a floor: MIN_SCORE sits below every dependency's
score when the rule was written but one, which is accepted by name, so a
new dependency cannot be weaker than the weakest already reviewed. A
repository that is quiet but not archived (Maintained 0) is reported as
inactive and does not fail: a small finished library looks the same, and so
does a mirror whose work happens elsewhere. Signed-Releases,
Branch-Protection and Code-Review are reported too and never fail on their
own: Scorecard cannot read branch protection without an administrator's
token and most libraries publish no signed release, so a threshold on
either would fail most of the ecosystem and say little.

The gate never downloads: it proves the snapshot covers exactly today's
direct dependencies (a new one without data fails, so does a leftover) and
applies the rule to it. --refresh rebuilds the snapshot from the module
proxy, the npm registry and the Scorecard API; its diff is a reviewed commit.
With --release the snapshot must be recent: generated at most MAX_AGE_DAYS
before the commit being released, compared by their dates, never the clock.

Usage: check-dependency-health.py [--root DIR] [--report] [--release]
       check-dependency-health.py --refresh [--root DIR]
"""
import argparse
import concurrent.futures
import http.client
import json
import os
import re
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SNAPSHOT = "scripts/dependency-health.lock.json"
ALLOW = "scripts/dependency-health-allow.txt"
SCORECARD = "https://api.securityscorecards.dev"
GO_PROXY = "https://proxy.golang.org"
NPM_REGISTRY = "https://registry.npmjs.org"
MIN_SCORE = 3.0
MAX_AGE_DAYS = 30
RULES = ("unscored", "archived", "dangerous-workflow", "low-score")
# The checks kept in the snapshot: the two the rule reads, then the reported ones.
CHECKS = ("Maintained", "Dangerous-Workflow", "Code-Review", "Branch-Protection", "Signed-Releases",
          "Binary-Artifacts", "Vulnerabilities")
SKIP_DIRS = {".git", "node_modules", "dist", "dist-hosted", "test-results", ".venv", "docs-internal"}
REQUIRED = ("go.mod", "web/package.json")
NPM_SECTIONS = ("dependencies", "devDependencies", "optionalDependencies", "peerDependencies")
REPOSITORY = re.compile(r"^github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")
# Module paths whose repository is not their path; the module proxy's origin
# record answers the rest.
GO_HOSTS = (("golang.org/x/", "github.com/golang/"),)
GOPKG = re.compile(r"^gopkg\.in/(?:(?P<owner>[A-Za-z0-9_.-]+)/)?(?P<name>[A-Za-z0-9_-]+)\.v[0-9]+$")
GO_IMPORT = re.compile(r'<meta\s+name="go-import"\s+content="\S+\s+git\s+(\S+)"')


class Failure(Exception):
    pass


def git_ignored(root):
    """The paths Git ignores under root (ignored directories without their slash), or none outside a repository.

    Ignored folders can hold other projects' trees copied for local research:
    they are never built, installed or exported, so their manifests are not this repository's dependencies."""
    try:
        out = subprocess.run(["git", "-C", str(root), "ls-files", "--others", "--ignored", "--exclude-standard",
                              "--directory", "-z"], capture_output=True, check=True).stdout
    except (OSError, subprocess.CalledProcessError):
        return set()
    return {entry.decode().rstrip("/") for entry in out.split(b"\0") if entry}


def direct_dependencies(root):
    """{"go:<module>" or "npm:<name>": version} over every manifest below root that Git does not ignore."""
    found, manifests = {}, []
    ignored = git_ignored(root)
    for dirpath, dirnames, filenames in os.walk(root):
        rel = Path(dirpath).relative_to(root)
        dirnames[:] = sorted(d for d in dirnames if d not in SKIP_DIRS and (rel / d).as_posix() not in ignored)
        for name in sorted(filenames):
            if (rel / name).as_posix() in ignored:
                continue
            path = Path(dirpath) / name
            if name == "go.mod":
                manifests.append(path)
                for module, version in go_requires(path):
                    found.setdefault("go:" + module, version)
            elif name == "package.json":
                manifests.append(path)
                try:
                    data = json.loads(path.read_text(encoding="utf-8"))
                except (OSError, ValueError) as error:
                    raise Failure(f"{path}: unreadable ({error})") from None
                for section in NPM_SECTIONS:
                    for package, version in (data.get(section) or {}).items():
                        found.setdefault("npm:" + package, str(version))
    for rel in REQUIRED:
        if root / rel not in manifests:
            raise Failure(f"{rel}: missing; nothing to check is never a pass")
    if not found:
        raise Failure("no direct dependency found: the manifests were not read")
    return found


def go_requires(path):
    """The direct requirements of a go.mod: every require line without // indirect."""
    try:
        text = path.read_text(encoding="utf-8")
    except OSError as error:
        raise Failure(f"{path}: unreadable ({error})") from None
    block = False
    for raw in text.splitlines():
        line = raw.strip()
        if line.startswith("require ("):
            block = True
            continue
        if block and line == ")":
            block = False
            continue
        if line.startswith("require "):
            line = line[len("require "):]
        elif not block:
            continue
        match = re.match(r"^(\S+)\s+(v\S+)(\s*//\s*(.*))?$", line)
        if match and "indirect" not in (match.group(4) or ""):
            yield match.group(1), match.group(2)


def read_snapshot(root):
    try:
        snapshot = json.loads((root / SNAPSHOT).read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        raise Failure(f"{SNAPSHOT}: unreadable ({error}); run scripts/check-dependency-health.py --refresh") from None
    if not isinstance(snapshot, dict) or set(snapshot) != {"schema", "comment", "generated", "source", "dependencies", "repositories"} \
            or snapshot["schema"] != 1 or snapshot["source"] != SCORECARD:
        raise Failure(f"{SNAPSHOT}: not a schema 1 snapshot of {SCORECARD}")
    try:
        datetime.fromisoformat(snapshot["generated"])
    except (TypeError, ValueError):
        raise Failure(f"{SNAPSHOT}: generated is not an ISO 8601 time") from None
    dependencies, repositories = snapshot["dependencies"], snapshot["repositories"]
    if not isinstance(dependencies, dict) or not isinstance(repositories, dict):
        raise Failure(f"{SNAPSHOT}: dependencies and repositories must be objects")
    for name, repository in dependencies.items():
        if repository is not None and repository not in repositories:
            raise Failure(f"{SNAPSHOT}: {name} names {repository}, which has no entry")
    for repository, entry in repositories.items():
        if repository not in dependencies.values():
            raise Failure(f"{SNAPSHOT}: {repository} belongs to no dependency")
        if entry is None:
            continue
        if not isinstance(entry, dict) or set(entry) != {"date", "score", "archived", "checks"} \
                or not isinstance(entry["archived"], bool) \
                or not isinstance(entry["score"], (int, float)) or isinstance(entry["score"], bool) \
                or not isinstance(entry["checks"], dict) or set(entry["checks"]) - set(CHECKS) \
                or any(not isinstance(v, int) or isinstance(v, bool) or not -1 <= v <= 10 for v in entry["checks"].values()):
            raise Failure(f"{SNAPSHOT}: {repository} is not a Scorecard result (date, score, archived, checks)")
    return snapshot


def read_allow(root):
    """{(dependency, rule): reason} from the allow list; every line needs all three."""
    accepted = {}
    try:
        lines = (root / ALLOW).read_text(encoding="utf-8").splitlines()
    except OSError as error:
        raise Failure(f"{ALLOW}: unreadable ({error})") from None
    for number, raw in enumerate(lines, 1):
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        parts = line.split(None, 2)
        if len(parts) != 3 or parts[1] not in RULES or not re.match(r"^(go|npm):\S+$", parts[0]) or len(parts[2]) < 20:
            raise Failure(f"{ALLOW}:{number}: expected '<go|npm>:<name> <{'|'.join(RULES)}> <reason of 20 characters or more>'")
        if (parts[0], parts[1]) in accepted:
            raise Failure(f"{ALLOW}:{number}: {parts[0]} {parts[1]} is listed twice")
        accepted[(parts[0], parts[1])] = parts[2]
    return accepted


def broken_rules(entry):
    """The rules a repository's result breaks; None is no result at all."""
    if entry is None:
        return ["unscored"]
    broken = []
    if entry["archived"]:
        broken.append("archived")
    if entry["checks"].get("Dangerous-Workflow") == 0:
        broken.append("dangerous-workflow")
    if entry["score"] < MIN_SCORE:
        broken.append("low-score")
    return broken


def inactive(entry):
    """Quiet but not archived: reported, never a failure."""
    return entry is not None and not entry["archived"] and entry["checks"].get("Maintained") == 0


def describe(rule, repository, entry):
    if rule == "unscored":
        return f"no Scorecard result for {repository or 'its source (no repository Scorecard reads)'}"
    if rule == "low-score":
        return f"{repository} scores {entry['score']} (minimum {MIN_SCORE})"
    if rule == "archived":
        return f"{repository} is archived"
    return f"{repository} scores 0 on Dangerous-Workflow"


def release_age(root, snapshot):
    try:
        head = subprocess.run(["git", "-C", str(root), "log", "-1", "--format=%cI"], capture_output=True,
                              text=True, timeout=60, check=True).stdout.strip()
        age = datetime.fromisoformat(head) - datetime.fromisoformat(snapshot["generated"])
    except (OSError, subprocess.SubprocessError, ValueError) as error:
        raise Failure(f"could not date the commit being released ({error})") from None
    if age.total_seconds() > MAX_AGE_DAYS * 86400:
        raise Failure(f"the dependency-health snapshot is {age.days} days older than this commit "
                      f"(limit {MAX_AGE_DAYS}); run scripts/check-dependency-health.py --refresh and commit it")


def table(snapshot):
    rows = ["| Dependency | Repository | Score | Maintained | Code-Review | Branch-Protection | Signed-Releases |",
            "|---|---|---|---|---|---|---|"]
    for name, repository in sorted(snapshot["dependencies"].items()):
        entry = snapshot["repositories"].get(repository) if repository else None
        if entry is None:
            rows.append(f"| {name} | {repository or 'unknown'} | none | | | | |")
            continue
        cells = [str(entry["checks"].get(c, "")).replace("-1", "n/a") for c in ("Maintained", "Code-Review", "Branch-Protection", "Signed-Releases")]
        if entry["archived"]:
            cells[0] = "archived"
        rows.append(f"| {name} | {repository} | {entry['score']} | " + " | ".join(cells) + " |")
    return "\n".join(rows)


def check(root, report=False, release=False):
    snapshot = read_snapshot(root)
    if release:
        release_age(root, snapshot)
    accepted = read_allow(root)
    current = set(direct_dependencies(root))
    recorded = set(snapshot["dependencies"])
    problems = [f"{name}: a direct dependency with no health data; run scripts/check-dependency-health.py --refresh"
                for name in sorted(current - recorded)]
    problems += [f"{name}: in {SNAPSHOT} but no longer a direct dependency; run scripts/check-dependency-health.py --refresh"
                 for name in sorted(recorded - current)]
    used, held, quiet = set(), [], []
    for name in sorted(current & recorded):
        repository = snapshot["dependencies"][name]
        entry = snapshot["repositories"].get(repository) if repository else None
        if inactive(entry):
            quiet.append(name)
        for rule in broken_rules(entry):
            if (name, rule) in accepted:
                used.add((name, rule))
                held.append(f"{name}: {describe(rule, repository, entry)}: {accepted[(name, rule)]}")
            else:
                problems.append(f"{name}: {describe(rule, repository, entry)}; replace it, or accept it with a reason in {ALLOW}")
    problems += [f"{ALLOW}: {name} {rule} is accepted but no longer applies; remove the line"
                 for name, rule in sorted(set(accepted) - used)]
    if report:
        print(table(snapshot))
    scores = [e["score"] for e in snapshot["repositories"].values() if e is not None]
    if problems:
        raise Failure("\n".join(problems) + f"\n{len(problems)} dependency-health problem(s)")
    if report:
        print("\n".join(["", "Accepted findings:"] + ["- " + line for line in held]))
    if quiet:
        print("inactive for 90 days (reported, not a failure): " + ", ".join(quiet))
    print(f"dependency health: {len(current)} direct dependencies in {len(snapshot['repositories'])} repositories, "
          f"lowest score {min(scores) if scores else 'none'}, {len(held)} accepted finding(s), {len(quiet)} inactive, "
          f"snapshot of {snapshot['generated'][:10]}")


# ---------------------------------------------------------------- refresh (network)

def fetch_json(url):
    request = urllib.request.Request(url, headers={"User-Agent": "security-gate", "Accept": "application/json"})
    for attempt in range(3):
        try:
            with urllib.request.urlopen(request, timeout=60) as response:
                return json.load(response)
        except urllib.error.HTTPError as error:
            if error.code in (404, 410):
                return None
            if attempt == 2:
                raise
        except (OSError, http.client.HTTPException, ValueError):
            if attempt == 2:
                raise
    return None


def normalize_repository(url):
    """github.com/<owner>/<repo> from a VCS or registry URL, else None."""
    if not isinstance(url, str):
        return None
    match = re.search(r"github\.com[/:]([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?(?:[/#?].*)?$", url.strip())
    return f"github.com/{match.group(1)}/{match.group(2)}" if match else None


def escape_module(module):
    return "".join("!" + c.lower() if c.isupper() else c for c in module)


def go_repository(module, version):
    for prefix, host in GO_HOSTS:
        if module.startswith(prefix):
            return host + module[len(prefix):].split("/")[0]
    if module.startswith("github.com/"):
        return "/".join(module.split("/")[:3])
    match = GOPKG.match(module)
    if match:
        return f"github.com/{match['owner'] or 'go-' + match['name']}/{match['name']}"
    info = fetch_json(f"{GO_PROXY}/{escape_module(module)}/@v/{escape_module(version)}.info") or {}
    repository = normalize_repository((info.get("Origin") or {}).get("URL"))
    if repository is None:
        # A vanity path with no origin record: ask it, as the go command does.
        request = urllib.request.Request(f"https://{module}?go-get=1", headers={"User-Agent": "security-gate"})
        try:
            with urllib.request.urlopen(request, timeout=60) as response:
                found = GO_IMPORT.search(response.read(1 << 20).decode("utf-8", "replace"))
            repository = normalize_repository(found.group(1)) if found else None
        except (OSError, http.client.HTTPException):
            repository = None
    return repository


def npm_repository(package, version):
    info = fetch_json(f"{NPM_REGISTRY}/{urllib.parse.quote(package, safe='@')}/{urllib.parse.quote(version)}") or {}
    repository = info.get("repository")
    return normalize_repository(repository.get("url") if isinstance(repository, dict) else repository)


def scorecard(repository):
    data = fetch_json(f"{SCORECARD}/projects/{repository}")
    if not data or not isinstance(data.get("score"), (int, float)):
        return None
    checks = {c["name"]: c["score"] for c in data.get("checks", []) if c.get("name") in CHECKS and isinstance(c.get("score"), int)}
    archived = any(c.get("name") == "Maintained" and "archived" in str(c.get("reason", "")) for c in data.get("checks", []))
    return {"date": str(data.get("date", ""))[:10], "score": data["score"], "archived": archived,
            "checks": {name: checks[name] for name in CHECKS if name in checks}}


def refresh(root):
    current = direct_dependencies(root)

    def resolve(item):
        name, version = item
        ecosystem, package = name.split(":", 1)
        return name, (go_repository(package, version) if ecosystem == "go" else npm_repository(package, version))
    with concurrent.futures.ThreadPoolExecutor(max_workers=8) as pool:
        dependencies = dict(pool.map(resolve, sorted(current.items())))
        repositories = sorted({r for r in dependencies.values() if r})
        results = dict(zip(repositories, pool.map(scorecard, repositories)))
    snapshot = {"schema": 1,
                "comment": "OpenSSF Scorecard results for every direct dependency, read offline by scripts/check-dependency-health.py. Rebuilt by its --refresh, never edited by hand.",
                "generated": datetime.now(timezone.utc).isoformat(timespec="seconds"), "source": SCORECARD,
                "dependencies": dict(sorted(dependencies.items())), "repositories": results}
    (root / SNAPSHOT).write_text(json.dumps(snapshot, indent=1, sort_keys=False) + "\n", encoding="utf-8")
    missing = sum(1 for r in dependencies.values() if not r or results.get(r) is None)
    print(f"{SNAPSHOT}: {len(dependencies)} direct dependencies, {len(repositories)} repositories, {missing} without a result")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--root", type=Path, default=ROOT)
    parser.add_argument("--report", action="store_true", help="print every dependency's scores as a Markdown table")
    parser.add_argument("--release", action="store_true", help="also require a recent snapshot")
    parser.add_argument("--refresh", action="store_true", help="rebuild the snapshot (network)")
    args = parser.parse_args(argv)
    root = args.root.resolve()
    try:
        if args.refresh:
            refresh(root)
        check(root, args.report, args.release)
    except Failure as failure:
        print(failure, file=sys.stderr)
        return 1
    except (OSError, http.client.HTTPException, ValueError) as error:
        print(f"dependency health: {type(error).__name__}: {error}", file=sys.stderr)
        return 1
    return 0


def _self_test():
    import io
    import json
    from pathlib import Path
    import tempfile
    import unittest
    from contextlib import redirect_stderr, redirect_stdout

    check = sys.modules[__name__]

    GO_MOD = """module app

go 1.24

require (
\tgithub.com/acme/db/v5 v5.1.0
\tgolang.org/x/sync v0.20.0
\tgithub.com/acme/transitive v1.0.0 // indirect
)

require example.test/vanity v0.2.0
"""

    def result(score=7.5, maintained=10, dangerous=10, archived=False):
        return {"date": "2026-01-05", "score": score, "archived": archived,
                "checks": {"Maintained": maintained, "Dangerous-Workflow": dangerous, "Code-Review": 8,
                           "Branch-Protection": -1, "Signed-Releases": -1}}

    class DependencyHealth(unittest.TestCase):

        def setUp(self):
            self.tmp = tempfile.TemporaryDirectory()
            self.root = Path(self.tmp.name).resolve()
            self.write("go.mod", GO_MOD)
            self.write("web/package.json", json.dumps({"dependencies": {"react": "19.2.0"}, "devDependencies": {"vite": "7.0.0"}}))
            self.write("web\x2fnode_modules/vite/package.json", json.dumps({"dependencies": {"never-read": "1.0.0"}}))
            self.repositories = {"github.com/acme/db": result(), "github.com/golang/sync": result(3.6, maintained=1),
                                 "github.com/acme/vanity": result(), "github.com/facebook/react": result(),
                                 "github.com/vitejs/vite": result()}
            self.dependencies = {"go:github.com/acme/db/v5": "github.com/acme/db", "go:golang.org/x/sync": "github.com/golang/sync",
                                 "go:example.test/vanity": "github.com/acme/vanity", "npm:react": "github.com/facebook/react",
                                 "npm:vite": "github.com/vitejs/vite"}
            self.allow = []
            self.generated = "2026-01-10T00:00:00+00:00"

        def tearDown(self):
            self.tmp.cleanup()

        def write(self, rel, text):
            path = self.root / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text)

        def run_check(self, *args):
            self.write(check.SNAPSHOT, json.dumps({"schema": 1, "comment": "planted", "generated": self.generated,
                                                   "source": check.SCORECARD, "dependencies": self.dependencies,
                                                   "repositories": self.repositories}))
            self.write(check.ALLOW, "# planted\n" + "\n".join(self.allow) + "\n")
            return self.run_main(*args)

        def run_main(self, *args):
            out, err = io.StringIO(), io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                status = check.main(["--root", str(self.root), *args])
            return status, out.getvalue() + err.getvalue()

        def assert_fails(self, message, *args):
            status, text = self.run_check(*args)
            self.assertEqual(status, 1, text)
            self.assertIn(message, text)
            return text

        def test_healthy_tree_passes_and_counts_only_direct_dependencies(self):
            status, text = self.run_check()
            self.assertEqual(status, 0, text)
            self.assertIn("5 direct dependencies in 5 repositories, lowest score 3.6, 0 accepted finding(s), 0 inactive", text)
            self.assertEqual(sorted(check.direct_dependencies(self.root)), sorted(self.dependencies))

        def test_each_rule_fails_until_that_dependency_and_rule_are_accepted_with_a_reason(self):
            reason = "reviewed: build-time only and pinned by checksum"
            for rule, entry, message in (
                    ("unscored", None, "go:github.com/acme/db/v5: no Scorecard result for github.com/acme/db"),
                    ("archived", result(archived=True, maintained=0), "go:github.com/acme/db/v5: github.com/acme/db is archived"),
                    ("dangerous-workflow", result(dangerous=0), "go:github.com/acme/db/v5: github.com/acme/db scores 0 on Dangerous-Workflow"),
                    ("low-score", result(2.9), "go:github.com/acme/db/v5: github.com/acme/db scores 2.9 (minimum 3.0)")):
                self.repositories["github.com/acme/db"] = entry
                self.allow = []
                self.assert_fails(message)
                # Another rule or another dependency accepted does not cover it.
                other = next(r for r in check.RULES if r != rule)
                self.allow = [f"go:github.com/acme/db/v5 {other} {reason}", f"npm:react {rule} {reason}"]
                text = self.assert_fails(message)
                self.assertIn("is accepted but no longer applies", text)
                self.allow = [f"go:github.com/acme/db/v5 {rule} {reason}"]
                status, text = self.run_check()
                self.assertEqual(status, 0, rule + text)
                self.assertIn("1 accepted finding(s)", text)

    suite = unittest.TestSuite([
        DependencyHealth('test_each_rule_fails_until_that_dependency_and_rule_are_accepted_with_a_reason'),
        DependencyHealth('test_healthy_tree_passes_and_counts_only_direct_dependencies'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
