import itertools
import json
from collections import Counter
from pathlib import Path
import runpy
import unittest

ROOT = Path(__file__).resolve().parents[1]
REPORT = runpy.run_path(str(ROOT / "scripts/point_report.py"))
RUN = REPORT["RUN"]
DATA = REPORT["APPLE"]["references"](ROOT)


class VerifierTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.keys = list(RUN["schedule"]())
        cls.raw = (ROOT / REPORT["PATH"] / "m5.jsonl").read_bytes().splitlines()

    def test_balanced_positions_and_direction(self):
        self.assertEqual(len(self.keys), 124)
        cells = {"control", "native", "provider", "vm", "combined"}
        for client in RUN["CLIENTS"]:
            orders = [[v for _, c, i, v in self.keys if c == client and i == r] for r in range(10)]
            for order in orders:
                self.assertEqual(set(order), cells)
            for position in zip(*orders):
                self.assertEqual(Counter(position), Counter({v: 2 for v in cells}))
            neighbors = Counter(p for order in orders for p in zip(order, order[1:]))
            for a, b in itertools.permutations(cells, 2):
                self.assertEqual(neighbors[a, b], 2)
                self.assertEqual(sum(order.index(a) < order.index(b) for order in orders), 5)

    def case(self, client, cell):
        key = ("ten", client, 0, cell)
        return key, json.loads(self.raw[self.keys.index(key)])

    def test_bad_proof_accounting(self):
        for client in RUN["CLIENTS"]:
            for cell in ("combined", "provider"):
                key, row = self.case(client, cell)
                tag = "POINT point 1 1 1 0"
                row["stderr"].remove(tag)
                for bad in ([], [tag, tag], ["POINT client 1 0 1 0"], ["POINT point 1 0 1 0"],
                            ["POINT point 0 0 0 0"], ["POINT point 1 1 0 1"]):
                    with self.assertRaises(ValueError):
                        RUN["check"](row | {"stderr": row["stderr"] + bad}, DATA, key)

    def test_wrong_stock_provenance(self):
        for client in RUN["CLIENTS"]:
            key, row = self.case(client, "control")
            with self.assertRaises(ValueError):
                RUN["check"](row | {"stderr": ["POINT client 1 0 1 0"]}, DATA, key)
            with self.assertRaises(ValueError):
                RUN["check"](row | {"exit": 1}, DATA, key)

    def test_bad_identity_and_fallback(self):
        for name in ("gasUsed", "stateRoot", "receiptsRoot", "transactions"):
            key, row = self.case("geth", "combined")
            self.assertIn(name, row["blocks"][1])
            row["blocks"][1][name] = None
            with self.assertRaises(ValueError):
                RUN["check"](row, DATA, key)
        key, row = self.case("ethrex", "combined")
        counters = json.loads(row["stderr"][-1].split(" ", 1)[1])
        counters["failures"] += 1
        row["stderr"][-1] = "GUILLOTINE_RUN " + json.dumps(counters)
        with self.assertRaises(ValueError):
            RUN["check"](row, DATA, key)

    def test_complete_nonoverlapping_order(self):
        raw = self.raw
        r = json.loads(raw[1])
        r["t"] = json.loads(raw[0])["end"] - 1
        for lines in (raw[:-1], raw[::-1], [raw[0], json.dumps(r), *raw[2:]]):
            with self.assertRaises(ValueError):
                REPORT["audit"](lines, DATA)

    def test_duplicate_fields_cannot_hide_a_failed_process(self):
        raw = self.raw[0].lstrip()
        self.assertTrue(raw.startswith(b"{"))
        duplicate = b'{"exit":1,' + raw[1:]
        with self.assertRaisesRegex(ValueError, "duplicate.*exit"):
            REPORT["audit"]([duplicate, *self.raw[1:]], DATA)

    def test_archives(self):
        for host in REPORT["HOSTS"]:
            scores = REPORT["read"](ROOT, host)
            self.assertEqual(len(scores), 100)
            for client in RUN["CLIENTS"]:
                for _, base, trial in REPORT["CONTRASTS"]:
                    c = REPORT["compare"](scores, client, base, trial)
                    self.assertLessEqual(c["left"], c["delta"])
                    self.assertLessEqual(c["delta"], c["right"])
