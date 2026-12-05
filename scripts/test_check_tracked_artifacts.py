"""Regressions for scripts/check-tracked-artifacts.py."""
import importlib.util
import subprocess
import tempfile
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location("checker", Path(__file__).with_name("check-tracked-artifacts.py"))
checker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(checker)


class TrackedArtifacts(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        subprocess.run(["git", "init", "-q", str(self.root)], check=True)

    def tearDown(self):
        self.tmp.cleanup()

    def write(self, name, data):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)

    def problems(self):
        return {n: checker.classify(self.root / n) for n in checker.versioned_files(self.root)
                if checker.classify(self.root / n)}

    def test_executables_and_oversized_files_fail(self):
        self.write("gateway", b"\xcf\xfa\xed\xfe" + b"\0" * 60)
        self.write("bin/linux", b"\x7fELF" + b"\0" * 60)
        self.write("fat", b"\xca\xfe\xba\xbe\x00\x00\x00\x02" + b"\0" * 56)
        pe = bytearray(b"MZ" + b"\0" * 126)
        pe[60:64] = (64).to_bytes(4, "little")
        pe[64:68] = b"PE\0\0"
        self.write("tool.exe", bytes(pe))
        self.write("big.json", b"{" + b" " * checker.MAX_BYTES + b"}")
        self.assertEqual(sorted(self.problems()), ["big.json", "bin/linux", "fat", "gateway", "tool.exe"])
        self.assertEqual(checker.main(["--root", str(self.root)]), 1)

    def test_legitimate_files_pass(self):
        self.write("module.wasm", b"\0asm\x01\0\0\0")
        self.write("Class.class", b"\xca\xfe\xba\xbe\x00\x00\x00\x41")  # Java 17 class file
        self.write("readme.md", b"MZ is not a PE without its header\n")
        self.write("logo.png", b"\x89PNG\r\n\x1a\n")
        self.assertEqual(self.problems(), {})
        self.assertEqual(checker.main(["--root", str(self.root)]), 0)

    def test_ignored_outputs_are_not_reported(self):
        self.write(".gitignore", b"/gateway\n")
        self.write("gateway", b"\xcf\xfa\xed\xfe" + b"\0" * 60)
        self.assertEqual(self.problems(), {})


if __name__ == "__main__":
    unittest.main()
