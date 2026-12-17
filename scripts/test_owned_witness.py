import copy
import json
import runpy
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
REPORT = runpy.run_path(str(ROOT / "scripts/owned_witness.py"))
ARCHIVE = ROOT / REPORT["ARCHIVE"]


class OwnedWitnessTests(unittest.TestCase):
    def test_archived_runs(self):
        for panel, count in (("sequence", 192), ("mixed", 144)):
            rows = REPORT["panel_data"](ROOT, panel)
            self.assertEqual(len(rows), count)
            for client in ("geth", "ethrex"):
                for control in ("current", "stock"):
                    for clock in ("scored", "all"):
                        REPORT["effect"](rows, client, control, clock)

    def setUp(self):
        self.refs = REPORT["references"](ROOT, "sequence")
        self.rows = {}
        with (ARCHIVE / "sequence.jsonl").open() as fp:
            for line in fp:
                row = json.loads(line)
                if row["rep"] == 0 and row["arm"] == "shared":
                    self.rows[row["client"]] = row
                if len(self.rows) == 2:
                    break

    def reject(self, row):
        with self.assertRaises(ValueError):
            REPORT["validate"](row, self.refs, "sequence")

    def test_geth_rejects_changed_root_and_missing_frames(self):
        row = copy.deepcopy(self.rows["geth"])
        row["blocks"][1]["receiptsRoot"] = "0x0"
        self.reject(row)
        self.rows["geth"]["coverage"][0] += 1
        self.reject(self.rows["geth"])

    def test_ethrex_rejects_incomplete_timed_sharing(self):
        for check in ("148 0 1079 1079 0", "147 1079 0 1079 11389741"):
            row = copy.deepcopy(self.rows["ethrex"])
            row["stderr"][0] = "WITNESS_CODE " + check
            self.reject(row)

    def test_ethrex_rejects_changed_gas_and_vm_errors(self):
        row = copy.deepcopy(self.rows["ethrex"])
        fields = row["blocks"][1].split()
        fields[4] = "0"
        row["blocks"][1] = " ".join(fields)
        self.reject(row)
        row = self.rows["ethrex"]
        stats = json.loads(row["stderr"][-1].split(" ", 1)[1])
        stats["failures"] += 1
        row["stderr"][-1] = "GUILLOTINE_RUN " + json.dumps(stats)
        self.reject(row)

    def test_geth_rejects_missing_code_accounting(self):
        row = self.rows["geth"]
        row["blocks"][2]["timing"]["Checks"][1] += 1
        self.reject(row)
