import copy
import itertools
import json
from pathlib import Path
import runpy
import unittest
from collections import Counter

ROOT = Path(__file__).resolve().parents[1]
REPORT = runpy.run_path(str(ROOT / "scripts/engine_report.py"))
RUN = REPORT["RUN"]
OLD = RUN["AUDIT"]


class TransitionTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.data = OLD["references"](ROOT)
        cls.previous = json.loads((ROOT / OLD["ARCHIVE"] / "native.json").read_bytes())
        cls.rows = {}
        for line in (ROOT / OLD["ARCHIVE"] / "samples.jsonl").read_bytes().splitlines():
            row = json.loads(line)
            cls.rows[row["panel"], row["client"], row["rep"], row["arm"]] = row

    def setUp(self):
        self.check = RUN["Check"](self.data, REPORT["ENGINE"], self.previous)

    def item(self, key):
        panel, client, rep, arm, mode = key
        row = copy.deepcopy(self.rows[panel, client, rep, mode])
        return dict(arm=arm, sha256=self.check.vm[arm], row=row)

    def test_balanced_permutations(self):
        order = list(RUN["schedule"]())
        self.assertEqual(len(order), 184)
        self.assertEqual(len(set(order)), 184)
        self.assertTrue(all(k[2] == -1 for k in order[:40]))
        self.assertTrue(all(k[2] >= 0 for k in order[40:]))
        for panel, client in itertools.product(RUN["TIMED"], RUN["CLIENTS"]):
            arms = [tuple(a for p, c, i, a, _ in order if (p, c, i) == (panel, client, n))
                    for n in range(12)]
            self.assertEqual(Counter(arms), Counter({q: 2 for q in itertools.permutations(RUN["ARMS"])}))

    def test_reject_order_hash_and_partial_replay(self):
        key = ("ten", "geth", -1, "current", "verify")
        self.assertRaises(ValueError, RUN["audit"], [], self.data, REPORT["ENGINE"], self.previous)
        self.assertRaises(ValueError, RUN["Check"], self.data, self.check.vm["previous"], self.previous)
        for k, v in (("arm", "previous"), ("sha256", self.check.vm["previous"])):
            item = self.item(key)
            item[k] = v
            self.assertRaises(ValueError, self.check.record, key, item)
        self.check.record(key, self.item(key))
        self.assertRaises(ValueError, self.check.record, key, self.item(key))

    def test_reject_geth_receipt_and_execution_faults(self):
        key = ("sequence", "geth", -1, "current", "verify")
        for k in ("receiptsRoot", "stateRoot", "gasUsed", "compile_failures", "contention"):
            item = self.item(key)
            block = item["row"]["blocks"][-1]
            if k in block:
                block[k] = "wrong"
            else:
                block["stats"][k] += 1
            check = RUN["Check"](self.data, REPORT["ENGINE"], self.previous)
            self.assertRaises(ValueError, check.record, key, item)

    def test_reject_redistributed_ethrex_frames_after_qualification(self):
        key = ("sequence", "ethrex", -1, "current", "verify")
        self.check.record(key, self.item(key))
        key = ("sequence", "ethrex", 0, "current", "shared")
        item = self.item(key)
        row = item["row"]
        elapsed = row["end"] - row["t"]
        row["t"] = self.check.end + 1
        row["end"] = row["t"] + elapsed
        output = row["stderr"]
        stats = json.loads(output[-1].split(" ", 1)[1])
        stats["native"] -= 1
        stats["interpreted"] += 1
        output[-1] = "GUILLOTINE_RUN " + json.dumps(stats)
        self.assertRaises(ValueError, self.check.record, key, item)

    def test_published_results_are_recoverable(self):
        report = (ROOT / REPORT["PATH"] / "README.md").read_text()
        for host in REPORT["HOSTS"]:
            scores = REPORT["read"](ROOT, host)
            self.assertEqual(len(scores), 144)
            self.assertIn(REPORT["tables"](scores), report)
            for panel, client, arm in itertools.product(RUN["TIMED"], RUN["CLIENTS"],
                                                        ("previous", "stock")):
                points = REPORT["comparison"](scores, panel, client, arm)
                self.assertLessEqual(points["left"], points["right"])
                self.assertTrue(0 <= points["wins"] <= 12)
