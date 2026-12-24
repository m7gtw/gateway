#!/usr/bin/env python3
"""Fail when a dependency or tool of this project is not pinned exactly.

A range or a moving tag lets a build change under us without a commit: a new
minor release, a re-pushed image tag or a "latest" download. Every library,
image and tool is therefore pinned to an exact version, and images also to a
content digest. The check covers the versioned files only (git ls-files) and
uses the standard library alone, because the system python3 has no PyYAML:
YAML-ish files are read line by line with regular expressions.

What is checked:
  npm         package.json dependency maps hold exact versions, package-lock.json
              agrees with them, and an .npmrc with save-exact=true and
              ignore-scripts=true sits next to each package.json, so the next
              install pins too and never runs a package's install scripts
  images      Dockerfile and Containerfile FROM, compose/Kubernetes/Helm "image:" values and
              kustomize newTag carry an exact tag (never latest or a bare major)
              and a sha256 digest; the product's own image only needs a fixed tag
  Helm        Chart.yaml appVersion is fixed and chart dependencies are exact
  Python      requirement files and locks use ==; pip install arguments too
  commands    go install/run, npx, npm install, curl/wget in scripts and docs
              name an exact version, never @latest
  Actions     uses: points to a full commit SHA with the tag in a comment, in
              this project's workflows at the repository root too
              (.github/workflows/*.yml and .github/dependabot.yml) and in the
              public repository's own (scripts/public-export/*.yml)
  Terraform   required_providers versions are exact

Usage: check-pinned-deps.py [--root DIR]
"""
import argparse
import json
import re
import shlex
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

# Images this repository builds itself. Their tag is a release name that the
# Helm chart, the base manifests and the offline bundle agree on, so they need
# a fixed tag but no digest: the digest only exists after the build.
# cc-tools is the validation kit's test tools image
# (deploy/validation/gke-multiregion/tools/Dockerfile), built per run; its
# manifests name it by tag and the kit renders the run's digest in.
# pii-detector is the reference detection service of stored-content
# redaction (deploy/pii-detector/Dockerfile), built by the operator
# from this repository; its base image is pinned by digest there.
OWN_IMAGES = frozenset({"gateway", "cc-tools", "pii-detector"})
# "gateway" is a common last segment, so it is this project's image only on
# its own (a local build), under the product's registry path, or under a
# documentation placeholder registry; cc-tools is matched by its name alone.
OWN_GATEWAY = re.compile(r"^(?:gateway|ghcr\.io/m7gtw/gateway|(?:registry\.example\.(?:com|test)|localhost(?::\d+)?)/gateway)$")


def own_image(repository):
    name = repository.rsplit("/", 1)[-1]
    return name in OWN_IMAGES and (name != "gateway" or bool(OWN_GATEWAY.match(repository)))

NPM_SECTIONS = ("dependencies", "devDependencies", "optionalDependencies", "peerDependencies")
SEMVER = re.compile(r"^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$")
DIGEST = re.compile(r"^sha256:[a-f0-9]{64}$")
SHA40 = re.compile(r"^[a-f0-9]{40}$")
# A tag whose leading version has a single number ("22", "22-alpine", "v3")
# moves with every minor release of that major.
BARE_MAJOR = re.compile(r"^v?\d+(?:$|[^.\d])")
# Exact for a tool download or a go module: v1.2.3, 1.2.3, 0.76.1.
EXACT_TOOL = re.compile(r"^v?\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$")


# ---------------------------------------------------------------- versions

def npm_spec_problem(spec):
    """Return why an npm dependency spec is not exact, or None."""
    if not isinstance(spec, str):
        return "not a string"
    if spec.startswith("npm:"):  # alias: npm:name@1.2.3
        name, _, version = spec[4:].rpartition("@")
        return None if name and SEMVER.match(version) else "alias without an exact version"
    if spec.startswith("file:"):
        return None  # a path inside this repository, versioned with it
    if SEMVER.match(spec):
        return None
    return "range or tag, not an exact version"


def image_problem(ref):
    """Return why an image reference is not pinned, or None."""
    ref = ref.strip().strip("\"'")
    if not ref:
        return "empty image"
    name, _, digest = ref.partition("@")
    last = name.rsplit("/", 1)[-1]
    tag = last.partition(":")[2] if ":" in last else ""
    repository = name[: len(name) - len(tag) - 1] if tag else name
    if digest and not DIGEST.match(digest):
        return "invalid digest"
    if tag == "latest":
        return "the latest tag moves"
    if tag and BARE_MAJOR.match(tag):
        return "a bare major tag moves with every release"
    if own_image(repository):
        return None if (tag or digest) else "no tag"
    if not tag:
        return "no exact tag"
    if not digest:
        return "no @sha256 digest"
    return None


def requirement_problem(line):
    """Return why a pip requirement line is not pinned with ==, or None."""
    text = line.split(" #", 1)[0].strip().rstrip("\\").strip()
    if not text or text.startswith(("#", "-")):
        return None  # comment, option (--hash, --only-binary, -r)
    spec = text.split(";", 1)[0].strip()
    if re.match(r"^[A-Za-z0-9][A-Za-z0-9._-]*(?:\[[^\]]*\])?\s*===?\s*[A-Za-z0-9.+!-]+$", spec):
        return None
    return "requirement without an exact == version"


def action_problem(line):
    """Return why a GitHub Actions 'uses:' line is not pinned, or None."""
    match = re.match(r"^\s*-?\s*uses:\s*([^\s#]+)\s*(#\s*(\S+))?", line)
    if not match:
        return None
    target, comment = match.group(1).strip("\"'"), match.group(3)
    # This repository's own workflows: "./" or the self-repository form "$/".
    if target.startswith(("./", "$/")):
        return None
    if target.startswith("docker://"):
        return image_problem(target[len("docker://"):])
    ref = target.rpartition("@")[2] if "@" in target else ""
    if not SHA40.match(ref):
        return "action not pinned to a full commit SHA"
    if not comment:
        return "SHA without the release tag in a comment"
    return None


# ---------------------------------------------------------------- files

def check_package_json(rel, text, lock_text, has_npmrc):
    problems = []
    try:
        data = json.loads(text)
    except ValueError as error:
        return [f"{rel}: invalid JSON ({error})"]
    for section in NPM_SECTIONS:
        for name, spec in (data.get(section) or {}).items():
            why = npm_spec_problem(spec)
            if why:
                problems.append(f"{rel}: {section}.{name} = {spec!r}: {why}")
    if not has_npmrc:
        problems.append(f"{rel}: missing .npmrc with save-exact=true and ignore-scripts=true next to it")
    if lock_text is not None:
        try:
            root = json.loads(lock_text).get("packages", {}).get("", {})
        except ValueError as error:
            return problems + [f"{rel}: invalid package-lock.json ({error})"]
        for section in NPM_SECTIONS:
            if (data.get(section) or {}) != (root.get(section) or {}):
                problems.append(f"{rel}: package-lock.json root {section} differs from package.json; run npm install --package-lock-only")
    return problems


def check_dockerfile(rel, text):
    problems, stages, args = [], set(), {}
    for number, line in enumerate(text.splitlines(), 1):
        arg = re.match(r"^\s*ARG\s+(\w+)=(\S+)", line, re.I)
        if arg:
            args[arg.group(1)] = arg.group(2).strip("\"'")
        match = re.match(r"^\s*FROM\s+(?:--\S+\s+)*(\S+)(?:\s+AS\s+(\S+))?", line, re.I)
        if not match:
            continue
        ref = re.sub(r"\$\{?(\w+)\}?", lambda m: args.get(m.group(1), m.group(0)), match.group(1))
        if ref.lower() not in stages and ref != "scratch":
            why = "unresolved build argument" if "$" in ref else image_problem(ref)
            if why:
                problems.append(f"{rel}:{number}: FROM {match.group(1)}: {why}")
        if match.group(2):
            stages.add(match.group(2).lower())
    return problems


def compose_default(value):
    """${VAR:-default} resolves to its default; a bare ${VAR} is unknown."""
    match = re.fullmatch(r"\$\{\w+:?-([^}]*)\}", value)
    return match.group(1) if match else value


def workflow_file(rel):
    """A GitHub workflow or Dependabot file: under .github/, or one of the
    public repository's own workflows kept in scripts/public-export/ (the
    export places them under .github/workflows/ there)."""
    return "/.github/" in "/" + rel or rel.startswith("scripts/public-export/")


def check_yaml(rel, text, app_version=None, helm_values=False):
    """Images everywhere; tags in Helm values and kustomizations; Chart.yaml."""
    problems = []
    in_dependencies = False
    kustomization = rel.rsplit("/", 1)[-1] == "kustomization.yaml"
    for number, line in enumerate(text.splitlines(), 1):
        stripped = line.split(" #", 1)[0].rstrip()
        if "{{" in stripped:
            continue  # Helm template expression; its values are checked in values.yaml
        image = re.match(r"^\s*-?\s*image:\s*(\S+)\s*$", stripped)
        if image:
            value = compose_default(image.group(1).strip("\"'"))
            why = "unresolved variable" if "$" in value else image_problem(value)
            if why:
                problems.append(f"{rel}:{number}: image {image.group(1)}: {why}")
        tag = re.match(r"^\s*(tag|newTag):\s*(\S*)\s*$", stripped)
        if tag and ((tag.group(1) == "tag" and helm_values) or (tag.group(1) == "newTag" and kustomization)):
            value = tag.group(2).strip("\"'")
            if value == "" and app_version:
                pass  # Helm falls back to the chart appVersion, checked in Chart.yaml
            elif value in ("", "latest") or BARE_MAJOR.match(value):
                problems.append(f"{rel}:{number}: tag {value or '(empty)'}: not a fixed tag")
        remote = re.match(r"^\s*-\s*(?:https?://|github\.com/)(\S+)$", stripped)
        if kustomization and remote and "ref=" not in remote.group(1):
            problems.append(f"{rel}:{number}: remote resource without ?ref=<tag or SHA>")
        if rel.endswith("Chart.yaml"):
            if re.match(r"^dependencies:", stripped):
                in_dependencies = True
            elif re.match(r"^\S", stripped):
                in_dependencies = False
            version = re.match(r"^\s+-?\s*version:\s*(\S+)", stripped)
            if in_dependencies and version and not SEMVER.match(version.group(1).strip("\"'")):
                problems.append(f"{rel}:{number}: chart dependency version {version.group(1)}: not exact")
            app = re.match(r"^appVersion:\s*(\S*)", stripped)
            if app and app.group(1).strip("\"'") in ("", "latest"):
                problems.append(f"{rel}:{number}: appVersion must be a fixed release name")
        if workflow_file(rel):
            why = action_problem(line)
            if why:
                problems.append(f"{rel}:{number}: {line.strip()}: {why}")
    return problems


def check_requirements(rel, text):
    problems = []
    for number, line in enumerate(text.splitlines(), 1):
        why = requirement_problem(line)
        if why:
            problems.append(f"{rel}:{number}: {line.strip()}: {why}")
    return problems


def check_pyproject(rel, text):
    problems = []
    block = re.search(r"(?ms)^\s*(?:dependencies|requires)\s*=\s*\[(.*?)\]", text)
    for body in [block.group(1)] if block else []:
        for spec in re.findall(r"[\"']([^\"']+)[\"']", body):
            if requirement_problem(spec):
                problems.append(f"{rel}: {spec}: requirement without an exact == version")
    return problems


def check_terraform(rel, text):
    """Provider versions inside required_providers, and registry modules."""
    problems, depth = [], 0
    for number, line in enumerate(text.splitlines(), 1):
        code = line.split("#", 1)[0]
        if depth == 0 and re.match(r"^\s*required_providers\s*\{", code):
            depth = 1
            continue
        if depth:
            version = re.match(r'^\s*version\s*=\s*"([^"]*)"', code)
            if version and not re.fullmatch(r"=?\s*\d+\.\d+\.\d+", version.group(1).strip()):
                problems.append(f"{rel}:{number}: provider version {version.group(1)!r}: not exact")
            depth += code.count("{") - code.count("}")
            depth = max(depth, 0)
        source = re.match(r'^\s*source\s*=\s*"((?:git::|github\.com/)[^"]*)"', code)
        if source and not re.search(r"[?&]ref=\S", source.group(1)):
            problems.append(f"{rel}:{number}: module source without ?ref=<tag or SHA>")
    return problems


def shell_variables(text):
    return {m.group(1): m.group(2).strip("\"'") for m in re.finditer(r"(?m)^\s*(?:export\s+)?([A-Za-z_]\w*)=(\S+)", text)}


def resolve(value, variables):
    return re.sub(r"\$\{?(\w+)\}?", lambda m: variables.get(m.group(1), m.group(0)), value)


def command_problems(line, variables):
    """Unpinned tool installs in one shell or documentation line."""
    problems = []
    code = line.split(" #", 1)[0]
    if re.search(r"@latest\b", code):
        problems.append("@latest is not a version")
    for module in re.findall(r"\bgo\s+(?:install|run)\s+(?:-\S+\s+)*[\"']?([^\s\"']+)", code):
        if module.startswith((".", "/")) or module.endswith(".go"):
            continue
        version = resolve(module.rpartition("@")[2], variables) if "@" in module else ""
        if not EXACT_TOOL.match(version):
            problems.append(f"go module {module} without an exact @version")
    for package in re.findall(r"\bnpx\s+((?:-\S+\s+)*)([^\s-]\S*)", code):
        flags, name = package
        if re.search(r"--no-install|--no\b|--offline", flags):
            continue  # runs only the locally installed, lockfile-pinned bin
        version = name.rpartition("@")[2] if name.rfind("@") > 0 else ""
        if not SEMVER.match(version):
            problems.append(f"npx {name} without an exact @version")
    install = re.search(r"\bnpm\s+(?:install|i|add)\b(.*)", code)
    if install:
        for word in install.group(1).split():
            if word.startswith("-") or word in ("&&", "|", ";"):
                if word in ("&&", "|", ";"):
                    break
                continue
            version = word.rpartition("@")[2] if word.rfind("@") > 0 else ""
            if not SEMVER.match(version) and not word.startswith((".", "/", "file:")):
                problems.append(f"npm install {word} without an exact @version")
    pip = re.search(r"\bpip3?\s+install\b(.*)", code)
    if pip:
        try:
            words = shlex.split(pip.group(1).rstrip("\\"))
        except ValueError:
            words = pip.group(1).split()
        skip = False
        for word in words:
            if word in ("&&", "|", ";"):
                break
            if skip:
                skip = False
                continue
            if word in ("-r", "--requirement", "-c", "--constraint", "-i", "--index-url", "--extra-index-url", "-t", "--target", "--prefix", "-f", "--find-links"):
                skip = True
                continue
            if word.startswith("-") or word.startswith((".", "/")) or word.endswith(".whl"):
                continue
            if requirement_problem(word):
                problems.append(f"pip install {word} without an exact == version")
    if re.search(r"\b(?:curl|wget)\b", code):
        for url in re.findall(r"https?://[^\s\"')]+", code):
            if re.search(r"/latest(?:/|$)|[?&]version=latest", resolve(url, variables)):
                problems.append(f"download of a moving 'latest' URL: {url}")
    for segment in re.findall(r"/releases/download/([^/\s\"']+)", code):
        # Some projects prefix their release tags with their name (jq-1.7.1):
        # the tag is exact when what follows the name is.
        if not EXACT_TOOL.match(re.sub(r"^[a-z][a-z0-9]*-(?=\d)", "", resolve(segment, variables))):
            problems.append(f"release download {segment} is not an exact version")
    container = re.search(r"\b(?:docker|podman)\s+(?:container\s+|image\s+)?(?:run|pull|create)\b(.*)", code)
    if container:
        ref = container_image(container.group(1))
        why = image_problem(ref) if ref and "$" not in ref else None
        if why:
            problems.append(f"container image {ref}: {why}")
    return problems


# Flags of docker run/pull/create that take no value; every other flag without
# "=" consumes the next word.
BOOLEAN_FLAGS = frozenset({"--rm", "-d", "--detach", "-i", "--interactive", "-t", "--tty", "-it", "-ti", "--init",
                           "--privileged", "--read-only", "-P", "--publish-all", "-q", "--quiet", "-a", "--all-tags",
                           "--disable-content-trust", "--sig-proxy"})


def container_image(arguments):
    """The image argument of docker run/pull/create, or None."""
    try:
        words = shlex.split(arguments)
    except ValueError:
        words = arguments.split()
    skip = False
    for word in words:
        if skip:
            skip = False
            continue
        if word in ("&&", "|", ";", "\\"):
            return None
        if word.startswith("-"):
            skip = "=" not in word and word not in BOOLEAN_FLAGS
            continue
        return word
    return None


def check_commands(rel, text):
    """Tool installs in scripts, and in the fenced code blocks of Markdown,
    which readers copy; prose may name "@latest" to forbid it."""
    variables = shell_variables(text)
    problems = []
    markdown, fenced = rel.endswith(".md"), False
    for number, line in enumerate(text.splitlines(), 1):
        if markdown:
            if line.lstrip().startswith(("```", "~~~")):
                fenced = not fenced
                continue
            if not fenced:
                continue
        for why in command_problems(line, variables):
            problems.append(f"{rel}:{number}: {why}")
    return problems


# ---------------------------------------------------------------- scan

# Folders whose files are never a pinned input of this repository.
SKIPPED = ()


def classify(rel):
    name = rel.rsplit("/", 1)[-1]
    if "node_modules/" in rel or rel.startswith(SKIPPED):
        return None
    if name == "package.json":
        return "npm"
    if name in ("Dockerfile", "Containerfile") or name.startswith(("Dockerfile.", "Containerfile.")) or name.endswith((".Dockerfile", ".Containerfile")):
        return "dockerfile"
    if name.endswith((".yaml", ".yml")) and not name.endswith("package-lock.yaml"):
        return "yaml"
    if re.match(r"^requirements.*\.(txt|in)$", name) or (name.endswith("requirements.lock")):
        return "requirements"
    if name == "pyproject.toml":
        return "pyproject"
    if name.endswith(".tf"):
        return "terraform"
    if name.endswith((".sh", ".bash")) or rel.startswith(".githooks/") or name == "Makefile" or name.endswith(".md"):
        return "commands"
    return None


def scan(root, files):
    """Return the problems found in the given repository-relative files."""
    problems = []
    for rel in sorted(files):
        kind = classify(rel)
        path = root / rel
        if kind is None or not path.is_file() or rel.endswith("check-pinned-deps.py"):
            continue
        try:
            text = path.read_text(encoding="utf-8")
        except UnicodeDecodeError:
            continue
        if kind == "npm":
            lock = path.with_name("package-lock.json")
            npmrc = path.with_name(".npmrc")
            # Both settings: the next install pins exactly, and no install
            # runs a package's scripts (a malicious package acts there first).
            has_npmrc = npmrc.is_file() and all(
                re.search(r"(?m)^\s*" + key + r"\s*=\s*true\s*$", npmrc.read_text(encoding="utf-8"))
                for key in ("save-exact", "ignore-scripts"))
            problems += check_package_json(rel, text, lock.read_text(encoding="utf-8") if lock.is_file() else None, has_npmrc)
        elif kind == "dockerfile":
            problems += check_dockerfile(rel, text) + check_commands(rel, text)
        elif kind == "yaml":
            app_version = None
            chart = path.with_name("Chart.yaml")
            helm_values = path.name.startswith("values") and chart.is_file()
            if helm_values:
                found = re.search(r"(?m)^appVersion:\s*[\"']?([^\s\"']+)", chart.read_text(encoding="utf-8"))
                app_version = found.group(1) if found and found.group(1) != "latest" else None
            problems += check_yaml(rel, text, app_version, helm_values)
            if workflow_file(rel):
                # Workflow run: steps install tools and run containers too.
                problems += check_commands(rel, text)
        elif kind == "requirements":
            problems += check_requirements(rel, text)
        elif kind == "pyproject":
            problems += check_pyproject(rel, text)
        elif kind == "terraform":
            problems += check_terraform(rel, text)
        elif kind == "commands":
            problems += check_commands(rel, text)
    return problems


def versioned_files(root):
    return subprocess.run(["git", "ls-files", "-co", "--exclude-standard"], cwd=root, capture_output=True, text=True, check=True).stdout.splitlines()


# This project's workflows live at the repository root (a monorepo), outside
# the project directory that git ls-files lists above. Only the files
# this project owns are checked, so another project's workflow cannot fail it.
OWN_WORKFLOW = re.compile(r"^\.github/(?:workflows/[A-Za-z0-9_.-]+\.ya?ml|dependabot\.ya?ml)$")


def repository_workflows(root):
    """This project's root .github files, as paths relative to root."""
    top = subprocess.run(["git", "rev-parse", "--show-toplevel"], cwd=root, capture_output=True, text=True)
    if top.returncode:
        return []
    top = Path(top.stdout.strip()).resolve()
    if top == Path(root).resolve():
        return []
    listed = subprocess.run(["git", "ls-files", "-co", "--exclude-standard", "--", ".github"], cwd=top,
                            capture_output=True, text=True, check=True).stdout.splitlines()
    prefix = Path(*[".."] * len(Path(root).resolve().relative_to(top).parts))
    return [str(prefix / rel) for rel in listed if OWN_WORKFLOW.match(rel)]


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", type=Path, default=ROOT)
    args = parser.parse_args(argv)
    files = versioned_files(args.root) + repository_workflows(args.root)
    problems = scan(args.root, files)
    if problems:
        print("\n".join(problems), file=sys.stderr)
        print(f"pinned dependencies: {len(problems)} unpinned spec(s); pin an exact version (and a digest for images)", file=sys.stderr)
        return 1
    print(f"pinned dependencies OK ({len(files)} versioned files)")
    return 0


def _self_test():
    import unittest

    module = sys.modules[__name__]

    DIGEST = "sha256:" + "a" * 64

    SHA = "0123456789abcdef0123456789abcdef01234567"

    class NpmSpecs(unittest.TestCase):

        def test_exact_versions_pass(self):
            for spec in ("1.2.3", "0.468.0", "5.0.0-beta.1", "npm:other@2.0.0", "file:../local"):
                self.assertIsNone(module.npm_spec_problem(spec), spec)

        def test_ranges_and_tags_fail(self):
            for spec in ("^1.2.3", "~1.2", ">=1", "*", "1.x", "latest", "next", "1.2", "", "github:org/repo", "npm:other@^2.0.0"):
                self.assertIsNotNone(module.npm_spec_problem(spec), spec)

    class Images(unittest.TestCase):

        def test_exact_tag_with_digest_passes(self):
            for ref in (f"node:22.11.0-alpine@{DIGEST}", f"gcr.io/distroless/static-debian12:nonroot@{DIGEST}",
                        f"postgres:16.15-alpine@{DIGEST}", f"registry.local:5000/team/app:v3.1.0@{DIGEST}"):
                self.assertIsNone(module.image_problem(ref), ref)

        def test_moving_or_undigested_images_fail(self):
            for ref in ("node:22", "node:22-alpine", "node", "node:latest", f"node:latest@{DIGEST}", f"node:22@{DIGEST}",
                        "node:22.11.0-alpine", "prom/prometheus:v3", "node:22.11.0@sha256:short", "registry.local:5000/app"):
                self.assertIsNotNone(module.image_problem(ref), ref)

    class ActionsAndPython(unittest.TestCase):

        def test_actions_need_a_commit_sha_and_tag_comment(self):
            self.assertIsNone(module.action_problem(f"      - uses: actions/checkout@{SHA} # v4.2.2"))
            self.assertIsNone(module.action_problem("      - uses: ./.github/actions/local"))
            self.assertIsNotNone(module.action_problem("      - uses: actions/checkout@v4"))
            self.assertIsNotNone(module.action_problem(f"      - uses: actions/checkout@{SHA}"))
            self.assertIsNotNone(module.action_problem("      - uses: docker://node:22"))
            workflow = f"steps:\n  - uses: actions/checkout@v4\n  - uses: actions/setup-go@{SHA} # v5.0.0\n"
            self.assertEqual(len(module.check_yaml(".github/workflows/ci.yml", workflow)), 1)
            # The public repository's own workflows, kept in scripts/public-export/.
            self.assertEqual(len(module.check_yaml("scripts\x2fpublic-export/codeql.yml", workflow)), 1)
            self.assertEqual(module.check_yaml("deploy/helm/gateway/values.yaml", "uses: actions/checkout@v4\n"), [])

    suite = unittest.TestSuite([
        NpmSpecs('test_exact_versions_pass'),
        NpmSpecs('test_ranges_and_tags_fail'),
        Images('test_exact_tag_with_digest_passes'),
        Images('test_moving_or_undigested_images_fail'),
        ActionsAndPython('test_actions_need_a_commit_sha_and_tag_comment'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
