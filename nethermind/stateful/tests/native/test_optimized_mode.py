"""Check that assert-based verifiers refuse to run with assertions stripped."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

TESTS = Path(__file__).resolve().parents[1]
SCRIPTS = (
    "native/abi.py",
    "native/test_adversarial.py",
    "native/test_lifecycle.py",
    "managed/verify_parity.py",
)


class OptimizedModeTest(unittest.TestCase):
    def test_verifiers_refuse_optimized_mode(self):
        row = {"name": "x", "IsError": False, "gas": 1}
        files = {
            "stock.jsonl": row,
            "guillotine.jsonl": {**row, "gas": 2},
            "events.jsonl": {"native": 0, "compiles": 0, "codeHits": 0},
        }
        with tempfile.TemporaryDirectory() as folder:
            for name, data in files.items():
                (Path(folder) / name).write_text(json.dumps(data) + "\n")
            for script in SCRIPTS:
                with self.subTest(script=script):
                    result = subprocess.run(
                        [sys.executable, "-O", "-B", str(TESTS / script), folder],
                        capture_output=True, text=True,
                    )
                    self.assertNotEqual(result.returncode, 0, result.stdout)
                    self.assertIn("Run without -O", result.stderr)


if __name__ == "__main__":
    unittest.main()
