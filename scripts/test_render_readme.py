"""Check the exact command documented in METHOD.md without overwriting the index."""

from pathlib import Path
import subprocess
import sys
import unittest


class PublishedIndex(unittest.TestCase):
    def test_checked_in_index_matches_the_recorded_results(self):
        root = Path(__file__).resolve().parents[1]
        report = subprocess.run(
            [sys.executable, "scripts/render-readme.py"], cwd=root,
            stdout=subprocess.PIPE, check=True, timeout=30,
        )
        self.assertEqual(report.stdout, (root / "README.md").read_bytes())
