#!/usr/bin/env python3
"""Select the prototype delivery work and resolve its immutable candidate."""
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import time

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
import pull_request_body as review

DOCS = ("docs/", "docs-site/", "site/", "release/notes/", ".github/ISSUE_TEMPLATE/")
DOC_FILES = {"CHANGELOG.md", "README.md", "RELEASED.md"}
VERSION = re.compile(r"v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)")
SHA = re.compile(r"[0-9a-f]{40}")
DIGEST = re.compile(r"sha256:[0-9a-f]{64}")


def git(*args):
    return subprocess.check_output(["git", *args], cwd=ROOT, text=True).strip()


def api(path, *, paged=False):
    endpoint = f"repos/{os.environ['GITHUB_REPOSITORY']}/{path}"
    flags = ["--paginate", "--slurp"] if paged else []
    return json.loads(subprocess.check_output(["gh", "api", *flags, endpoint], text=True))


def merged_pulls(head, merged, attempts=12, pause=5):
    """The pull requests of head. Right after main is fast-forwarded GitHub
    can take seconds to mark the pull request merged: a merge asks again,
    a bounded number of times, until one is."""
    for attempt in range(attempts if merged else 1):
        prs = [pr for page in api(f"commits/{head}/pulls?per_page=100", paged=True) for pr in page]
        if not merged or any(pr["base"]["ref"] == "main" and pr.get("merged_at") for pr in prs):
            return prs
        if attempt + 1 < attempts:
            time.sleep(pause)
    return prs


def release_version(head, *, merged):
    tags = [(tuple(map(int, match.groups())), tag)
            for tag in git("tag", "--list", "v*").splitlines() if (match := VERSION.fullmatch(tag))]
    if not tags:
        raise ValueError("no final vX.Y.Z tag to bump")
    _, latest = max(tags)
    if merged and git("rev-parse", f"refs/tags/{latest}^{{commit}}") == head:
        # A retry after the release created the tag can reuse that version.
        page = subprocess.run(["gh", "release", "view", latest, "--repo", os.environ["GITHUB_REPOSITORY"],
                               "--json", "isDraft", "--jq", ".isDraft"], capture_output=True, text=True)
        if page.returncode == 0:
            return latest[1:], page.stdout.strip() == "false"
        if "release not found" not in page.stderr.lower():
            raise ValueError(f"cannot determine whether {latest} has already been published")
        return latest[1:], False
    event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text(encoding="utf-8"))
    if not merged and "pull_request" in event:
        # Read live labels, even if this is a rerun of an old event.
        prs = [api(f"pulls/{int(event['pull_request']['number'])}")]
    else:
        prs = merged_pulls(head, merged)
    prs = [pr for pr in prs if pr["base"]["ref"] == "main"
           and (pr.get("merged_at") if merged else pr["head"]["sha"] == head)]
    exact_merges = [pr for pr in prs if pr.get("merge_commit_sha") == head]
    prs = exact_merges or prs
    if len(prs) > 1:
        raise ValueError(f"cannot identify one pull request for {head}")
    if merged and not prs:
        raise ValueError(f"GitHub did not report a merged pull request for {head}; cannot resolve its release labels")
    labels = {label["name"] for pr in prs for label in pr["labels"]}
    major, minor, patch = map(int, latest[1:].split("."))
    if "release:major" in labels:
        return f"{major + 1}.0.0", False
    if "release:minor" in labels:
        return f"{major}.{minor + 1}.0", False
    return f"{major}.{minor}.{patch + 1}", False


def artifacts_at(path):
    return [artifact for page in api(path, paged=True) for artifact in page["artifacts"]
            if not artifact["expired"]]


def matching_shards(artifacts, prefix):
    arches = ("amd64", "arm64")
    expected = {"checksums"} | {f"image-{arch}" for arch in arches} | {
        f"binaries-{goos}-{arch}" for goos in ("linux", "darwin", "windows") for arch in arches
    }
    matching = [(item["name"][len(prefix):], item) for item in artifacts
                if item["name"].startswith(prefix) and item["name"][len(prefix):] in expected]
    if len(matching) != len(expected) or {shard for shard, _ in matching} != expected:
        return None
    if any(not DIGEST.fullmatch(item.get("digest") or "") for _, item in matching):
        return None
    return {shard: {"id": int(item["id"]), "digest": item["digest"]} for shard, item in matching}


def delivery_runs(name, run_id):
    if run_id:
        if not re.fullmatch(r"[1-9][0-9]*", run_id):
            raise ValueError("run_id must be a positive GitHub Actions run ID")
        path = f"actions/runs/{run_id}/artifacts?name={name}&per_page=100"
    else:
        path = f"actions/artifacts?name={name}&per_page=100"

    artifacts = [artifact for artifact in artifacts_at(path) if artifact["name"] == name]
    seen = set()
    for artifact in sorted(artifacts, key=lambda item: item["id"], reverse=True):
        candidate_run = run_id or str(artifact["workflow_run"]["id"])
        if candidate_run in seen:
            continue
        seen.add(candidate_run)
        yield api(f"actions/runs/{candidate_run}"), int(artifact["id"])


def find_candidate(tree, version, run_id=""):
    tree_prefix = f"candidate-{tree}-"
    runs = delivery_runs(f"{tree_prefix}{version}-checksums", run_id)
    allowed_events = {"workflow_dispatch", "pull_request"}
    for run, checksums_id in runs:
        if (run["path"].partition("@")[0] != ".github/workflows/pipeline.yml"
                or run["conclusion"] != "success"
                or run["event"] not in allowed_events
                or (run.get("head_repository") or {}).get("full_name") != os.environ["GITHUB_REPOSITORY"]):
            continue
        revision = run["head_sha"]
        if not SHA.fullmatch(revision) or api(f"git/commits/{revision}")["tree"]["sha"] != tree:
            continue
        candidate_run = run["id"]
        # Resolve the entire set in this run so a retry cannot mix builds from different runs.
        artifacts = artifacts_at(f"actions/runs/{candidate_run}/artifacts?per_page=100")
        downloads = matching_shards(artifacts, f"{tree_prefix}{version}-")
        if not downloads or (checksums_id is not None and downloads["checksums"]["id"] != checksums_id):
            continue
        return {"run_id": candidate_run, "revision": revision, "version": version, "artifacts": json.dumps(downloads)}
    scope = f" in pipeline run {run_id}" if run_id else ""
    raise ValueError(f"no successful pipeline.yml candidate for tree {tree}, version {version}{scope}. "
                     "Run the pipeline on a pull request whose head has this tree (up to date with main), then dispatch with its run_id.")


def main():
    mode, *args = sys.argv[1:]
    if mode == "find":
        output = find_candidate(*args)
    else:
        output = classify(mode, *args)
    with open(os.environ["GITHUB_OUTPUT"], "a", encoding="utf-8") as target:
        for key, value in output.items():
            print(f"{key}={value}", file=target)


def classify(mode, base):
    head = git("rev-parse", "HEAD")
    tree = git("rev-parse", "HEAD^{tree}")
    files = review.git_lines(ROOT, "diff", "--name-only", "--no-renames", "-z", base, head, "--")
    product = any(path not in DOC_FILES and not path.startswith(DOCS) for path in files)
    output = {"product": str(product).lower(), "tree": tree}
    if mode == "classify":
        # Read both policies so the merge cannot bypass approval by removing a path from the list.
        previous = git("show", f"{base}:scripts/sensitive-paths.txt")
        sensitive = review.touched(files, review.sensitive_patterns(previous) + review.read_patterns(ROOT))
        output.update(environment="release" if sensitive else "release-automatic")
    if product:
        version, published = release_version(head, merged=mode == "classify")
        output.update(version=version, published=str(published).lower())
    return output


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, review.NoVerdict, subprocess.CalledProcessError) as error:
        sys.exit(f"delivery: {error}")
