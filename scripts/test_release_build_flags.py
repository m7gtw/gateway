"""Every distributed gateway build is stripped (-s -w), and keeps its -X stamps."""
import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
BUILDS = {
    "Dockerfile": 1,
    "scripts/build-gateway.sh": 1,
    "scripts/package-npx.sh": 2,
    "scripts/build-release-binaries.sh": 1,
}
# The builds a release publishes carry the same flags and the same stamps.
RELEASED = ("Dockerfile", "scripts/build-release-binaries.sh")


class ReleaseBuildFlags(unittest.TestCase):
    def test_distributed_builds_strip_symbols_and_dwarf(self):
        for path, expected in BUILDS.items():
            # Join shell line continuations so one build is one line.
            text = (ROOT / path).read_text().replace("\\\n", " ")
            builds = re.findall(r"go build[^\n]*", text)
            gateway = [b for b in builds if "./cmd/gateway" in b]
            self.assertEqual(len(gateway), expected, path)
            for build in gateway:
                flags = re.search(r'-ldflags "([^"]*)"', build)
                self.assertIsNotNone(flags, path)
                words = flags.group(1).split()
                self.assertIn("-s", words, path)
                self.assertIn("-w", words, path)
                self.assertIn("main.version=$version", " ".join(words), path)

    def test_release_binaries_are_built_like_the_image(self):
        builds = {}
        for path in RELEASED:
            text = (ROOT / path).read_text().replace("\\\n", " ")
            build = next(b for b in re.findall(r"go build[^\n]*", text) if "./cmd/gateway" in b)
            self.assertRegex(build, r"CGO_ENABLED=0 GOOS=\S+ GOARCH=\S+ go build|^go build", path)
            flags = re.search(r'-ldflags "([^"]*)"', build).group(1)
            # The image's stamps come from build arguments, the script's from git.
            flags = flags.replace("$GATEWAY_REVISION", "$revision").replace("$GATEWAY_MODIFIED", "$modified")
            options = sorted(w for w in build.split('-ldflags "')[0].split() if w.startswith("-"))
            builds[path] = (options, flags)
        image, binaries = (builds[p] for p in RELEASED)
        self.assertEqual(image, binaries)
        self.assertEqual(image[0], ["-buildvcs=false", "-trimpath"])
        self.assertEqual(image[1], "-s -w -X main.version=$version -X main.revision=$revision -X main.modified=$modified")
        script = (ROOT / RELEASED[1]).read_text()
        self.assertIn("CGO_ENABLED=0 GOOS=\"$goos\" GOARCH=\"$goarch\" go build", script)
        self.assertIn("set -- linux amd64 linux arm64 darwin amd64 darwin arm64 windows amd64 windows arm64", script)
        # Callers read the script's stdout as one digest: every tool it runs
        # before that line writes to stderr.
        for line in script.splitlines():
            if line.lstrip().startswith(("npm --prefix web", "go run ./cmd/edition", "CGO_ENABLED=0 GOOS=")):
                self.assertTrue(line.rstrip().endswith(">&2"), line)


if __name__ == "__main__":
    unittest.main()
