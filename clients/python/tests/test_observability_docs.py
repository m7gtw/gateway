"""The documentation page of the observability helpers names only shipped methods.

The page lives in the documentation, which is not part of the public
repository: test_*_docs.py files are not exported and run in the private gate.
"""
from pathlib import Path
import re
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from m7gtw_prompts.observability import ObservabilityClient


class DocumentedCallsTests(unittest.TestCase):
    def test_reader_page_names_only_shipped_methods(self):
        # docs/public-trace-api.md shows the helpers as gw.<method>(...):
        # each must exist, so the page cannot drift from the client.
        page = (Path(__file__).resolve().parents[3] / "docs" / "public-trace-api.md").read_text(encoding="utf-8")
        python = "\n".join(re.findall(r"```python\n(.*?)```", page, re.S))
        called = set(re.findall(r"\bgw\.([a-z_]+)\(", python))
        self.assertTrue(called)
        for name in called:
            self.assertTrue(callable(getattr(ObservabilityClient, name, None)), name)


if __name__ == "__main__":
    unittest.main()
