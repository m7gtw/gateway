#!/usr/bin/env python3
"""The GitHub release page of a tag. Standard library only.

The release workflow creates the page after its publish job, and the manual
github-release workflow re-creates one; both run this script with the
workflow's GITHUB_TOKEN, so the page's author is the Actions bot, never a
person's account.

  check --tag vX.Y.Z[-rc.N] [--final-only]
      Fails unless the tag is a release tag; prints the version. Nothing has
      to be written before a tag: the notes come from the change log.

  body --tag ... [--record release.json]
      Prints the page's body: the notes, then (with the publish job's record)
      the published digests: the image index, each
      platform manifest and the Helm chart; and, when the record lists the
      release's files (the binaries, the OpenAPI document, the SBOM and
      SHA256SUMS), each file with its SHA-256 and the commands that verify a
      download. The notes are, of the tagged tree: release/notes/<tag>.md
      when it exists (the releases before notes came from the change log),
      else CHANGELOG.md's "## [X.Y.Z]" section when one was written, else its
      [Unreleased] section, what the tagged commit says is new.

  create --tag ... [--record release.json] [--record-sha256 HEX]
         [--assets DIR] [--final-only] [--repo OWNER/NAME]
      Refuses when a release of the tag already exists, then runs
      `gh release create <tag> --verify-tag` (the tag must already exist on
      GitHub) with the title "m7gtw <version>" and the body above. A final
      version is marked latest; a release candidate is a pre-release and
      never latest. gh reads GH_TOKEN. A record that lists files needs
      --assets, the directory that holds exactly those files with those
      digests; they are attached in the same call, so the release is
      published with its files or not at all. --record-sha256 is the
      record's SHA-256 as the publish job stated it in a job output: a
      record that differs is refused before it is read.
"""
import argparse
import hashlib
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
SHA256 = re.compile(r"^[0-9a-f]{64}$")
ASSET = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*$")
SIGNATURE = ".sigstore.json"
SUMS = "SHA256SUMS"
ISSUER = "https://token.actions.githubusercontent.com"
INSTALL = "https://m7gtw.com/docs/start/install-binary/"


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


def changelog_section(text, heading):
    """The body of the change log section whose heading starts with
    heading ("## [Unreleased]", "## [1.2.3]"), up to the next "## [", or
    None when there is no such section."""
    match = re.search(r"(?m)^" + re.escape(heading) + r"(?: - [0-9]{4}-[0-9]{2}-[0-9]{2})?\s*$", text)
    if not match:
        return None
    rest = text[match.end():]
    end = re.search(r"(?m)^## \[", rest)
    return (rest[:end.start()] if end else rest).strip()


def notes(root, tag):
    """The release's notes, from the tagged tree (see body above)."""
    version = version_of(tag)
    path = notes_path(root, tag)
    if path.is_file() and path.read_text(encoding="utf-8").strip():
        return path.read_text(encoding="utf-8")
    changelog = Path(root) / "CHANGELOG.md"
    text = changelog.read_text(encoding="utf-8") if changelog.is_file() else ""
    for heading in (f"## [{version}]", "## [Unreleased]"):
        section = changelog_section(text, heading)
        if section:
            return section + "\n"
    return "No change is recorded in CHANGELOG.md for this release.\n"


def check(root, tag, final_only=False):
    return version_of(tag, final_only)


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


def asset_list(record):
    """The files the record lists, or None for a record without files (a
    release made before the binaries were attached)."""
    try:
        data = json.loads(Path(record).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        raise Refused(f"{record}: not a release record") from None
    if not isinstance(data, dict) or "assets" not in data:
        return None
    try:
        assets = data["assets"]
        files = [(f["name"], f["sha256"], f["size"]) for f in assets["files"]]
        signed = assets["signed"]
        identity = assets["certificate_identity"] if signed else ""
    except (KeyError, TypeError):
        raise Refused(f"{record}: the release files are not listed with name, sha256 and size") from None
    names = [name for name, _, _ in files]
    if (not files or signed not in (True, False) or len(set(names)) != len(names) or SUMS not in names
            or any(not isinstance(name, str) or not ASSET.fullmatch(name) or not SHA256.fullmatch(str(digest))
                   or not isinstance(size, int) or isinstance(size, bool) or size <= 0
                   for name, digest, size in files)):
        raise Refused(f"{record}: a release file's name, digest or size is missing or malformed")
    if signed != any(name.endswith(SIGNATURE) for name in names) or signed != (SUMS + SIGNATURE in names):
        raise Refused(f"{record}: the record and the files disagree on whether the release is signed")
    # Accept historical tag identities when rendering old release records.
    if signed and not re.fullmatch(r"https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/\.github/workflows/"
                                   r"(?:release\.yml@refs/tags/v[0-9A-Za-z.-]+|deliver\.yml@refs/heads/main)", str(identity)):
        raise Refused(f"{record}: the signing identity is neither a tag release nor delivery on main")
    return {"files": sorted(files), "signed": signed, "identity": identity}


def downloads(assets, repo):
    """The download section of the body: each file with its SHA-256, and the
    commands that verify a download."""
    listed = [(name, digest) for name, digest, _ in assets["files"] if not name.endswith(SIGNATURE)]
    example = next((name for name, _ in listed if name.endswith("-linux-amd64.tar.gz")), listed[0][0])
    lines = ["", "## Downloads", "",
             "The gateway as one executable with the console embedded, for Linux, macOS and Windows on amd64 and "
             f"arm64. It needs a PostgreSQL you provide: see [install from a release binary]({INSTALL}).", "",
             "| File | SHA-256 |", "| --- | --- |"]
    lines += [f"| `{name}` | `{digest}` |" for name, digest in listed]
    lines += ["", "Verify a download before running it, from the directory that holds it and `SHA256SUMS`:", "",
              "```sh", "sha256sum --check --ignore-missing SHA256SUMS   # macOS: shasum -a 256 --check --ignore-missing SHA256SUMS"]
    if assets["signed"]:
        lines += [f"cosign verify-blob --bundle {SUMS}{SIGNATURE} \\",
                  f"  --certificate-identity {assets['identity']} \\",
                  f"  --certificate-oidc-issuer {ISSUER} {SUMS}"]
        if repo:
            workflow, source_ref = assets["identity"].removeprefix("https://github.com/").split("@")
            lines.append(f"gh attestation verify {example} --repo {repo}"
                         f" --signer-workflow {workflow} --source-ref {source_ref}")
        lines += ["```", "",
                  f"`{SUMS}` and each archive are signed keyless by the workflow identity above "
                  f"(`<file>{SIGNATURE}`, cosign 3 or later), and every listed file has a build provenance "
                  "attestation."]
    else:
        lines += ["```", "", "This release's files are not signed."]
    return "\n".join(lines) + "\n"


def check_assets(assets, directory):
    """The paths to attach: the directory holds exactly the record's files."""
    directory = Path(directory)
    wanted = {name: (digest, size) for name, digest, size in assets["files"]}
    try:
        present = {p.name for p in directory.iterdir()}
    except OSError:
        raise Refused(f"{directory}: no such directory of release files") from None
    if present != set(wanted):
        raise Refused("the release files differ from the record: "
                      + ", ".join(sorted(present ^ set(wanted))))
    for name, (digest, size) in sorted(wanted.items()):
        path = directory / name
        if path.is_symlink() or not path.is_file() or path.stat().st_size != size:
            raise Refused(f"{name} is not the recorded file")
        found = hashlib.sha256()
        with open(path, "rb") as handle:
            for block in iter(lambda: handle.read(1 << 20), b""):
                found.update(block)
        if found.hexdigest() != digest:
            raise Refused(f"{name} differs from the digest in the record")
    return [str(directory / name) for name in sorted(wanted)]


def new_entries(section, previous):
    """The entries of section (an [Unreleased] body) that previous (the same
    section at the last release) does not hold, under their ### headings.
    A merge releases at once, so [Unreleased] keeps what earlier releases
    published; each release states only what it added."""
    seen = set()
    for item in _items(previous or ""):
        seen.add(item)
    out, heading = [], None
    for line in _items(section or "", headings=True):
        if line.startswith("### "):
            heading = line
        elif line not in seen:
            if heading:
                out += ["", heading, ""] if out else [heading, ""]
                heading = None
            out.append(line)
    return "\n".join(out).strip()


def _items(text, headings=False):
    """The bullet items of a change log body (each with its continuation
    lines), and with headings its ### headings, in order."""
    items, current = [], None
    for line in text.splitlines():
        if line.startswith("- ") or line.startswith("#") or not line.strip():
            if current is not None:
                items.append("\n".join(current))
                current = None
            if line.startswith("### ") and headings:
                items.append(line)
            elif line.startswith("- "):
                current = [line]
        elif current is not None:
            current.append(line)
    if current is not None:
        items.append("\n".join(current))
    return items


def body(root, tag, record=None, repo=None, unreleased=False, previous=None):
    if unreleased:
        section = changelog_section((Path(root) / "CHANGELOG.md").read_text(encoding="utf-8"), "## [Unreleased]")
        if previous is not None:
            section = new_entries(section, changelog_section(previous, "## [Unreleased]"))
        text = (section or "No change is recorded in CHANGELOG.md for this release.") + "\n"
    else:
        text = notes(root, tag)
    if record is None:
        return text
    text = text + ("" if text.endswith("\n") else "\n") + digests(record)
    assets = asset_list(record)
    return text + (downloads(assets, repo) if assets else "")


def gh(args, env):
    # Long enough for the upload of the release's files (about 135 MB).
    # Leave time for verification and GitHub API calls in the 10-minute delivery job.
    try:
        return subprocess.run(["gh", *args], capture_output=True, text=True, env=env, timeout=450)
    except subprocess.TimeoutExpired:
        raise Refused(f"gh {args[0]} timed out") from None


def create(root, tag, record=None, final_only=False, repo=None, assets_dir=None, record_sha256=None, target=None,
           previous=None):
    version = check(root, tag, final_only)
    if record_sha256 is not None:
        if record is None:
            raise Refused("--record-sha256 needs --record")
        try:
            found = hashlib.sha256(Path(record).read_bytes()).hexdigest()
        except OSError:
            found = None
        if not SHA256.fullmatch(record_sha256) or found != record_sha256:
            raise Refused(f"{record} differs from the digest the publish job stated")
    repo = repo or os.environ.get("GITHUB_REPOSITORY", "")
    if not re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", repo):
        raise Refused("no repository: pass --repo OWNER/NAME or set GITHUB_REPOSITORY")
    if target is not None:
        if not re.fullmatch(r"[0-9a-f]{40}", target):
            raise Refused("--target must be a full commit SHA")
        existing = gh(["api", f"repos/{repo}/git/ref/tags/{tag}", "--jq", ".object.sha"], dict(os.environ))
        if existing.returncode == 0:
            resolved = gh(["api", f"repos/{repo}/commits/{tag}", "--jq", ".sha"], dict(os.environ))
            if resolved.returncode or resolved.stdout.strip() != target:
                raise Refused(f"{tag} already names a different commit or cannot be resolved")
        elif "HTTP 404" not in existing.stderr:
            raise Refused(f"cannot tell whether {tag} already exists")
    text = body(root, tag, record, repo, unreleased=target is not None, previous=previous)
    assets = asset_list(record) if record is not None else None
    if (assets is None) != (assets_dir is None):
        raise Refused("the record's release files and --assets go together: a release is published with "
                      "every file its record lists, or with none")
    files = check_assets(assets, assets_dir) if assets else []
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
        target_flags = ["--target", target] if target is not None else ["--verify-tag"]
        made = gh(["release", "create", tag, "--repo", repo, *target_flags, "--title", f"m7gtw {version}",
                   "--notes-file", str(notes), *flags, *files], env)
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
        if name != "check":
            p.add_argument("--repo")
        if name == "create":
            p.add_argument("--assets", type=Path)
            p.add_argument("--record-sha256")
            p.add_argument("--target", help="create the tag at this commit and use the Unreleased changelog section")
            p.add_argument("--since-changelog", type=Path,
                           help="CHANGELOG.md at the previous release: with --target, only the entries added since")
    args = parser.parse_args(argv)
    try:
        if args.command == "check":
            print(check(args.root, args.tag, args.final_only))
        elif args.command == "body":
            check(args.root, args.tag)
            sys.stdout.write(body(args.root, args.tag, args.record, args.repo or os.environ.get("GITHUB_REPOSITORY")))
        else:
            previous = args.since_changelog.read_text(encoding="utf-8") if args.since_changelog else None
            print(create(args.root, args.tag, args.record, args.final_only, args.repo, args.assets, args.record_sha256,
                         target=args.target, previous=previous))
    except Refused as error:
        print(f"github-release: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
