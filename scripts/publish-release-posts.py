#!/usr/bin/env python3
"""Publish the posts of the features a release ships, and its release post.

  scripts/publish-release-posts.py <version>   e.g. 0.0.2

Run by the release skill (skills/release/SKILL.md) once the release is out
and verified. The version's sections of the private CHANGELOG.md (its own and
its release candidates') link the posts of the features it ships
(scripts/release_content.py). The blog is in English only. For each of those posts:

  - a draft gets `draft: false` and the release's date as its `date` (the
    day readers first see it);
  - the post gains a closing line linking the release page,
    https://github.com/m7gtw/gateway/releases/tag/v<version>, unless it
    already links it.

Then the release post, `m7gtw-<x-y-z>` (category release, the version, the
date of the change log's heading), is written, or the list under its "What
it ships" heading is brought up to date, down to the next `## ` heading;
text a writer added elsewhere is kept. Idempotent: a second run changes
nothing and says so. scripts/check-release-content.py then holds the result
in every gate. Static: reads and writes files, runs nothing.
"""
import re
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_content as rc  # noqa: E402

SHIPPED = "Shipped in [m7gtw {version}]({link})."
HEADING = "## What it ships"
DESCRIPTION = (
    "What m7gtw {version} ships: fixes and improvements, with the signed image and Helm chart of the release.",
    "What m7gtw {version} ships: one new feature, with its post, and the signed image and Helm chart of the release.",
    "What m7gtw {version} ships: {n} new features, each with its post, and the signed image and Helm chart of the release.",
)
LEAD = "m7gtw {version} is out. The image and the Helm chart are published and signed; the [release page]({link}) has the digests and how to verify them."
NONE = "No new feature: fixes and improvements, listed on the release page."
CLOSING = "## Upgrade\n\nThe [Quickstart](https://m7gtw.com/docs/start/quickstart/) installs this version; the release page lists every change."


def set_front(text, key, value):
    """Sets a top-level front matter key, adding it before the closing ---."""
    match = rc.FRONT.match(text)
    if match is None:
        raise SystemExit("publish-release-posts: a post without a front matter block (---, LF line endings); fix it, nothing more was written")
    block = match.group(1)
    line = re.compile(rf"^{key}:.*$", re.M)
    block = line.sub(f"{key}: {value}", block, count=1) if line.search(block) else block + f"\n{key}: {value}"
    return f"---\n{block}\n---\n" + text[match.end():]


def publish_feature(root, post, version, date):
    """The changes made to one feature post, as short phrases."""
    path = root / post.rel
    text = path.read_text(encoding="utf-8").replace("\r\n", "\n")
    done = []
    if post.draft:
        text = set_front(set_front(text, "draft", "false"), "date", date)
        done.append("published")
    link = rc.release_link(version)
    if not rc.links_release(text, version):
        text = text.rstrip("\n") + "\n\n" + SHIPPED.format(version=version, link=link) + "\n"
        done.append("release link")
    if done:
        path.write_text(text, encoding="utf-8")
    return done


def release_block(features):
    lines = [HEADING, ""]
    if not features:
        lines.append(NONE)
    for post in features:
        title = post.front.get("title", post.slug)
        lines.append(f"- [{title}](https://m7gtw.com/blog/{post.slug}/): {post.front.get('description', '').strip()}")
    return "\n".join(lines)


def release_post(root, version, date, features):
    """'created', 'updated' or None."""
    path = root / rc.BLOG / "en" / f"{rc.release_slug(version)}.md"
    block = release_block(features)
    link = rc.release_link(version)
    if path.is_file():
        text = path.read_text(encoding="utf-8")
        start = text.find("\n" + HEADING + "\n")
        if start < 0:
            raise SystemExit(f"publish-release-posts: {path.relative_to(root)} has no {HEADING!r} heading; put it back above the list")
        end = text.find("\n## ", start + 1)
        new = text[:start + 1] + block + "\n" + (text[end:] if end >= 0 else "")
        new = set_front(new, "draft", "false") if re.search(r"^draft: true$", new, re.M) else new
        if new == text:
            return None
        path.write_text(new, encoding="utf-8")
        return "updated"
    n = len(features)
    front = [
        "---",
        f'title: "m7gtw {version}"',
        f'description: "{DESCRIPTION[min(n, 2)].format(version=version, n=n)}"',
        f"date: {date}",
        "author: team",
        "category: release",
        f'version: "{version}"',
        "tags: [deploy]",
        "docs:",
        "  - title: Quickstart",
        "    href: /docs/start/quickstart/",
        "  - title: Operations",
        "    href: /docs/operate/operations/",
        "draft: false",
        "---",
        "",
    ]
    body = [LEAD.format(version=version, link=link), "", block, "", CLOSING, ""]
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text("\n".join(front + body), encoding="utf-8")
    return "created"


def publish(root, version):
    if not rc.is_final(version):
        raise SystemExit(f"publish-release-posts: {version} is not a final version (x.y.z); a release candidate has no posts")
    private = rc.read_changelog(root, rc.PRIVATE_CHANGELOG)
    section = rc.find_section(private, version)
    if section is None or not section.date:
        raise SystemExit(f'publish-release-posts: {rc.PRIVATE_CHANGELOG} has no "## [{version}] - <date>" section')
    posts = rc.read_posts(root)
    slugs = list(dict.fromkeys(s for sec in rc.shipped_sections(private, version) for e in sec.entries for s in e.blog_slugs))
    found, problems = [], []
    for slug in slugs:
        post, missing = rc.feature_post(posts, slug)
        problems += missing
        if post:
            found.append(post)
    if problems:
        raise SystemExit("publish-release-posts: fix these first, nothing was written:\n  " + "\n  ".join(problems))
    report = []
    for post in found:
        done = publish_feature(root, post, version, section.date)
        if done:
            report.append(f"{post.rel}: {', '.join(done)}")
    posts = rc.read_posts(root)
    state = release_post(root, version, section.date, [posts[p.slug] for p in found])
    if state:
        report.append(f"{rc.BLOG}/en/{rc.release_slug(version)}.md: {state}")
    return len(found), report


def main(argv=None, root=rc.ROOT):
    argv = sys.argv[1:] if argv is None else argv
    if len(argv) != 1 or argv[0].startswith("-"):
        print("usage: scripts/publish-release-posts.py <version>", file=sys.stderr)
        return 2
    version = argv[0].removeprefix("v")
    n, report = publish(root, version)
    for line in report:
        print(f"publish-release-posts: {line}")
    print(f"publish-release-posts: {n} feature post(s) of {version}; {len(report)} file(s) changed" + ("" if report else ", nothing to do"))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
