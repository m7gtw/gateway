"""What a release ships, read from the change logs, the docs and the blog.

Shared by scripts/check-release-content.py (the gate's checks) and
scripts/publish-release-posts.py (the release flip). Static and offline: it
reads files and, for "changed since the last release", runs `git diff`.

The mapping from a feature to its post is CHANGELOG.md: an entry that ships
a feature links its post, `https://m7gtw.com/blog/<slug>/` (the blog is in
English only). A new catalog
flag is named, in backticks, by an entry that links a post. So the section of
a version lists the posts that version ships, and nothing else has to be
kept in step.
"""
from dataclasses import dataclass, field
import json
from pathlib import Path
import re
import subprocess
import unicodedata

ROOT = Path(__file__).resolve().parent.parent
PRIVATE_CHANGELOG = "CHANGELOG.md"
# The development repository keeps the public change log apart, for its
# export; a tree without that file (the public one) has one change log,
# CHANGELOG.md, which is both (public_changelog).
PUBLIC_CHANGELOG = "scripts/public-export/CHANGELOG.md"
BASELINE = "scripts/release-content-baseline.json"
DOCS_COPIES = "docs-site/src/content/docs"
BLOG = "site/landing/src/content/blog"
PACKAGE = "deploy/npx/package.json"
RELEASE_URL = "https://github.com/m7gtw/gateway/releases/tag/v{version}"

# The release before these checks existed. Its 484 private entries were
# written before an entry had to link its docs page and its post, and its
# posts were published by hand on 2026-12-05; no entry maps them. The checks
# print this boundary on every run, so it is never a silent exception.
GRANDFATHERED_RELEASE = "0.0.1"

DOCS_LINK = re.compile(r"https://m7gtw\.com/docs/([^\s)\"'>`\]]*)")
BLOG_LINK = re.compile(r"https://m7gtw\.com/blog/([a-z0-9]+(?:-[a-z0-9]+)*)/")
SECTION = re.compile(r"^## \[([^\]]+)\](?: - (\d{4}-\d{2}-\d{2}))?\s*$")
VERSION = re.compile(r"^\d+\.\d+\.\d+(?:-rc\.[1-9]\d*)?$")
# The marker opens the entry, after its tracker IDs if any: "<ID>: **...** (contributors)".
CONTRIBUTORS = re.compile(r"^(?:T\d+(?:\.\d+)*[a-z]?(?:,\s*T\d+(?:\.\d+)*[a-z]?)*:\s*)?\*\*[^*]+\*\*\s*\(contributors\)")
# A list item: "- " or "* ", at the margin or nested. Each one is an entry of
# its own, so a nested item never borrows its parent's links.
ITEM = re.compile(r"^\s*[-*] ")
# Starlight anchors (github-slugger): lower case, punctuation dropped,
# spaces to hyphens.
SLUG_KEEP = {"-", "_", " "}


@dataclass
class Entry:
    section: str
    category: str
    text: str
    line: int

    @property
    def contributors(self):
        """Marked `**...** (contributors)`: for people who change the
        gateway, not its users, so it needs no reader page or post."""
        return bool(CONTRIBUTORS.match(self.text))

    @property
    def docs_links(self):
        return DOCS_LINK.findall(self.text)

    @property
    def blog_slugs(self):
        return list(dict.fromkeys(BLOG_LINK.findall(self.text)))

    def names(self, word):
        return f"`{word}`" in self.text

    def head(self):
        return self.text[:90] + ("…" if len(self.text) > 90 else "")


@dataclass
class Section:
    name: str
    date: str | None
    line: int
    entries: list = field(default_factory=list)


def parse_changelog(text):
    """[Section] in file order (newest first), each with its list items and
    their Keep a Changelog category. An entry runs until the next item
    (nested or not), heading or blank line."""
    sections, current, category, entry = [], None, None, None
    for number, line in enumerate(text.splitlines(), 1):
        match = SECTION.match(line)
        if match:
            current = Section(match.group(1), match.group(2), number)
            sections.append(current)
            category = entry = None
            continue
        if current is None:
            continue
        if line.startswith("### "):
            category, entry = line[4:].strip(), None
        elif ITEM.match(line) and category:
            entry = Entry(current.name, category, ITEM.sub("", line, count=1), number)
            current.entries.append(entry)
        elif entry is not None and line.strip() and not line.startswith(("#", "[")):
            entry.text += " " + line.strip()
        else:
            entry = None
    return sections


# A Breaking entry's names, as the API-contract test reads them
# (breakingNames and breakingCode in api/release_contract_test.go): the
# backticked texts of every line of [Unreleased] that holds "**Breaking".
BREAKING_CODE = re.compile(r"`([^`]+)`")


def breaking_names(text):
    """The backticked names of the Breaking entries of a change log's
    [Unreleased] section, in order, read as the contract test reads them."""
    _, found, unreleased = text.partition("\n## [Unreleased]")
    if not found:
        return []
    end = unreleased.find("\n## ")
    if end >= 0:
        unreleased = unreleased[:end]
    names = []
    for line in unreleased.split("\n"):
        if "**Breaking" in line:
            names += BREAKING_CODE.findall(line)
    return names


def missing_public_breaking(private_text, public_text):
    """The names a Breaking entry of the private [Unreleased] holds that no
    Breaking entry of the public [Unreleased] holds (AGENTS.md rule 21): the
    public CI's contract test reads only the public change log, so a break
    announced only here passes this repository's gate and fails the
    export's pull request."""
    public = set(breaking_names(public_text))
    return [name for name in dict.fromkeys(breaking_names(private_text)) if name not in public]


def missing_public_breaking_text(names):
    return (f"{PUBLIC_CHANGELOG} [Unreleased] has no **Breaking** entry naming "
            + ", ".join(f"`{n}`" for n in names)
            + f", which a **Breaking** entry of {PRIVATE_CHANGELOG} [Unreleased] names: the public CI's API-contract test "
            "reads only the public change log (AGENTS.md rule 21). Copy the entry there in the public wording, without a "
            "task ID, keeping every backticked name")


def public_changelog(root):
    """The public change log of the tree at root: the export's copy where the
    tree holds one, else CHANGELOG.md itself."""
    return PUBLIC_CHANGELOG if (Path(root) / PUBLIC_CHANGELOG).is_file() else PRIVATE_CHANGELOG


def read_changelog(root, rel):
    path = root / rel
    if not path.is_file():
        raise SystemExit(f"release content: {rel} is missing")
    return parse_changelog(path.read_text(encoding="utf-8"))


def find_section(sections, name):
    return next((s for s in sections if s.name == name), None)


def is_final(version):
    return bool(re.fullmatch(r"\d+\.\d+\.\d+", version))


def shipped_sections(sections, version):
    """The sections a final version ships: its own and its release
    candidates' ([1.2.0-rc.1], [1.2.0-rc.2]), which no earlier final shipped."""
    return [s for s in sections if s.name == version or s.name.startswith(version + "-rc.")]


def version_key(version):
    main, _, rc = version.partition("-rc.")
    return tuple(int(x) for x in main.split(".")) + ((int(rc),) if rc else (10**9,))


# ------------------------------------------------------------------ baseline

def read_baseline(root):
    path = root / BASELINE
    if not path.is_file():
        raise SystemExit(f"release content: {BASELINE} is missing (scripts/check-release-content.py --record-baseline writes it)")
    data = json.loads(path.read_text(encoding="utf-8"))
    for key in ("version", "commit", "flags"):
        if key not in data:
            raise SystemExit(f"release content: {BASELINE} has no {key!r}")
    # The development repository records its own commit of the release; a
    # clone of the public repository holds that release as its tag. A commit
    # this clone lacks and no such tag still fails closed (changed_since).
    known = subprocess.run(["git", "cat-file", "-e", f"{data['commit']}^{{commit}}"], cwd=root, capture_output=True)
    if known.returncode != 0:
        tag = subprocess.run(["git", "rev-parse", "--verify", "--quiet", f"refs/tags/v{data['version']}^{{commit}}"],
                             cwd=root, capture_output=True, text=True)
        if tag.returncode == 0 and tag.stdout.strip():
            data = {**data, "commit": tag.stdout.strip()}
    return data


def declared_version(root):
    return json.loads((root / PACKAGE).read_text(encoding="utf-8"))["version"]


def catalog_flags(root):
    result = subprocess.run(
        ["go", "run", "./scripts/check-docs-coverage", "catalog-ids", str(Path(root).resolve())],
        cwd=ROOT, capture_output=True, text=True, check=False,
    )
    if result.returncode != 0:
        raise SystemExit(f"release content: cannot read FeatureCatalog: {result.stderr.strip()}")
    return json.loads(result.stdout)


def changed_since(root, commit, rel):
    """True when the file differs between `commit` and the working tree. A
    commit git cannot read (a shallow clone) is an error, never "unchanged"."""
    known = subprocess.run(["git", "cat-file", "-e", f"{commit}^{{commit}}"], cwd=root, capture_output=True)
    if known.returncode != 0:
        raise SystemExit(f"release content: the last release's commit {commit} is not in this clone; fetch the whole history")
    diff = subprocess.run(["git", "diff", "--quiet", commit, "--", rel], cwd=root, capture_output=True)
    if diff.returncode not in (0, 1):
        raise SystemExit(f"release content: git diff {commit} -- {rel} failed: {diff.stderr.decode().strip()}")
    untracked = subprocess.run(["git", "ls-files", "--others", "--exclude-standard", "--", rel], cwd=root, capture_output=True, text=True)
    return diff.returncode == 1 or bool(untracked.stdout.strip())


# ---------------------------------------------------------------- the docs

def slugify(heading):
    text = re.sub(r"\[([^\]]*)\]\([^)]*\)", r"\1", heading)
    text = re.sub(r"[`*]", "", text).strip().lower()
    kept = "".join(c for c in text if c in SLUG_KEEP or unicodedata.category(c)[0] in "LNM")
    return kept.replace(" ", "-")


def anchors(text):
    seen, out, fenced = {}, set(), False
    for line in text.splitlines():
        if line.lstrip().startswith(("```", "~~~")):
            fenced = not fenced
            continue
        match = None if fenced else re.match(r"^#{2,6}\s+(.*?)\s*#*\s*$", line)
        if match:
            slug = slugify(match.group(1))
            n = seen.get(slug, 0)
            seen[slug] = n + 1
            out.add(slug if n == 0 else f"{slug}-{n}")
    return out


def docs_page(root, link):
    """(the synced copy of the page under docs-site/, or None, problem). The
    copies are what the site publishes (node docs-site/scripts/sync-docs.mjs
    writes them from docs/), so they change whenever a page does."""
    route, _, anchor = link.partition("#")
    route = route.split("?", 1)[0].strip("/")
    if not route:
        return None, "links the docs home, not a page"
    if route.startswith(("api", "downloads")):
        return None, f"links /docs/{route}/, which is generated, not a guide page"
    for candidate in (f"{route}.md", f"{route}.mdx", f"{route}/index.md", f"{route}/index.mdx"):
        rel = f"{DOCS_COPIES}/{candidate}"
        if (root / rel).is_file():
            if anchor and anchor not in anchors((root / rel).read_text(encoding="utf-8")):
                return None, f"links /docs/{route}/#{anchor}, a heading the page does not have"
            return rel, None
    return None, f"links /docs/{route}/, a page that does not exist"


# ---------------------------------------------------------------- the blog

@dataclass
class Post:
    rel: str
    slug: str
    front: dict
    body: str

    @property
    def draft(self):
        """Anything but an explicit `draft: false` (or no key, the schema's
        default) counts as a draft: a value this reader does not know never
        passes for published."""
        value = self.front.get("draft")
        return value is not None and value.split("#", 1)[0].strip().strip("'\"").lower() != "false"


FRONT = re.compile(r"^---\n(.*?)\n---\n", re.S)


def front_matter(text):
    text = text.replace("\r\n", "\n")
    match = FRONT.match(text)
    if not match:
        return {}, text
    front = {}
    for line in match.group(1).splitlines():
        top = re.match(r"^([A-Za-z]+):\s*(.*)$", line)
        if top:
            front[top.group(1)] = top.group(2).strip().strip('"')
    return front, text[match.end():]


def read_posts(root):
    """{slug: Post} of the English blog, the only one."""
    posts = {}
    folder = root / BLOG / "en"
    for path in sorted(folder.glob("*.md")) if folder.is_dir() else []:
        front, body = front_matter(path.read_text(encoding="utf-8"))
        posts[path.stem] = Post(str(path.relative_to(root)), path.stem, front, body)
    return posts


SCAFFOLD_TEXT = ("One sentence of 50 to 170 characters", "Uma frase de 50 a 170 caracteres",
                 "Start with the answer: what changed", "Comece pela resposta: o que mudou")


def feature_post(posts, slug):
    """(post, problems) for a slug an entry links."""
    post = posts.get(slug)
    if post is None:
        return None, [f"links the post {slug}, which has no file {BLOG}/en/{slug}.md"]
    return post, []


def release_link(version):
    return RELEASE_URL.format(version=version)


def links_release(text, version):
    """True when the text links this version's release page, not a longer
    version's (v0.0.1 is not v0.0.10 nor v0.0.1-rc.1)."""
    return re.search(re.escape(release_link(version)) + r"(?![0-9A-Za-z-]|\.[0-9])", text) is not None


def release_slug(version):
    return "m7gtw-" + version.replace(".", "-")
