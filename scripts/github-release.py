#!/usr/bin/env python3
"""The GitHub release page of a tag. Standard library only.

The release workflow creates the page after its publish job, and the manual
github-release workflow re-creates one; both run this script with the
workflow's GITHUB_TOKEN, so the page's author is the Actions bot, never a
person's account.

  check --tag vX.Y.Z[-rc.N] [--final-only]
      Fails unless the tree holds the release's notes, release/notes/<tag>.md
      (not empty), and CHANGELOG.md has a "## [X.Y.Z]" entry. The tag
      workflow's version job runs it before anything is built. Prints the
      version.

  body --tag ... [--record release.json]
      Prints the page's body: the notes, byte for byte, then (with the
      publish job's record) the published digests: the image index, each
      platform manifest and the Helm chart.

  create --tag ... [--record release.json] [--final-only] [--repo OWNER/NAME]
      Refuses when a release of the tag already exists, then runs
      `gh release create <tag> --verify-tag` (the tag must already exist on
      GitHub) with the title "m7gtw <version>" and the body above. A final
      version is marked latest; a release candidate is a pre-release and
      never latest. gh reads GH_TOKEN.
"""
import argparse
import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
TAG = re.compile(r"^v([0-9]+\.[0-9]+\.[0-9]+)(-rc\.[1-9][0-9]*)?$")
DIGEST = re.compile(r"^sha256:[0-9a-f]{64}$")


class Refused(Exception):
    pass


def version_of(tag, final_only=False):
    match = TAG.fullmatch(tag or "")
    if not match:
        raise Refused(f"{tag!r} is not a release tag (vX.Y.Z or vX.Y.Z-rc.N)")
    if final_only and match.group(2):
        raise Refused(f"{tag} is a release candidate; only a final vX.Y.Z is accepted here")
    return match.group(1) + (match.group(2) or "")


def notes_path(root, tag):
    return Path(root) / "release/notes" / f"{tag}.md"


def check(root, tag, final_only=False):
    version = version_of(tag, final_only)
    notes = notes_path(root, tag)
    if not notes.is_file() or not notes.read_text(encoding="utf-8").strip():
        raise Refused(f"release/notes/{tag}.md is missing or empty: write the release notes before tagging")
    changelog = Path(root) / "CHANGELOG.md"
    text = changelog.read_text(encoding="utf-8") if changelog.is_file() else ""
    if not re.search(r"(?m)^## \[" + re.escape(version) + r"\](?: - [0-9]{4}-[0-9]{2}-[0-9]{2})?\s*$", text):
        raise Refused(f"CHANGELOG.md has no '## [{version}]' entry: close [Unreleased] before tagging")
    return version


def digests(record):
    """The digest section of the body, from the publish job's release.json."""
    try:
        data = json.loads(Path(record).read_text(encoding="utf-8"))
        index, platforms, chart = data["index_digest"], data["platforms"], data["chart"]
        rows = [("Image index", data["image"], index)]
        rows += [(name, data["image"], value["manifest_digest"]) for name, value in sorted(platforms.items())]
        rows.append(("Helm chart", chart["reference"], chart["digest"]))
    except (OSError, ValueError, KeyError, TypeError, AttributeError):
        raise Refused(f"{record}: not a release record with the image, platform and chart digests") from None
    if not platforms or any(not DIGEST.match(str(digest)) for _, _, digest in rows):
        raise Refused(f"{record}: a digest is missing or malformed")
    lines = ["", "## Digests", "", "| Item | Reference | Digest |", "| --- | --- | --- |"]
    lines += [f"| {item} | `{ref}` | `{digest}` |" for item, ref, digest in rows]
    return "\n".join(lines) + "\n"


def body(root, tag, record=None):
    notes = notes_path(root, tag).read_text(encoding="utf-8")
    if record is None:
        return notes
    return notes + ("" if notes.endswith("\n") else "\n") + digests(record)


def gh(args, env):
    return subprocess.run(["gh", *args], capture_output=True, text=True, env=env, timeout=120)


def create(root, tag, record=None, final_only=False, repo=None):
    version = check(root, tag, final_only)
    text = body(root, tag, record)
    repo = repo or os.environ.get("GITHUB_REPOSITORY", "")
    if not re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", repo):
        raise Refused("no repository: pass --repo OWNER/NAME or set GITHUB_REPOSITORY")
    env = dict(os.environ)
    seen = gh(["release", "view", tag, "--repo", repo, "--json", "tagName"], env)
    if seen.returncode == 0:
        raise Refused(f"a release of {tag} already exists in {repo}; delete it first to re-create it")
    if "release not found" not in (seen.stderr + seen.stdout).lower():
        raise Refused(f"cannot tell whether a release of {tag} exists: gh release view failed")
    flags = ["--latest"] if "-rc." not in tag else ["--prerelease", "--latest=false"]
    with tempfile.TemporaryDirectory(prefix="m7gtw-release-") as work:
        notes = Path(work) / "body.md"
        notes.write_text(text, encoding="utf-8")
        made = gh(["release", "create", tag, "--repo", repo, "--verify-tag", "--title", f"m7gtw {version}",
                   "--notes-file", str(notes), *flags], env)
    if made.returncode != 0:
        raise Refused(f"gh release create failed: {(made.stderr or made.stdout).strip()[:500]}")
    return made.stdout.strip()


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = parser.add_subparsers(dest="command", required=True)
    for name in ("check", "body", "create"):
        p = sub.add_parser(name)
        p.add_argument("--tag", required=True)
        p.add_argument("--root", type=Path, default=ROOT)
        if name != "check":
            p.add_argument("--record", type=Path)
        if name != "body":
            p.add_argument("--final-only", action="store_true")
        if name == "create":
            p.add_argument("--repo")
    args = parser.parse_args(argv)
    try:
        if args.command == "check":
            print(check(args.root, args.tag, args.final_only))
        elif args.command == "body":
            check(args.root, args.tag)
            sys.stdout.write(body(args.root, args.tag, args.record))
        else:
            print(create(args.root, args.tag, args.record, args.final_only, args.repo))
    except Refused as error:
        print(f"github-release: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
