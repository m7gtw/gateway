#!/usr/bin/env python3
"""Docs and blog never lag a release.

A release goes out, its docs are current and checked, and its features reach
the blog, without anyone having to remember it. This check holds the parts a
machine can decide. Static and offline apart from
`git diff` against the last release's commit; well under a second.

  scripts/check-release-content.py                  the fast gate
  scripts/check-release-content.py --release-gate   the release gate: also the
                                                    declared version's section
  scripts/check-release-content.py --fix            drop the unlinked twin
                                                    of an unreleased entry
  scripts/check-release-content.py --record-baseline
                                                    after a release: record its
                                                    version, commit and flags

What it checks, in the sections not yet released (`[Unreleased]`, and a
version section closed above the last recorded release) of CHANGELOG.md and,
in the development repository, of the public one its export writes (kept
apart there), plus the public one's newest version; a tree with one change
log checks it once:

  docs   every user-facing entry (`Added` and `Changed`, apart from those
         marked `**...** (contributors)` in the private file) links
         a page of the docs, `https://m7gtw.com/docs/<page>/`, that exists,
         with the heading its anchor names; in an unreleased section, one of
         the pages it links changed since the last release's commit
  posts  every private `Added` entry that is user-facing links its post,
         `https://m7gtw.com/blog/<slug>/`, which exists (the blog is in
         English only). Every catalog flag the
         last release did not have is named, in backticks, by an entry of an
         unreleased section that links a post. Under --release-gate the posts
         of the declared version also hold no scaffold text.
  shipped
         the last recorded release (scripts/release-content-baseline.json)
         has published every post its sections link (draft: false, with the
         link to its release page) and its release post (category release)
         links each of them.
         scripts/publish-release-posts.py does all of that.
  twins  no unreleased entry is the same as another one of its section apart
         from the trailing `([docs](...), [post](...))` links: a merge kept
         both, and the one without links is the stale copy. --fix drops it.
  front matter
         every post of the blog, drafts included, uses only what the landing's
         content schema allows (site/landing/src/blog/schema.ts): its tags
         from src/blog/taxonomy.ts (one to four, none repeated), its author
         from src/content/authors.json, and `docs` links that are pages of
         the docs, with the heading their anchor names. The landing's build
         refuses the first two only in the unit stage, after the console
         build; here they fail in about a second, in scripts/quality-gate.sh
         pre.

The release before these checks, 0.0.1, is not checked: see
release_content.GRANDFATHERED_RELEASE. An entry no check should apply to
sits in EXCEPTIONS with the statement of why; an exception that no longer
matches a problem fails, so the list cannot rot.
scripts/test_check_release_content.py proves each check fails and passes.
"""
import argparse
import json
from pathlib import Path
import re
import subprocess
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_content as rc  # noqa: E402

# (changelog, the first 60 characters of the entry, statement of why).
EXCEPTIONS = []

# The links an entry ends with: "([docs](...))", "([docs](...), [post](...))".
TRAILING_LINKS = re.compile(r"\s*\((?:\[(?:docs|post)\]\([^)\s]+\)(?:,\s*|\s+and\s+)?)+\)\s*\.?\s*$")
TAXONOMY = "site/landing/src/blog/taxonomy.ts"
AUTHORS = "site/landing/src/content/authors.json"
# src/blog/schema.ts: docs[].href.
DOCS_HREF = re.compile(r"^/docs/[^\s\"<>]*$")
MAX_TAGS = 4


def bare(entry):
    """The entry without its trailing docs and post links."""
    return TRAILING_LINKS.sub("", entry.text).rstrip(" .")


def twins(sections):
    """[(entry kept, unlinked twin)] of the given sections."""
    found = []
    for section in sections:
        groups = {}
        for entry in section.entries:
            groups.setdefault((entry.category, bare(entry)), []).append(entry)
        for group in groups.values():
            linked = [e for e in group if TRAILING_LINKS.search(e.text)]
            if linked:
                found += [(linked[0], e) for e in group if not TRAILING_LINKS.search(e.text)]
    return found


def check_twins(label, sections):
    return [f"{label}:{twin.line} [{twin.section}] {twin.head()}: the same entry as line {kept.line} without its links "
            "(a merge kept both). Fix: python3 scripts/check-release-content.py --fix drops the unlinked twin"
            for kept, twin in twins(sections)]


def entry_lines(lines, start):
    """The 0-based line numbers of the entry that starts at line `start`
    (1-based), as rc.parse_changelog reads it."""
    out = [start - 1]
    for index in range(start, len(lines)):
        line = lines[index]
        if not line.strip() or line.startswith(("#", "[")) or rc.ITEM.match(line):
            break
        out.append(index)
    return out


def fix_twins(root):
    """Drop every unreleased entry's unlinked twin; returns what it dropped."""
    baseline = rc.read_baseline(root)
    dropped = []
    for rel in dict.fromkeys((rc.PRIVATE_CHANGELOG, rc.public_changelog(root))):
        path = root / rel
        if not path.is_file():
            continue
        text = path.read_text(encoding="utf-8")
        sections = rc.parse_changelog(text)
        found = twins(unreleased(sections, baseline["version"]))
        if not found:
            continue
        lines = text.split("\n")
        gone = set()
        for _kept, twin in found:
            gone.update(entry_lines(lines, twin.line))
            dropped.append(f"{rel}:{twin.line} {twin.head()}")
        path.write_text("\n".join(line for index, line in enumerate(lines) if index not in gone), encoding="utf-8")
    return dropped


def front_lists(text):
    """(tags, docs hrefs) of a post's front matter: tags inline ("[a, b]")
    or as a block of "- a"; the href of every item of the docs block."""
    match = rc.FRONT.match(text.replace("\r\n", "\n"))
    tags, hrefs, key = [], [], None
    for line in (match.group(1).splitlines() if match else []):
        top = re.match(r"^([A-Za-z]+):\s*(.*)$", line)
        if top:
            key, value = top.group(1), top.group(2).strip()
            if key == "tags" and value.startswith("["):
                tags += [t.strip().strip("'\"") for t in value.strip("[]").split(",") if t.strip()]
            continue
        item = line.strip()
        if key == "tags" and item.startswith("- "):
            tags.append(item[2:].strip().strip("'\""))
        elif key == "docs":
            href = re.match(r"^(?:- )?href:\s*(.+)$", item)
            if href:
                hrefs.append(href.group(1).strip().strip("'\""))
    return tags, hrefs


def closed_lists(root):
    """(tags, authors) the landing's content schema allows."""
    taxonomy = (root / TAXONOMY).read_text(encoding="utf-8")
    block = re.search(r"export const TAGS[^{]*\{(.*?)\n\};", taxonomy, re.S)
    tags = set(re.findall(r'^\s*"?([a-z0-9-]+)"?\s*:', block.group(1), re.M)) if block else set()
    authors = set(json.loads((root / AUTHORS).read_text(encoding="utf-8")))
    if not tags or not authors:
        raise ValueError("no tags or no authors found")
    return tags, authors


def check_front_matter(root, posts):
    try:
        known_tags, known_authors = closed_lists(root)
    except (OSError, ValueError) as error:
        # Fails closed: without the lists no post can be checked.
        return [f"{TAXONOMY}, {AUTHORS}: cannot read the blog's closed lists ({error})"]
    problems = []
    for post in posts.values():
        tags, hrefs = front_lists((root / post.rel).read_text(encoding="utf-8"))
        unknown = [t for t in tags if t not in known_tags]
        if unknown:
            problems.append(f"{post.rel}: tag(s) {', '.join(unknown)} not in {TAXONOMY}; the landing's build refuses them. "
                            f"Fix: use one of {', '.join(sorted(known_tags))}, or add the tag with its label there")
        if not 1 <= len(tags) <= MAX_TAGS or len(set(tags)) != len(tags):
            problems.append(f"{post.rel}: tags must be one to {MAX_TAGS}, none repeated (src/blog/schema.ts); it has {tags}")
        author = post.front.get("author", "").strip("'\"")
        if author not in known_authors:
            problems.append(f"{post.rel}: author {author!r} is not in {AUTHORS} ({', '.join(sorted(known_authors))})")
        for href in hrefs:
            if not DOCS_HREF.match(href):
                problems.append(f"{post.rel}: docs link {href!r} is not a /docs/ path (src/blog/schema.ts)")
                continue
            _page, problem = rc.docs_page(root, href[len("/docs/"):])
            if problem:
                problems.append(f"{post.rel}: its docs list {problem}")
    return problems


def unreleased(sections, baseline_version):
    """The sections above the last recorded release: [Unreleased] and any
    version closed but not yet recorded."""
    out = []
    for s in sections:
        if s.name == baseline_version:
            return out
        out.append(s)
    raise SystemExit(f"release content: the last recorded release {baseline_version} has no section in the change log")


def check_docs(root, label, entry, baseline, pending):
    problems, pages = [], []
    links = entry.docs_links
    if not links:
        return [f"{label}:{entry.line} [{entry.section}] {entry.head()}: link the docs page that explains it (https://m7gtw.com/docs/<page>/). Fix: end the entry with ([docs](https://m7gtw.com/docs/<page>/)), and with [post](https://m7gtw.com/blog/<slug>/) for a new feature or flag; or, when only people who change the code care, open it with **...** (contributors) after its task ID"]
    for link in links:
        page, problem = rc.docs_page(root, link)
        if problem:
            problems.append(f"{label}:{entry.line} [{entry.section}] {problem}")
        else:
            pages.append(page)
    if pending and pages and not problems and not any(rc.changed_since(root, baseline["commit"], p) for p in pages):
        problems.append(f"{label}:{entry.line} [{entry.section}] {entry.head()}: none of its docs pages changed since release {baseline['version']} "
                        f"({', '.join(sorted(set(pages)))}); update the page that explains the change")
    return problems


def check_post(posts, label, entry, ready):
    slugs = entry.blog_slugs
    if not slugs:
        return [f"{label}:{entry.line} [{entry.section}] {entry.head()}: a new feature links its post (https://m7gtw.com/blog/<slug>/)"]
    problems = []
    for slug in slugs:
        post, found = rc.feature_post(posts, slug)
        problems += [f"{label}:{entry.line} [{entry.section}] {p}" for p in found]
        if ready and post and any(t in post.body or t in post.front.get("description", "") for t in rc.SCAFFOLD_TEXT):
            problems.append(f"{label}:{entry.line} [{entry.section}] {post.rel} still holds the new-post scaffold's text")
    return problems


def check(root, release_gate=False, exceptions=EXCEPTIONS):
    """(problems, notes): problems fail the gate; notes say what was checked."""
    baseline = rc.read_baseline(root)
    problems, notes = [], []
    private = rc.read_changelog(root, rc.PRIVATE_CHANGELOG)
    public_rel = rc.public_changelog(root)
    # One change log (the public tree): its checks run once, as the private one's.
    single = public_rel == rc.PRIVATE_CHANGELOG
    public = private if single else rc.read_changelog(root, public_rel)
    posts = rc.read_posts(root)

    pending_private = unreleased(private, baseline["version"])
    pending_public = unreleased(public, baseline["version"]) if rc.find_section(public, baseline["version"]) else list(public)
    ready = set()
    if release_gate:
        version = rc.declared_version(root)
        if version == baseline["version"]:
            notes.append(f"release gate: the declared version {version} is the last recorded release; nothing more to check")
        else:
            if not rc.find_section(private, version):
                problems.append(f"{rc.PRIVATE_CHANGELOG}: no \"## [{version}] - <date>\" section for the declared version {version}; close [Unreleased] first")
            if not single and rc.is_final(version) and not rc.find_section(public, version):
                problems.append(f"{public_rel}: no \"## [{version}] - <date>\" section for the declared version {version}")
            ready = {s.name for s in rc.shipped_sections(private, version)}

    # docs: the unreleased sections of both files, and the public file's newest version.
    newest_public = next((s for s in public if s.name != "Unreleased"), None)
    for label, sections, user_facing in (
        (rc.PRIVATE_CHANGELOG, pending_private, lambda e: e.category in ("Added", "Changed") and not e.contributors),
        (public_rel, pending_public + ([newest_public] if newest_public and newest_public not in pending_public else []), lambda e: e.category in ("Added", "Changed")),
    )[:1 if single else 2]:
        for section in sections:
            pending = section in (pending_private if label == rc.PRIVATE_CHANGELOG else pending_public)
            for entry in section.entries:
                if user_facing(entry):
                    problems += check_docs(root, label, entry, baseline, pending)

    # twins a merge left: before the docs check, which also flags the unlinked one.
    problems += check_twins(rc.PRIVATE_CHANGELOG, pending_private) + ([] if single else check_twins(public_rel, pending_public))
    problems += check_front_matter(root, posts)
    # Every Breaking entry of the private [Unreleased] is in the public one.
    missing = [] if single else rc.missing_public_breaking((root / rc.PRIVATE_CHANGELOG).read_text(encoding="utf-8"),
                                                           (root / public_rel).read_text(encoding="utf-8"))
    if missing:
        problems.append(rc.missing_public_breaking_text(missing))

    # posts: the private file's unreleased Added entries, and the new flags.
    for section in pending_private:
        for entry in section.entries:
            if entry.category == "Added" and not entry.contributors:
                problems += check_post(posts, rc.PRIVATE_CHANGELOG, entry, section.name in ready)
    with_posts = [e for s in pending_private for e in s.entries if e.blog_slugs]
    new_flags = sorted(set(rc.catalog_flags(root)) - set(baseline["flags"]))
    for flag in new_flags:
        if not any(e.names(flag) for e in with_posts):
            problems.append(f"{rc.PRIVATE_CHANGELOG}: the new flag `{flag}` (not in release {baseline['version']}) is named by no unreleased entry that links its post")
    notes.append(f"{sum(len(s.entries) for s in pending_private)} unreleased private and {sum(len(s.entries) for s in pending_public)} unreleased public entries, "
                 f"{len(new_flags)} new flag(s) since {baseline['version']}")

    # shipped: the last recorded release published its posts.
    if baseline["version"] == rc.GRANDFATHERED_RELEASE:
        old = sum(len(s.entries) for s in private[len(pending_private):])
        notes.append(f"release {rc.GRANDFATHERED_RELEASE} and earlier ({old} private entries) predate these checks and are not checked (release_content.GRANDFATHERED_RELEASE)")
    else:
        problems += check_shipped(root, private, posts, baseline["version"])

    problems, stale = apply_exceptions(problems, exceptions)
    return problems + stale, notes


def check_shipped(root, private, posts, version):
    problems = []
    link = rc.release_link(version)
    slugs = list(dict.fromkeys(s for sec in rc.shipped_sections(private, version) for e in sec.entries for s in e.blog_slugs))
    found_posts = []
    for slug in slugs:
        post, found = rc.feature_post(posts, slug)
        problems += [f"release {version}: {p}" for p in found]
        if post is None:
            continue
        found_posts.append(post)
        if post.draft:
            problems.append(f"release {version}: {post.rel} is still a draft; run scripts/publish-release-posts.py {version}")
        elif not rc.links_release(post.body, version):
            problems.append(f"release {version}: {post.rel} does not link its release page {link}")
    release = next((p for p in posts.values() if p.front.get("category") == "release" and p.front.get("version") == version), None)
    if release is None:
        return problems + [f"release {version}: no release post (category: release, version: {version}); run scripts/publish-release-posts.py {version}"]
    if release.draft:
        problems.append(f"release {version}: the release post {release.rel} is still a draft")
    for post in found_posts:
        if f"https://m7gtw.com/blog/{post.slug}/" not in release.body:
            problems.append(f"release {version}: the release post {release.rel} does not link {post.rel}")
    return problems


def apply_exceptions(problems, exceptions):
    kept, used = [], set()
    for p in problems:
        hit = next((i for i, (label, head, _) in enumerate(exceptions) if p.startswith(label) and head in p), None)
        if hit is None:
            kept.append(p)
        else:
            used.add(hit)
    stale = [f"EXCEPTIONS: {label} {head!r} no longer matches a problem; remove it" for i, (label, head, _) in enumerate(exceptions) if i not in used]
    return kept, stale


def record_baseline(root):
    version = rc.declared_version(root)
    if not rc.is_final(version):
        raise SystemExit(f"release content: {version} is a release candidate; only a final release is recorded")
    commit = subprocess.run(["git", "rev-parse", "HEAD"], cwd=root, capture_output=True, text=True, check=True).stdout.strip()
    data = {"version": version, "commit": commit, "flags": rc.catalog_flags(root)}
    (root / rc.BASELINE).write_text(json.dumps(data, indent=1) + "\n", encoding="utf-8")
    print(f"release content: recorded release {version} at {commit[:12]} with {len(data['flags'])} flags in {rc.BASELINE}")


def main(argv=None, root=rc.ROOT):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--release-gate", action="store_true", help="also check the declared version's section and its posts")
    mode.add_argument("--record-baseline", action="store_true", help="record the declared final version, HEAD and the flags")
    mode.add_argument("--fix", action="store_true", help="drop the unlinked twin of an unreleased entry")
    args = parser.parse_args(argv)
    if args.fix:
        dropped = fix_twins(root)
        for line in dropped:
            print(f"release content: dropped the unlinked twin {line}")
        print(f"release content: {len(dropped)} unlinked twin(s) dropped")
        return 0
    if args.record_baseline:
        record_baseline(root)
        return 0
    problems, notes = check(root, release_gate=args.release_gate)
    for note in notes:
        print(f"release content: {note}")
    if problems:
        print(f"release content: {len(problems)} problem(s)", file=sys.stderr)
        for p in problems:
            print(f"  {p}", file=sys.stderr)
        return 1
    print("release content: OK")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
