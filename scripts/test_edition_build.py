"""Deterministic distribution wiring checks; Go tests exercise generated content."""
from pathlib import Path
import json
import unittest
ROOT=Path(__file__).resolve().parents[1]
class EditionBuild(unittest.TestCase):
    def test_distribution_profiles_come_from_compiled_generator(self):
        docker=(ROOT/'Dockerfile').read_text()
        self.assertIn('go run ./cmd/edition -out /edition',docker)
        self.assertIn('COPY --from=build /edition/config/gateway.yaml /etc/gateway/config.yaml',docker)
        # The documentation site is published apart from the gateway:
        # no artifact builds, embeds or copies it.
        self.assertNotIn('docs-site',docker)
        for filename in ('scripts/build-gateway.sh','scripts/package-npx.sh'):
            text=(ROOT/filename).read_text()
            self.assertIn('go run ./cmd/edition -out',text)
            self.assertNotIn('docs-site',text)
        package=json.loads((ROOT/'deploy/npx/package.json').read_text())
        self.assertIn('config/edition-defaults.json',package['files'])
    def test_offline_fixed_profile_stays_distinct(self):
        import sys
        sys.path.insert(0,str(ROOT/'scripts'))
        import offline_bundle as bundle
        self.assertEqual(bundle.sha256(ROOT/'deploy/offline/gateway.yaml'),bundle.BOOTSTRAP_CONFIG_SHA256)
        self.assertTrue({'config/defaults.yaml','config/edition-defaults.json','config/gateway.yaml'}<=bundle.FILES)
        source=(ROOT/'scripts/prepare-offline-bundle.py').read_text()
        self.assertIn('image_edition(image["id"]) == edition',source)
        self.assertIn('"--network", "none"',source)
        self.assertIn('"--force", "--volumes", owned_id',source)
if __name__=='__main__': unittest.main()
