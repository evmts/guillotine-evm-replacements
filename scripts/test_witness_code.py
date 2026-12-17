import csv
import json
from pathlib import Path
import runpy
import tempfile
import unittest

MODULE = runpy.run_path(str(Path(__file__).with_name("witness_code.py")))
ROOT = Path(__file__).resolve().parents[1]
ARCHIVE = ROOT / MODULE["ARCHIVE"]
INPUTS = ROOT / MODULE["INPUTS"]


class VerifiedCodeResults(unittest.TestCase):
    def test_pairing(self):
        panels = MODULE["load"](ARCHIVE, INPUTS)
        self.assertEqual(len(panels), 6)
        self.assertEqual(sum(len(batch) for p in panels.values() for batch in p), 588)
        for (_, name), rounds in panels.items():
            self.assertEqual(len(rounds), 18 if name == "long" else 30)
            for control in ("stock", "current"):
                for clock in (0, 1):
                    MODULE["comparison"](rounds, control, "shared", clock)
        ethrex = panels["ethrex", "main"]
        self.assertEqual(MODULE["comparison"](ethrex, "stock", "shared", 0)[3], 27)
        self.assertGreater(MODULE["comparison"](ethrex, "stock", "shared", 1)[2], 0)

    def test_corruption(self):
        with (ARCHIVE / "samples.csv").open(newline="") as stream:
            data = list(csv.reader(stream))
        manifest = (ARCHIVE / "builds.json").read_text()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)

            def reject(rows, content=manifest):
                (root / "builds.json").write_text(content)
                with (root / "samples.csv").open("w", newline="") as out:
                    csv.writer(out).writerows(rows)
                with self.assertRaises(ValueError):
                    MODULE["load"](root, INPUTS)

            reject(data[:-1])
            reject(data + [data[-1]])
            reject([data[0], data[2], data[1], *data[3:]])
            for column, value in [(1, "long"), (3, "2"), (6, "-1"), (8, "0"), (10, "1"), (-1, "")]:
                rows = [r.copy() for r in data]
                rows[1][column] = value
                reject(rows)
            rows = [r.copy() for r in data]
            next(r for r in rows if r[4] == "shared")[7] = "0"
            reject(rows)
            bad = json.loads(manifest)
            bad["ethrex"]["qualification"]["main"]["26608788"][1] -= 1
            reject(data, json.dumps(bad))

    def test_unequal_pair_ratios(self):
        pairs = [{"a": (1, 1, 0), "b": (2, 2, 1)}, {"a": (10, 10, 1), "b": (5, 5, 0)}]
        self.assertEqual(MODULE["comparison"](pairs, "a", "b", 0)[2:], (25, 1))
        with self.assertRaises(ValueError):
            MODULE["comparison"]([pairs[0], pairs[0]], "a", "b", 0)
