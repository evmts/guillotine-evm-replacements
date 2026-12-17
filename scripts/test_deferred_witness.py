import copy
import json
import runpy
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
REPORT = runpy.run_path(str(ROOT / "scripts/deferred_witness.py"))


class DeferredWitnessTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        path = ROOT / REPORT["ARCHIVE"] / "sequence.jsonl"
        cls.rows = [json.loads(line) for line in path.read_text().splitlines()]
        cls.refs = REPORT["BASE"]["references"](ROOT, "sequence")

    def test_report_and_wins(self):
        for panel, wins in (("sequence", 9), ("mixed", 10), ("fresh", 7)):
            series = REPORT["panel_data"](ROOT, panel)
            self.assertEqual(len(series), 48)
            _, n, _, _ = REPORT["compare"](series, REPORT["SHARED"], REPORT["LATE_SHARED"])
            self.assertEqual(n, wins)
        report = (ROOT / REPORT["ARCHIVE"] / "README.md").read_text()
        self.assertIn("\n".join(REPORT["table"](ROOT)), report)

    def test_reject_mislabelled_arm_and_missing_qualification(self):
        for field, bad in (("deferred", False), ("client", "geth"), ("arm", "stock")):
            rows = copy.deepcopy(self.rows)
            rows[5][field] = bad
            with self.assertRaises(ValueError):
                REPORT["validate"](rows, self.refs, "sequence")
        with self.assertRaises(ValueError):
            REPORT["validate"](self.rows[6:], self.refs, "sequence")

    def test_reject_wrong_receipts_and_incomplete_execution(self):
        for fault in ("receipt", "coverage", "fallback", "timer"):
            rows = copy.deepcopy(self.rows)
            row = rows[4]
            if fault == "receipt":
                root = self.refs[1]["receiptsRoot"]
                row["blocks"][1] = row["blocks"][1].replace(root, "0x0")
            elif fault == "timer":
                row["end"] = row["t"] + 1
            else:
                stats = json.loads(row["stderr"][-1].split(" ", 1)[1])
                if fault == "coverage":
                    stats["interpreted"] -= 1
                else:
                    stats["failures"] += 1
                row["stderr"][-1] = "GUILLOTINE_RUN " + json.dumps(stats)
            with self.assertRaises(ValueError, msg=fault):
                REPORT["validate"](rows, self.refs, "sequence")
