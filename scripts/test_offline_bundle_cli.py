"""Offline CLI cancellation and pinned-alias admission; no Docker/network required."""
import importlib.util
import json
from pathlib import Path
import selectors
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

CHILD = r'''
import ast,importlib.util,json,subprocess,sys
from pathlib import Path
subject=Path(sys.argv[1]); marker=Path(sys.argv[2]); work=Path(sys.argv[3])
sys.path.insert(0,str(subject.parent))
spec=importlib.util.spec_from_file_location('controlled_offline_cli',subject)
m=importlib.util.module_from_spec(spec);spec.loader.exec_module(m)
identity='1'*64
if subject.name=='prepare-offline-bundle.py':
 def command(args,timeout=120,env=None):
  if args[1]=='create':
   name=args[args.index('--name')+1];marker.write_text(name)
   print('READY',flush=True);sys.stdin.readline();return identity.encode()
  if args[1]=='inspect':return json.dumps([{'Id':identity,'Config':{'Labels':{'m7gtw.edition':marker.read_text()}}}]).encode()
  raise AssertionError('unexpected controlled command')
 def remove(*args,**kwargs):
  assert args[0][-1]==identity;marker.unlink();return subprocess.CompletedProcess(args[0],0,b'',b'')
 m.command=command;m.subprocess.run=remove;m.prepare=lambda _:m.image_edition('sha256:'+identity)
 sys.argv=[str(subject),'--image','synthetic:1','--expected-id','sha256:'+identity,'--database-image','postgres:16.15-alpine','--database-expected-id','sha256:'+'2'*64,'--output',str(work/'bundle')]
else:
 image={'reference':'synthetic:1','id':'sha256:'+identity,'os':'linux','architecture':'arm64'}
 manifest={'image':image,'database_image':{**image,'id':'sha256:'+'2'*64}}
 m.verify=lambda *_:(manifest,'a'*64)
 def snapshot(_source,destination,_manifest):
  (destination/'api').mkdir();(destination/'api/openapi.yaml').write_text('publicspec')
 m.snapshot=snapshot;m.assert_local_image=lambda image,*_,**__:image['id']
 def docker(*args,**kwargs):
  if args[:2]==('volume','create'):
   marker.write_text(args[-1]);print('READY',flush=True);sys.stdin.readline()
   return subprocess.CompletedProcess(args,0,b'',b'')
  if args[:2]==('volume','inspect') and marker.exists() and args[-1]==marker.read_text():
   nonce=args[-1].rsplit('-',1)[-1]
   return subprocess.CompletedProcess(args,0,json.dumps([{'Labels':{'m7gtw.offline-probe':nonce}}]).encode(),b'')
  if args[:2]==('volume','rm'):
   assert args[-1]==marker.read_text();marker.unlink();return subprocess.CompletedProcess(args,0,b'',b'')
  return subprocess.CompletedProcess(args,1,b'',b'No such object')
 m.docker=docker
 sys.argv=[str(subject),str(work),'--expected-manifest-sha256','a'*64,'--expected-id','sha256:'+identity,'--expected-database-id','sha256:'+'2'*64,'--smoke']
# Execute the real CLI guard, including the real cancellation handler, not a copy.
entry=[n for n in ast.parse(subject.read_text()).body if isinstance(n,ast.If) and isinstance(n.test,ast.Compare) and isinstance(n.test.left,ast.Name) and n.test.left.id=='__name__'][-1]
m.__dict__['__name__']='__main__'
exec(compile(ast.Module(body=[entry],type_ignores=[]),str(subject),'exec'),m.__dict__)
'''

class OfflineCLIControls(unittest.TestCase):
    def test_sigterm_runs_owned_cleanup_for_both_real_cli_entrypoints(self):
        for name in ("prepare-offline-bundle.py", "verify-offline-bundle.py"):
            with self.subTest(tool=name), tempfile.TemporaryDirectory() as temporary:
                work = Path(temporary)
                marker = work / "owned-resource"
                subject = Path(__file__).with_name(name).resolve()
                process = subprocess.Popen([sys.executable, "-c", CHILD, str(subject), str(marker), str(work)], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
                try:
                    with selectors.DefaultSelector() as ready:
                        ready.register(process.stdout, selectors.EVENT_READ)
                        self.assertTrue(ready.select(5), "controlled child readiness deadline")
                    self.assertEqual(process.stdout.readline().strip(), "READY")
                    process.send_signal(signal.SIGTERM)
                    _, stderr = process.communicate(timeout=5)
                    self.assertEqual(process.returncode, 130)
                    self.assertFalse(marker.exists(), "owned resource survived ordinary cancellation")
                    self.assertIn("cancel", stderr.lower())
                finally:
                    if process.poll() is None:
                        process.kill()
                    process.communicate(timeout=2)
                    process.stdin.close(); process.stdout.close(); process.stderr.close()

    def test_current_chart_is_allowed_but_an_unreviewed_template_is_refused(self):
        spec = importlib.util.spec_from_file_location("offline_chart_subject", Path(__file__).with_name("prepare-offline-bundle.py"))
        subject = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(subject)
        with tempfile.TemporaryDirectory() as temporary:
            work = Path(temporary)
            source = subject.ROOT / "deploy/helm/gateway"
            subject.copy_chart(source, work / "accepted")
            (work / "accepted/templates/unreviewed.yaml").write_text("kind: Unreviewed")
            with self.assertRaisesRegex(ValueError, "allowlist"):
                subject.copy_chart(work / "accepted", work / "refused")

    def test_local_alias_still_requires_exact_pinned_digest_and_platform(self):
        spec = importlib.util.spec_from_file_location("offline_alias_subject", Path(__file__).with_name("prepare-offline-bundle.py"))
        subject = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(subject)
        pin = subject.PINNED_DATABASE.replace(":16.15-alpine", "")
        identity = "sha256:" + "1" * 64
        for tag in ("postgres:16.15-alpine", "owned-pg:16.15"):
            row = {"reference": tag, "id": identity, "architecture": "arm64", "repo_digests": [pin]}
            with mock.patch.object(subject, "image_info", return_value=row) as inspect:
                self.assertEqual(subject.approved_database(tag, identity, "arm64"), row)
                inspect.assert_called_once_with(tag, identity, "/var/lib/postgresql/data")
            for wrong in ({**row, "repo_digests": []}, {**row, "repo_digests": ["postgres@sha256:" + "2" * 64]}, {**row, "architecture": "amd64"}):
                with mock.patch.object(subject, "image_info", return_value=wrong):
                    with self.assertRaisesRegex(ValueError, "pinned digest"):
                        subject.approved_database(tag, identity, "arm64")


if __name__ == "__main__":
    unittest.main()
