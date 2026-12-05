"""Independent adversarial tests for the non-extracting offline verifier."""
import importlib.util
import io
import os
import subprocess
import sys
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest import mock

_spec = importlib.util.spec_from_file_location("offline_bundle_review_subject", Path(__file__).with_name("offline_bundle.py"))
bundle = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(bundle)


class OfflineBundleReview(unittest.TestCase):
    def test_small_json_rejects_oversized_document_before_unbounded_read(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "oversized.json"
            path.write_bytes(b" " * 2049)
            with mock.patch.object(Path, "read_bytes", side_effect=AssertionError("unbounded read_bytes")):
                with self.assertRaises(ValueError):
                    bundle.small_json(path, 2048)

    def test_manifest_bound_precedes_hashing_an_arbitrary_file(self):
        with tempfile.TemporaryDirectory() as directory:
            (Path(directory) / "manifest.json").write_bytes(b" " * (1024 * 1024 + 1))
            with mock.patch.object(bundle, "sha256", side_effect=AssertionError("unbounded manifest hashed before size validation")):
                with self.assertRaises(ValueError):
                    bundle.verify(directory)

    def test_pax_metadata_cannot_bypass_total_expansion_limit(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "metadata-bomb.tgz"
            with tarfile.open(path, "w:gz", format=tarfile.PAX_FORMAT) as archive:
                info = tarfile.TarInfo("payload")
                info.size = 1
                info.pax_headers = {"comment": "x" * (32 * 1024)}
                archive.addfile(info, io.BytesIO(b"x"))
            with self.assertRaises(ValueError):
                bundle.tar_inventory(path, max_bytes=1024)

    def test_gnu_longname_header_is_rejected_before_expansion(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "gnu-extension.tar"
            with tarfile.open(path, "w", format=tarfile.GNU_FORMAT) as archive:
                info = tarfile.TarInfo("a" * 200)
                info.size = 1
                archive.addfile(info, io.BytesIO(b"x"))
            with self.assertRaises(ValueError):
                bundle.tar_inventory(path, max_bytes=1024)

    def test_special_input_file_cannot_block_before_type_validation(self):
        with tempfile.TemporaryDirectory() as directory:
            fifo = Path(directory) / "swapped-input"
            os.mkfifo(fifo, 0o600)
            module_path = str(Path(__file__).resolve().parent)
            for function in ("small_json", "sha256"):
                with self.subTest(function=function):
                    code = (
                        "import sys;sys.path.insert(0," + repr(module_path) + ");"
                        "import offline_bundle as b\n"
                        "try:b." + function + "(" + repr(str(fifo)) + ")\n"
                        "except ValueError:sys.exit(0)\n"
                        "sys.exit(3)"
                    )
                    try:
                        result = subprocess.run([sys.executable, "-c", code], capture_output=True, timeout=1)
                    except subprocess.TimeoutExpired:
                        self.fail(function + " blocked opening FIFO before rejecting its type")
                    self.assertEqual(result.returncode, 0, result.stderr)

    def test_archive_path_and_type_attacks_never_pass_inventory(self):
        attacks = [
            [("../escape", tarfile.REGTYPE),],
            [("/absolute", tarfile.REGTYPE),],
            [("C:/drive", tarfile.REGTYPE),],
            [("nested\\escape", tarfile.REGTYPE),],
            [("a", tarfile.SYMTYPE),],
            [("a", tarfile.LNKTYPE),],
            [("a", tarfile.FIFOTYPE),],
            [("same", tarfile.REGTYPE), ("same", tarfile.REGTYPE)],
            [("a", tarfile.REGTYPE), ("a/b", tarfile.REGTYPE)],
            [("a/b", tarfile.REGTYPE), ("a", tarfile.REGTYPE)],
        ]
        with tempfile.TemporaryDirectory() as directory:
            for index, entries in enumerate(attacks):
                with self.subTest(entries=entries):
                    path = Path(directory) / f"attack-{index}.tar"
                    with tarfile.open(path, "w", format=tarfile.USTAR_FORMAT) as archive:
                        for name, kind in entries:
                            info = tarfile.TarInfo(name)
                            info.type = kind
                            if kind in (tarfile.SYMTYPE, tarfile.LNKTYPE):
                                info.linkname = "outside"
                            archive.addfile(info)
                    with self.assertRaises(ValueError):
                        bundle.tar_inventory(path, max_bytes=4096)


class EditionImageReview(unittest.TestCase):
    ID='a'*64
    def test_artifact_cannot_self_declare_a_replacement_bootstrap(self):
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory);(root/'config').mkdir()
            (root/'config/gateway.yaml').write_text('features: {ui: false}\n')
            with self.assertRaisesRegex(ValueError,'fixed offline profile'):
                bundle.verify_deploy(root,{},{},[])
    def module(self):
        spec=importlib.util.spec_from_file_location("edition_prepare",Path(__file__).with_name("prepare-offline-bundle.py"))
        subject=importlib.util.module_from_spec(spec);spec.loader.exec_module(subject);return subject
    def fake(self, calls, failure=None):
        def command(args,timeout=120,env=None):
            import json
            calls.append(args)
            name=calls[0][calls[0].index('--name')+1]
            if args[1]=='create':
                if failure=='collision':raise ValueError('name already exists')
                if failure=='timeout':raise subprocess.TimeoutExpired(args,timeout)
                return self.ID.encode()
            if args[1]=='inspect':
                label='foreign-owner' if failure=='collision' else name
                return json.dumps([{'Id':self.ID,'Mounts':[],'Config':{'Labels':{'m7gtw.edition':label}},'State':{'ExitCode':0,'Running':False}}]).encode()
            if args[1]=='start':
                if failure=='start':raise ValueError('controlled utility failure')
                return b'{"version":1,"defaults":{}}'
            raise AssertionError(args)
        return command
    def test_no_network_no_volumes_and_exact_id_cleanup_after_success(self):
        subject=self.module();calls=[]
        with mock.patch.object(subject,'command',side_effect=self.fake(calls)),mock.patch.object(subject.subprocess,'run',return_value=subprocess.CompletedProcess([],0)) as cleanup:
            self.assertEqual(subject.image_edition('sha256:'+'b'*64),{'version':1,'defaults':{}})
            self.assertIn('--pull=never',calls[0]);self.assertIn('none',calls[0]);self.assertIn('--read-only',calls[0]);self.assertNotIn('--mount',calls[0]);self.assertNotIn('-v',calls[0])
            self.assertEqual(cleanup.call_args.args[0],['docker','rm','--force','--volumes',self.ID])
            self.assertEqual(calls[2][-1],self.ID)
    def test_start_failure_still_removes_exact_owned_id(self):
        subject=self.module();calls=[]
        with mock.patch.object(subject,'command',side_effect=self.fake(calls,'start')),mock.patch.object(subject.subprocess,'run',return_value=subprocess.CompletedProcess([],0)) as cleanup:
            with self.assertRaisesRegex(ValueError,'controlled utility failure'):subject.image_edition('synthetic:edition')
            self.assertEqual(cleanup.call_args.args[0],['docker','rm','--force','--volumes',self.ID])
    def test_create_collision_never_removes_an_unowned_container(self):
        subject=self.module();calls=[]
        with mock.patch.object(subject,'command',side_effect=self.fake(calls,'collision')),mock.patch.object(subject.subprocess,'run') as cleanup:
            with self.assertRaisesRegex(ValueError,'name already exists'):subject.image_edition('synthetic:edition')
            cleanup.assert_not_called()
    def test_create_timeout_recovers_only_exact_label_and_removes_owned_id(self):
        subject=self.module();calls=[]
        with mock.patch.object(subject,'command',side_effect=self.fake(calls,'timeout')),mock.patch.object(subject.subprocess,'run',return_value=subprocess.CompletedProcess([],0)) as cleanup:
            with self.assertRaises(subprocess.TimeoutExpired):subject.image_edition('synthetic:edition')
            self.assertEqual(cleanup.call_args.args[0],['docker','rm','--force','--volumes',self.ID])
    def test_cleanup_failure_is_not_reported_as_success(self):
        subject=self.module();calls=[]
        with mock.patch.object(subject,'command',side_effect=self.fake(calls)),mock.patch.object(subject.subprocess,'run',return_value=subprocess.CompletedProcess([],1)):
            with self.assertRaisesRegex(ValueError,'cleanup failed'):subject.image_edition('synthetic:edition')
    def test_declared_volume_image_rejected_before_container_creation(self):
        subject=self.module()
        row={'Id':'sha256:'+'1'*64,'Os':'linux','Architecture':'arm64','Config':{'Volumes':{'/unsafe':{}}}}
        import json
        with mock.patch.object(subject,'command',return_value=json.dumps([row]).encode()):
            with self.assertRaisesRegex(ValueError,'anonymous volumes'):subject.image_info('synthetic:edition',row['Id'])


if __name__ == "__main__":
    unittest.main()
