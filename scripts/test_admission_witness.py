import copy
import json
import runpy
import unittest
from collections import Counter
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
REPORT = runpy.run_path(str(ROOT / "scripts/admission_witness.py"))


class AdmissionWitnessTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        archive = ROOT / REPORT["ARCHIVE"]
        cls.rows = [json.loads(line) for line in (archive / "sequence.jsonl").read_text().splitlines()]
        cls.refs = REPORT["BASE"]["references"](ROOT, "sequence")

    def test_balanced_controls(self):
        for panel in REPORT["PANELS"]:
            data = REPORT["panel_data"](ROOT, panel)
            self.assertEqual(len(data), 100)
            for client in ("geth", "ethrex"):
                positions = Counter()
                for rep in range(10):
                    order = sorted((v["order"], key) for (c, i, key), v in data.items()
                                   if c == client and i == rep)
                    positions.update((j, key) for j, (_, key) in enumerate(order))
                self.assertEqual(len(positions), 25)
                self.assertEqual(set(positions.values()), {2})

    def test_counter_carryover(self):
        archive = ROOT / REPORT["ARCHIVE"]
        rows = [json.loads(line) for line in (archive / "mixed.jsonl").read_text().splitlines()]
        excluded = json.loads((archive / "builds.json").read_text())["panels"]["mixed"]["excluded"]
        check = REPORT["check_exclusions"]
        check(excluded, rows, "mixed")
        with self.assertRaises(ValueError):
            check(excluded[:1], rows, "mixed")
        excluded[1]["retry"][0][10] -= 1
        with self.assertRaises(ValueError):
            check(excluded, rows, "mixed")

    def test_tables(self):
        text = (ROOT / REPORT["ARCHIVE"] / "README.md").read_text()
        self.assertIn(REPORT["render"](ROOT), text)

    def test_reject_invalid_measurements(self):
        def reject(index, mutate):
            rows = copy.deepcopy(self.rows)
            mutate(rows[index])
            with self.assertRaises(ValueError):
                REPORT["validate"](rows, self.refs, "sequence")

        index = next(i for i, r in enumerate(self.rows)
                     if r["client"] == "geth" and r["policy"] == 8 and r["rep"] >= 0)
        reject(index, lambda r: r.update(markers=[0]))
        reject(index, lambda r: r.update(markers=[]))
        reject(index, lambda r: r.update(vm="common.so"))
        reject(index, lambda r: r.update(policy=0))
        reject(index, lambda r: r.update(rep=-1))
        reject(index, lambda r: r.update(affinity=[[8, 9, 10, 11], [7]]))
        reject(index, lambda r: r.update(t=0))
        reject(index, lambda r: r.update(end=r["t"] + 1))
        reject(index, lambda r: r["blocks"][1].update(receiptsRoot="0x0"))
        reject(index, lambda r: r["blocks"][1].update(replacement=False))
        reject(index, lambda r: r["coverage"].__setitem__(0, -1))
        eth = next(i for i, r in enumerate(self.rows)
                   if r["client"] == "ethrex" and r["policy"] == 0)
        reject(eth, lambda r: r.update(binary="adapter-iso"))
        reject(eth, lambda r: r["stderr"].pop())
        reject(eth, lambda r: r["blocks"].__setitem__(2, r["blocks"][1]))
        reject(eth, lambda r: r.update(stderr=r["stderr"] + ["unexpected"]))
        with self.assertRaises(ValueError):
            REPORT["validate"](self.rows[:-1], self.refs, "sequence")
