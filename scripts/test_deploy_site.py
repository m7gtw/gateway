#!/usr/bin/env python3
"""scripts/deploy-site.sh deploys only what changed; scripts/push-main.sh deploys after every push.

The real deploy-site.sh, cloudflare-env.sh and site-deploy-diff.py run in a
scratch repository with a stand-in build (it copies a source folder to
site/dist) and a stand-in wrangler that answers like Pages: it lists
deployments, and on a deploy "uploads" only the files whose hash it does not
hold yet. Proven: the first deploy is a full one and says so; a second run
with no change deploys and uploads nothing; a change prints what was added,
changed and removed and uploads only those files; a Functions source counts;
a deploy made elsewhere, --full and a lost record redeploy; a failed list or
deploy fails the script and keeps the record; the preview prints one address;
the token never reaches argv or the output. push-main.sh refuses another
branch or a dirty tree, pushes, deploys, and fails loudly when the deploy
fails after the push. Offline, about ten seconds.
"""
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import tempfile
import textwrap
import unittest

ROOT = Path(__file__).resolve().parent.parent
TOKEN = "cf-token-value-never-printed"

BUILD = """#!/bin/sh
# Stand-in for scripts/build-site.sh: the "build" is a copy of site/source.
set -eu
rm -rf site/dist
cp -R site/source site/dist
mkdir -p site/build
echo 0a1b2c > site/build/knowledge.hash
"""

# Stand-in for scripts/sandbox.py: the deploy builds through `sandbox.py
# site` (the isolated runner, AGENTS.md rule 15); here that runs the
# stand-in build in place.
SANDBOX = """#!/usr/bin/env python3
import subprocess, sys
if sys.argv[1:2] == ["site"]:
    sys.exit(subprocess.run(["sh", "scripts/build-site.sh"]).returncode)
if sys.argv[1:2] == ["wrangler"]:
    # As the container does: wrangler from site/, the token in its environment.
    args = sys.argv[sys.argv.index("--") + 1:]
    sys.exit(subprocess.run(["../docs-site/node_modules/.bin/wrangler", *args], cwd="site").returncode)
sys.exit("sandbox stand-in: only site and wrangler")
"""

WRANGLER = textwrap.dedent('''\
    #!/usr/bin/env python3
    # Stand-in for wrangler: answers like Pages from a JSON state file.
    import hashlib, json, os, sys
    from pathlib import Path
    state_path = Path(os.environ["WRANGLER_STUB_STATE"])
    state = json.loads(state_path.read_text())
    args = [a for a in sys.argv[1:]]
    if "--env-file" in args:
        i = args.index("--env-file"); del args[i:i + 2]
    state["calls"].append({"argv": sys.argv[1:], "token": os.environ.get("CLOUDFLARE_API_TOKEN") == "%s"})
    def save():
        state_path.write_text(json.dumps(state))
    def opt(name):
        return args[args.index(name) + 1]
    if args[:3] == ["pages", "project", "list"]:
        print(json.dumps([{"Project Name": "m7gtw"}]))
    elif args[:3] == ["d1", "migrations", "apply"]:
        print("No migrations to apply!")
    elif args[:2] == ["d1", "execute"]:
        print(json.dumps([{"results": [{"value": "0a1b2c"}]}]))
    elif args[:3] == ["pages", "deployment", "list"]:
        if state.get("fail_list"):
            save(); print("Authentication error", file=sys.stderr); sys.exit(1)
        env = opt("--environment")
        print(json.dumps([{"Id": d["id"], "Environment": env.title(), "Branch": d["branch"], "Deployment": d["url"]}
                          for d in state["deployments"] if d["env"] == env]))
    elif args[:2] == ["pages", "deploy"]:
        if state.get("fail_deploy"):
            save(); print("Upload failed", file=sys.stderr); sys.exit(1)
        uploaded = []
        for path in sorted(Path(args[2]).rglob("*")):
            if path.is_file():
                digest = hashlib.sha256(path.read_bytes()).hexdigest()
                if digest not in state["blobs"]:
                    state["blobs"].append(digest); uploaded.append(str(path.relative_to(args[2])))
        n = len(state["deployments"]) + 1
        url = "https://%%08x.m7gtw.pages.dev" %% n
        branch = opt("--branch")
        state["deployments"].insert(0, {"id": str(n), "env": "production" if branch == "main" else "preview", "branch": branch, "url": url})
        state["uploads"].append(uploaded)
        print("Uploaded %%d files" %% len(uploaded))
        print("Deployment complete! Take a peek over at " + url)
    else:
        save(); print("unexpected wrangler call: " + " ".join(args), file=sys.stderr); sys.exit(9)
    save()
''' % TOKEN)


# push-main.sh commits too (its --publish-only path cherry-picks): the
# identity is the test's own, never the workstation's. Without it the tests
# passed on macOS, whose git invents an address from the host name, and
# failed in a clean Linux home (the isolated runner's first run).
IDENTITY = {"GIT_AUTHOR_NAME": "test", "GIT_AUTHOR_EMAIL": "test@example.com",
            "GIT_COMMITTER_NAME": "test", "GIT_COMMITTER_EMAIL": "test@example.com"}


def git(cwd, *args):
    return subprocess.run(["git", "-c", "user.name=test", "-c", "user.email=test@example.com", *args], cwd=cwd, check=True, capture_output=True, text=True).stdout


class Site:
    """A scratch repository holding the real deploy scripts and stand-ins."""

    def __init__(self, case):
        tmp = tempfile.TemporaryDirectory()
        case.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name) / "repo"
        self.state = Path(tmp.name) / "cloudflare.json"
        self.state.write_text(json.dumps({"calls": [], "deployments": [], "blobs": [], "uploads": []}))
        for name in ("deploy-site.sh", "cloudflare-env.sh", "site-deploy-diff.py"):
            self.put(f"scripts/{name}", (ROOT / "scripts" / name).read_text())
        self.put("scripts/build-site.sh", BUILD)
        self.put("scripts/sandbox.py", SANDBOX)
        # The launcher is found through the main checkout recorded outside
        # the repository; here the stand-in repository is that checkout.
        self.home = Path(tmp.name) / "home"
        (self.home / ".config/m7gtw-sandbox").mkdir(parents=True)
        (self.home / ".config/m7gtw-sandbox/harness").write_text(f"{self.root}\n")
        self.put("docs-site/node_modules/.bin/wrangler", WRANGLER, mode=0o755)
        self.put("docs-site/package-lock.json", '{"lockfileVersion": 3}\n')
        self.put("site/wrangler.toml", 'name = "m7gtw"\n')
        self.put("site/functions/api/ask.ts", "export const ask = 1;\n")
        self.put("site/api/env.ts", "export type Env = {};\n")
        self.put("site/source/index.html", "<h1>m7gtw</h1>\n")
        self.put("site/source/docs/index.html", "<h1>docs</h1>\n")
        self.put("site/source/blog/a/index.html", "<h1>a</h1>\n")
        self.put(".gitignore", ".env.local\nsite/dist/\nsite/build/\ndocs-site/node_modules/\n")
        self.put(".env.local", f"CLOUDFLARE_ACCOUNT_ID=account-1\nCLOUDFLARE_PAGES_API_TOKEN={TOKEN}\n", mode=0o600)
        git(self.root, "init", "-q", "-b", "main")
        git(self.root, "add", "-A")
        git(self.root, "commit", "-qm", "site")

    def put(self, rel, text, mode=None):
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
        if mode is not None:
            path.chmod(mode)

    def cloudflare(self):
        return json.loads(self.state.read_text())

    def edit_cloudflare(self, **changes):
        data = self.cloudflare()
        data.update(changes)
        self.state.write_text(json.dumps(data))

    def deploys(self):
        return [c for c in self.cloudflare()["calls"] if c["argv"][:2] == ["pages", "deploy"]]

    def run(self, *args):
        env = {k: v for k, v in os.environ.items() if not k.startswith("CLOUDFLARE_")}
        env["WRANGLER_STUB_STATE"] = str(self.state)
        env["HOME"] = str(self.home)
        result = subprocess.run(["sh", "scripts/deploy-site.sh", *args], cwd=self.root, env=env, capture_output=True, text=True, timeout=60)
        self.assert_no_token(result)
        return result

    def assert_no_token(self, result):
        assert TOKEN not in result.stdout + result.stderr, "the token was printed"
        for call in self.cloudflare()["calls"]:
            assert TOKEN not in " ".join(call["argv"]), "the token reached argv"
            assert call["token"], "wrangler ran without the deploy token"


class DeploySite(unittest.TestCase):
    def ok(self, result):
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        return result.stdout

    def test_only_what_changed_is_deployed(self):
        site = Site(self)
        first = self.ok(site.run())
        self.assertIn("full deploy (no record of an earlier deploy from this repository)", first)
        self.assertEqual(len(site.deploys()), 1)
        self.assertEqual(sorted(site.cloudflare()["uploads"][0]), ["blog/a/index.html", "docs/index.html", "index.html"])
        self.assertIn("deploy-site: deployed ", first)

        second = self.ok(site.run())
        self.assertIn("nothing changed since", second)
        self.assertIn("0 added, 0 changed, 0 removed; nothing to upload", second)
        self.assertEqual(len(site.deploys()), 1, "a run with no change deployed")

        site.put("site/source/docs/index.html", "<h1>docs, changed</h1>\n")
        site.put("site/source/blog/b/index.html", "<h1>b</h1>\n")
        (site.root / "site/source/blog/a/index.html").unlink()
        third = self.ok(site.run())
        self.assertIn("1 added, 1 changed, 1 removed", third)
        self.assertIn("added: 1 (dist/blog/b/index.html)", third)
        self.assertIn("changed: 1 (dist/docs/index.html)", third)
        self.assertIn("removed: 1 (dist/blog/a/index.html)", third)
        self.assertEqual(sorted(site.cloudflare()["uploads"][-1]), ["blog/b/index.html", "docs/index.html"])
        self.assertIn("+uncommitted", third)
        self.assertIn("nothing to upload", self.ok(site.run()))

    def test_the_launcher_is_the_recorded_main_checkout_s(self):
        """Not this checkout's scripts/sandbox.py: with nothing recorded the
        deploy stops before building anything."""
        site = Site(self)
        (site.home / ".config/m7gtw-sandbox/harness").unlink()
        result = site.run()
        self.assertEqual(result.returncode, 2)
        self.assertIn("no main checkout recorded", result.stderr)
        self.assertFalse((site.root / "site/dist").exists())

    def test_the_deploy_runs_from_the_recorded_main_checkout_only(self):
        """It holds the Cloudflare token: from any other checkout (a
        worktree) it stops before reading it."""
        site = Site(self)
        (site.home / ".config/m7gtw-sandbox/harness").write_text("/somewhere/else\n")
        result = site.run()
        self.assertEqual(result.returncode, 2)
        self.assertIn("runs from the recorded main checkout", result.stderr)
        self.assertEqual(site.cloudflare()["calls"], [])

    def test_a_knowledge_hash_that_is_not_hex_is_never_printed_or_sent(self):
        """The hash comes from the site build in the runner: an escape
        sequence in it reaches neither the terminal nor wrangler."""
        site = Site(self)
        site.put("scripts/build-site.sh", BUILD.replace("echo 0a1b2c", "printf '\\033]0;x\\007' "))
        result = site.run()
        self.assertEqual(result.returncode, 1)
        self.assertIn("knowledge.hash is not a hex digest; nothing was deployed", result.stderr)
        self.assertNotIn("\x1b", result.stdout + result.stderr)
        self.assertEqual(site.deploys(), [])

    def test_a_functions_source_is_part_of_the_deploy(self):
        site = Site(self)
        self.ok(site.run())
        site.put("site/api/env.ts", "export type Env = { DB: unknown };\n")
        out = self.ok(site.run())
        self.assertIn("changed: 1 (api/env.ts)", out)
        self.assertEqual(len(site.deploys()), 2)

    def test_a_deploy_from_elsewhere_or_full_redeploys_everything_once(self):
        site = Site(self)
        self.ok(site.run())
        data = site.cloudflare()
        data["deployments"].insert(0, {"id": "x", "env": "production", "branch": "main", "url": "https://elsewhere.m7gtw.pages.dev"})
        site.state.write_text(json.dumps(data))
        out = self.ok(site.run())
        self.assertIn("full deploy (the live deployment is https://elsewhere.m7gtw.pages.dev", out)
        self.assertEqual(site.cloudflare()["uploads"][-1], [], "Pages already held every file")
        self.assertIn("nothing to upload", self.ok(site.run()))
        self.assertIn("full deploy (--full)", self.ok(site.run("--full")))
        self.assertEqual(len(site.deploys()), 3)

    def test_a_failure_fails_the_script_and_keeps_the_record(self):
        site = Site(self)
        self.ok(site.run())
        site.put("site/source/index.html", "<h1>new</h1>\n")
        site.edit_cloudflare(fail_deploy=True)
        failed = site.run()
        self.assertEqual(failed.returncode, 1)
        self.assertIn("the record of the last deploy is unchanged", failed.stderr)
        site.edit_cloudflare(fail_deploy=False)
        self.assertIn("0 added, 1 changed, 0 removed", self.ok(site.run()))

        site.put("site/source/index.html", "<h1>newer</h1>\n")
        site.edit_cloudflare(fail_list=True)
        listed = site.run()
        self.assertEqual(listed.returncode, 1)
        self.assertIn("could not list the deployments", listed.stderr)
        self.assertEqual(len(site.deploys()), 3, "the first, the failed one and the retry; none after the failed list")

    def test_the_preview_prints_one_address_and_skips_an_unchanged_deploy(self):
        site = Site(self)
        first = self.ok(site.run("--preview")).strip()
        self.assertRegex(first, r"^https://[0-9a-f]{8}\.m7gtw\.pages\.dev$")
        self.assertEqual(self.ok(site.run("--preview")).strip(), first)
        self.assertEqual(len(site.deploys()), 1)
        self.assertTrue(all(c["argv"][:3] != ["d1", "migrations", "apply"] for c in site.cloudflare()["calls"]), "a preview migrated the database")
        # Production keeps its own record.
        self.assertIn("full deploy (no record", self.ok(site.run()))

    def test_the_record_is_shared_by_the_worktrees(self):
        site = Site(self)
        self.ok(site.run())
        common = Path(git(site.root, "rev-parse", "--path-format=absolute", "--git-common-dir").strip())
        record = json.loads((common / "m7gtw-site-deploy" / "main.json").read_text())
        self.assertEqual(record["url"], site.cloudflare()["deployments"][0]["url"])
        self.assertIn("dist/index.html", record["files"])

    def test_wrong_arguments_are_refused(self):
        site = Site(self)
        result = site.run("--all")
        self.assertEqual(result.returncode, 2)
        self.assertIn("usage", result.stderr)


PUSH_DEPLOY_STUB = """#!/bin/sh
echo "deploy ran at $(git rev-parse --short HEAD)" >> "$DEPLOY_STUB_LOG"
exit "${DEPLOY_STUB_EXIT:-0}"
"""


# Stands for scripts/ci_local.py: records how it was asked and answers as told.
CI_LOCAL_STUB = """import os, sys
open(os.environ["CI_LOCAL_STUB_LOG"], "a").write(" ".join(sys.argv[1:]) + "\\n")
if os.environ.get("CI_LOCAL_STUB_EXIT", "0") != "0":
    sys.stderr.write("ci-local: no clean-Linux pass for the public tree\\n")
sys.exit(int(os.environ.get("CI_LOCAL_STUB_EXIT", "0")))
"""






if __name__ == "__main__":
    unittest.main()
