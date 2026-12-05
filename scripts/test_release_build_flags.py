"""Every distributed gateway build is stripped (-s -w), and keeps its -X stamps."""
import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
BUILDS = {
    "Dockerfile": 1,
    "scripts/build-gateway.sh": 1,
    "scripts/package-npx.sh": 2,
}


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


if __name__ == "__main__":
    unittest.main()
