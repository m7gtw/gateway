"""Positive and inverse cases for scripts/check-pinned-deps.py, offline."""
import importlib.util
import json
import tempfile
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location("check_pinned_deps", Path(__file__).with_name("check-pinned-deps.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)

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

    def test_own_image_needs_only_a_fixed_tag(self):
        self.assertIsNone(module.image_problem("gateway:console-build-76"))
        self.assertIsNone(module.image_problem("registry.example.test/gateway@" + DIGEST))
        # Another project's image that happens to be called gateway is not ours.
        self.assertIsNotNone(module.image_problem("thirdparty/gateway:1.15.2"))
        self.assertIsNone(module.image_problem("ghcr.io/m7gtw/gateway:0.0.2"))
        self.assertIsNotNone(module.image_problem("gateway"))
        self.assertIsNotNone(module.image_problem("gateway:latest"))

    def test_dockerfile_stages_arguments_and_platform(self):
        text = (f"ARG BASE=golang:1.27.3-alpine@{DIGEST}\n"
                "FROM --platform=$BUILDPLATFORM ${BASE} AS build\n"
                "FROM build AS test\n"
                "FROM scratch\n")
        self.assertEqual(module.check_dockerfile("Dockerfile", text), [])
        for name in ("Dockerfile", "Containerfile", "x/Containerfile.test", "x/app.Dockerfile"):
            self.assertEqual(module.classify(name), "dockerfile", name)
        broken = module.check_dockerfile("Dockerfile", "FROM node:22 AS web\nFROM ${UNKNOWN}\n")
        self.assertEqual(len(broken), 2)
        self.assertIn("bare major", broken[0])
        self.assertIn("unresolved", broken[1])

    def test_yaml_images_tags_and_templates(self):
        text = ("services:\n"
                "  gateway:\n"
                "    image: ${GATEWAY_IMAGE:-gateway:local}\n"
                f"  db:\n    image: postgres:16.15-alpine@{DIGEST}\n"
                "  tpl:\n    image: {{ .Values.image | quote }}\n")
        self.assertEqual(module.check_yaml("compose.yaml", text), [])
        broken = module.check_yaml("compose.yaml", "  db:\n    image: postgres:16-alpine\n  x:\n    image: ${ONLY_VAR}\n")
        self.assertEqual(len(broken), 2)
        values = "image:\n  repository: gateway\n  tag: \"\"\n"
        self.assertEqual(module.check_yaml("chart/values.yaml", values, app_version="r1", helm_values=True), [])
        self.assertEqual(len(module.check_yaml("chart/values.yaml", values, app_version=None, helm_values=True)), 1)
        self.assertEqual(len(module.check_yaml("chart/values.yaml", "  tag: latest\n", "r1", helm_values=True)), 1)
        # A "tag:" key outside Helm values is ordinary data, not an image tag.
        self.assertEqual(module.check_yaml("config/gateway.yaml", "  tag: latest\n"), [])
        self.assertEqual(len(module.check_yaml("overlay/kustomization.yaml", "images:\n  - name: x\n    newTag: latest\n")), 1)
        self.assertEqual(len(module.check_yaml("kustomization.yaml", "resources:\n  - https://github.com/org/repo/deploy\n")), 1)
        self.assertEqual(module.check_yaml("kustomization.yaml", "resources:\n  - https://github.com/org/repo/deploy?ref=v1.2.3\n"), [])

    def test_chart_dependencies_and_app_version(self):
        chart = ("apiVersion: v2\nappVersion: r1\ndependencies:\n"
                 "  - name: a\n    version: 1.2.3\n    repository: https://charts.example.test\n"
                 "  - name: b\n    version: ~1.2.0\n")
        problems = module.check_yaml("chart/Chart.yaml", chart)
        self.assertEqual(len(problems), 1)
        self.assertIn("~1.2.0", problems[0])
        self.assertEqual(len(module.check_yaml("chart/Chart.yaml", "appVersion: latest\n")), 1)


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
        self.assertEqual(len(module.check_yaml("scripts/public-export/codeql.yml", workflow)), 1)
        self.assertEqual(module.check_yaml("deploy/helm/gateway/values.yaml", "uses: actions/checkout@v4\n"), [])

    def test_requirements(self):
        for line in ("pkg==1.2.3", "pkg[extra]==1.2.3 ; python_version >= '3.11'", "PyYAML==6.0.3 \\",
                     "    --hash=sha256:" + "a" * 64, "--only-binary=:all:", "# comment", ""):
            self.assertIsNone(module.requirement_problem(line), line)
        for line in ("pkg>=1", "pkg", "pkg~=1.2", "pkg==1.*", "pkg<2"):
            self.assertIsNotNone(module.requirement_problem(line), line)
        self.assertEqual(len(module.check_pyproject("pyproject.toml", 'dependencies = [\n  "a==1.0.0",\n  "b>=2",\n]\n')), 1)

    def test_terraform_providers(self):
        good = 'terraform {\n  required_version = ">= 1.6, < 2.0"\n  required_providers {\n    google = {\n      source  = "hashicorp/google"\n      version = "= 6.50.0"\n    }\n  }\n}\n'
        self.assertEqual(module.check_terraform("versions.tf", good), [])
        self.assertEqual(len(module.check_terraform("versions.tf", good.replace("= 6.50.0", "~> 6.0"))), 1)


class Commands(unittest.TestCase):
    def problems(self, line, variables=None):
        return module.command_problems(line, variables or {})

    def test_go_tools(self):
        self.assertEqual(self.problems('GOBIN="$dir" go install "golang.org/x/vuln/cmd/govulncheck@$V"', {"V": "v1.1.4"}), [])
        self.assertEqual(self.problems("go run ./cmd/gateway"), [])
        self.assertEqual(self.problems("go run scripts/offline_probe.go"), [])
        self.assertEqual(len(self.problems("go install golang.org/x/tools/cmd/stringer@latest")), 2)
        self.assertEqual(len(self.problems("go install example.com/tool")), 1)
        self.assertEqual(len(self.problems('go install "example.com/tool@$UNSET"')), 1)
        self.assertEqual(len(self.problems("go run example.com/tool@v1.2")), 1)

    def test_npx_npm_and_pip(self):
        self.assertEqual(self.problems("npx prettier@3.6.2 --check src"), [])
        self.assertEqual(self.problems("npx --no-install playwright test"), [])
        self.assertEqual(len(self.problems("npx prettier --check src")), 1)
        self.assertEqual(len(self.problems("npx prettier@latest")), 2)
        self.assertEqual(self.problems("npm ci --no-audit --no-fund && npm install"), [])
        self.assertEqual(self.problems("npm install --save-dev vite@6.4.5"), [])
        self.assertEqual(len(self.problems("npm install vite")), 1)
        self.assertEqual(self.problems("python -m pip install --require-hashes --only-binary=:all: -r scripts/x.lock"), [])
        self.assertEqual(self.problems("pip install pkg==1.2.3"), [])
        self.assertEqual(len(self.problems("pip install pkg>=1")), 1)
        self.assertEqual(len(self.problems("pip3 install requests")), 1)

    def test_downloads_and_containers(self):
        self.assertEqual(self.problems('fetch "https://github.com/o/r/releases/download/v$T" a', {"T": "0.76.1"}), [])
        self.assertEqual(len(self.problems("curl -fsSL https://github.com/o/r/releases/latest/download/tool.tgz")), 1)
        self.assertEqual(len(self.problems('fetch "https://github.com/o/r/releases/download/$T" a', {"T": "nightly"})), 1)
        # A tag prefixed with the project's name is exact when its version is.
        self.assertEqual(self.problems('fetch "https://github.com/o/r/releases/download/jq-1.7.1/jq-linux-arm64" a'), [])
        self.assertEqual(len(self.problems('fetch "https://github.com/o/r/releases/download/jq-latest/jq" a')), 1)
        self.assertEqual(len(self.problems('fetch "https://github.com/o/r/releases/download/jq-1.7/jq" a')), 1)
        self.assertEqual(self.problems("curl http://localhost:8080/v1/models"), [])
        self.assertEqual(self.problems(f"docker run --rm postgres:16.15-alpine@{DIGEST}"), [])
        self.assertEqual(len(self.problems("docker run --rm -p 5432:5432 postgres:16")), 1)

    def test_markdown_checks_only_code_blocks(self):
        page = "Never install a tool at `@latest`.\n\n```sh\nnpx tool@latest\npip install pkg==1.2.3\n```\n"
        problems = module.check_commands("docs/page.md", page)
        self.assertEqual(len(problems), 2)
        self.assertTrue(all(p.startswith("docs/page.md:4:") for p in problems))

    def test_shell_variables_resolve(self):
        text = 'GOSEC=v2.30.0\nGOBIN="$dir" go install "github.com/securego/gosec/v2/cmd/gosec@$GOSEC"\n'
        self.assertEqual(module.check_commands("scripts/install.sh", text), [])
        self.assertEqual(len(module.check_commands("scripts/install.sh", text.replace("v2.30.0", "latest"))), 1)


class RepositoryScan(unittest.TestCase):
    def test_package_json_npmrc_and_lock_agreement(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            (root / "web").mkdir()
            package = {"dependencies": {"react": "18.3.1"}, "devDependencies": {"vite": "6.4.5"}}
            lock = {"packages": {"": dict(package)}}
            (root / "web/package.json").write_text(json.dumps(package), encoding="utf-8")
            (root / "web/package-lock.json").write_text(json.dumps(lock), encoding="utf-8")
            files = ["web/package.json", "web/package-lock.json"]
            problems = module.scan(root, files)
            self.assertEqual(len(problems), 1)
            self.assertIn(".npmrc", problems[0])
            # Either setting alone is not enough: exact versions, and no
            # install scripts.
            for partial in ("save-exact=true\n", "ignore-scripts=true\n", "save-exact=true\nignore-scripts=false\n"):
                (root / "web/.npmrc").write_text(partial, encoding="utf-8")
                self.assertIn("ignore-scripts=true", "\n".join(module.scan(root, files)), partial)
            (root / "web/.npmrc").write_text("save-exact=true\nignore-scripts=true\n", encoding="utf-8")
            self.assertEqual(module.scan(root, files), [])
            # Inverse: a range in package.json, then a lock that disagrees.
            package["dependencies"]["react"] = "^18.3.1"
            (root / "web/package.json").write_text(json.dumps(package), encoding="utf-8")
            problems = module.scan(root, files)
            self.assertEqual(len(problems), 2)
            self.assertTrue(any("range or tag" in p for p in problems))
            self.assertTrue(any("differs from package.json" in p for p in problems))

    def test_scan_skips_node_modules_and_internal_records(self):
        skipped = [f"{prefix}notes.md" for prefix in module.SKIPPED]
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            for rel in ["web/node_modules/x/Dockerfile", *skipped, "deploy/compose.yaml"]:
                (root / rel).parent.mkdir(parents=True, exist_ok=True)
                (root / rel).write_text("FROM node:22\nnpx tool@latest\n    image: node:latest\n", encoding="utf-8")
            problems = module.scan(root, ["web/node_modules/x/Dockerfile", *skipped, "deploy/compose.yaml"])
            self.assertEqual(len(problems), 1)
            self.assertTrue(problems[0].startswith("deploy/compose.yaml:3:"))


    def test_repository_root_workflows_when_nested(self):
        import subprocess
        with tempfile.TemporaryDirectory() as folder:
            top = Path(folder)
            subprocess.run(["git", "init", "-q", str(top)], check=True)
            (top / "proj").mkdir()
            (top / ".github/workflows").mkdir(parents=True)
            unpinned = "jobs:\n  a:\n    steps:\n      - uses: actions/checkout@v4\n      - run: docker run --rm node:22 true\n"
            (top / ".github/workflows/gateway-ci.yml").write_text(unpinned, encoding="utf-8")
            (top / ".github/workflows/other-project.yml").write_text(unpinned, encoding="utf-8")
            (top / ".github/dependabot.yml").write_text("version: 2\n", encoding="utf-8")
            files = module.repository_workflows(top / "proj")
            # The project has its own repository: every workflow at the
            # top is its own, whatever the file name.
            self.assertEqual(sorted(files), ["../.github/dependabot.yml", "../.github/workflows/gateway-ci.yml",
                                             "../.github/workflows/other-project.yml"])
            problems = module.scan(top / "proj", files)
            self.assertEqual(len(problems), 4, problems)
            self.assertTrue(all(p.startswith("../.github/workflows/") for p in problems))
            self.assertEqual(module.repository_workflows(top), [])


if __name__ == "__main__":
    unittest.main()
