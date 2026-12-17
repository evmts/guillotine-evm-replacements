import copy
import json
from pathlib import Path
import runpy
import unittest

ROOT = Path(__file__).resolve().parents[1]
REPORT = runpy.run_path(str(ROOT / "scripts/linux_witness.py"))


class LinuxWitnessTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.refs = REPORT["references"](ROOT, "sequence")
        archive = ROOT / REPORT["ARCHIVE"] / "sequence.jsonl"
        cls.rows = {}
        for line in archive.read_text().splitlines():
            row = json.loads(line)
            if row["rep"] == 0:
                cls.rows[row["client"], row["arm"]] = row

    def reject(self, row):
        with self.assertRaises(ValueError):
            REPORT["validate"](row, self.refs, "sequence")

    def test_archived_runs(self):
        for name, winners in (("sequence", (4, 3, 0)), ("mixed", (9, 7, 12)), ("fresh", (6, 3, 4))):
            data = REPORT["panel_data"](ROOT, name)
            self.assertEqual(len(data), 60)
            for (client, arm, _), wins in zip(REPORT["CONTROLS"], winners):
                self.assertEqual(REPORT["effect"](data, client, arm, "scored")[1], wins)

    def test_distinguish_stock_from_hash_control(self):
        for old, new in (("stock", "stockhash"), ("stockhash", "stock")):
            row = copy.deepcopy(self.rows["geth", old])
            row["arm"] = new
            self.reject(row)

    def test_coverage_and_commitments(self):
        row = copy.deepcopy(self.rows["geth", "shared"])
        row["coverage"][0] -= 1
        self.reject(row)
        row = copy.deepcopy(self.rows["geth", "shared"])
        row["blocks"][1]["receiptsRoot"] = "0x0"
        self.reject(row)
        row = copy.deepcopy(self.rows["ethrex", "shared"])
        row["blocks"][1] = row["blocks"][1].replace(self.refs[1]["stateRoot"], "0x0")
        self.reject(row)
        row = copy.deepcopy(self.rows["ethrex", "shared"])
        stats = json.loads(row["stderr"][-1].split(" ", 1)[1])
        stats["interpreted"] -= 1
        row["stderr"][-1] = "GUILLOTINE_RUN " + json.dumps(stats)
        self.reject(row)

    def test_cpu_conditions(self):
        row = copy.deepcopy(self.rows["geth", "stock"])
        row["affinity"][-1].append(12)
        self.reject(row)
        row = copy.deepcopy(self.rows["ethrex", "stock"])
        row["load"][-1] = 75
        self.reject(row)
