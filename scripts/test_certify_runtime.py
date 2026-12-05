"""Hermetic checks of the platform helpers in certify-runtime.py.

The Windows paths themselves (CTRL_BREAK, the registry, icacls) run only on a
Windows host, in the certification run; these pin what can be proved here.
"""

import importlib.util
import struct
import tempfile
import unittest
from pathlib import Path

SPEC = importlib.util.spec_from_file_location("certify_runtime", Path(__file__).with_name("certify-runtime.py"))
cr = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(cr)


def pe_bytes(machine=0x8664, magic=0x20B, subsystem=3):
    head = bytearray(512)
    head[0:2] = b"MZ"
    pe = 0x80
    struct.pack_into("<I", head, 0x3C, pe)
    head[pe:pe + 4] = b"PE\0\0"
    struct.pack_into("<H", head, pe + 4, machine)
    struct.pack_into("<H", head, pe + 24, magic)
    struct.pack_into("<H", head, pe + 24 + 68, subsystem)
    return bytes(head)


class DescribeExecutable(unittest.TestCase):
    def describe(self, data):
        with tempfile.NamedTemporaryFile(delete=False) as f:
            f.write(data)
        try:
            return cr.pe_description(Path(f.name))
        finally:
            Path(f.name).unlink()

    def test_reads_the_wording_file_prints(self):
        # `file -b` on the Go windows/amd64 build prints exactly this prefix.
        self.assertEqual(self.describe(pe_bytes()), "PE32+ executable (console) x86-64, for MS Windows")
        self.assertEqual(self.describe(pe_bytes(machine=0xAA64, subsystem=2)), "PE32+ executable (GUI) Aarch64, for MS Windows")
        self.assertEqual(self.describe(pe_bytes(magic=0x10B, machine=0x14C)), "PE32 executable (console) Intel 80386, for MS Windows")

    def test_anything_else_never_matches_a_pe_expectation(self):
        for data in (b"\x7fELF" + bytes(60), b"MZ" + bytes(10), pe_bytes()[:0x90], b""):
            self.assertNotIn("PE32", self.describe(data))


class Semantics(unittest.TestCase):
    def test_windows_stops_with_ctrl_break_and_names_it(self):
        windows = cr.Semantics(True)
        self.assertEqual((windows.drain, windows.stop), (1, 1))  # CTRL_BREAK_EVENT
        self.assertEqual((windows.drain_name, windows.stop_name), ("ctrl_break", "second_ctrl_break"))
        self.assertIn("cannot find the file", windows.not_found)
        self.assertIn("Only one usage of each socket address", windows.in_use)

    def test_posix_keeps_the_certified_check_names(self):
        self.assertEqual((cr.POSIX.drain_name, cr.POSIX.stop_name), ("sigterm", "sigint"))
        self.assertEqual(cr.POSIX.not_found, "no such file or directory")


class NativePostgresCleanup(unittest.TestCase):
    def test_nothing_started_is_nothing_left(self):
        class Run:
            pg_password = "x"
        with tempfile.TemporaryDirectory() as work:
            Run.work = Path(work)
            pg = cr.NativePostgres(Run, Path(work) / "bin")
            self.assertEqual(pg.cleanup(), [])
            self.assertFalse(pg.uses_docker)

    def test_password_never_in_arguments(self):
        calls = []

        class Done:
            returncode, stdout, stderr = 0, "", ""

        class Run:
            pg_password = "generated-password-value"

        with tempfile.TemporaryDirectory() as work:
            Run.work = Path(work)
            (Path(work) / "env").mkdir()
            pg = cr.NativePostgres(Run, Path(work) / "bin")
            pg._run = lambda *argv, timeout=120: calls.append(argv) or Done()
            pg._ctl = lambda *argv, timeout=120: calls.append(argv) or (0, "")
            pg.data.mkdir()
            pg.start(5432)
            self.assertTrue(calls and not any(Run.pg_password in a for argv in calls for a in argv))
            self.assertFalse((Path(work) / "env" / "pg-password").exists(), "the initdb password file must be removed")
            conf = (pg.data / "postgresql.conf").read_text()
            self.assertIn("listen_addresses = '127.0.0.1'", conf)
            self.assertIn("unix_socket_directories = ''", conf)


class UpgradeSourceConfig(unittest.TestCase):
    def test_previous_build_gets_its_storage_schema(self):
        # 2bb56a60, the upgrade source, refuses storage.database as an
        # unknown field (seen on Windows, 2026-11-28); it reads storage.postgres.
        yaml = cr.CONFIG.format(listen="127.0.0.1:1", mock_host="127.0.0.1", mock_port=2, bench_port=3)
        old, new = cr.PREVIOUS_STORAGE
        self.assertEqual(yaml.count(old), 1)
        previous = yaml.replace(old, new, 1)
        self.assertNotIn("\n  database:\n", previous)
        self.assertIn("\n  postgres:\n    max_connections:", previous)


if __name__ == "__main__":
    unittest.main()
