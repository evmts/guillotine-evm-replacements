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

    def test_followup_vs_default_and_with_warmup(self):
        panels = MODULE["followup"](ROOT)
        self.assertEqual(sum(len(batch) for p in panels.values() for batch in p), 168)
        for client, expected, inclusive, wins in [
            ("geth", -3.54, -2.99, 23), ("ethrex", -3.59, -1.63, 24)
        ]:
            rounds = panels[client, "followup"]
            self.assertEqual(len(rounds), 24)
            result = MODULE["comparison"](rounds, "stock", "shared", 0)
            self.assertEqual((round(result[2], 2), result[3]), (expected, wins))
            self.assertEqual(round(MODULE["comparison"](rounds, "stock", "shared", 1)[2], 2), inclusive)
            if client == "ethrex":
                change = MODULE["comparison"](rounds, "separate", "shared", 0)[2]
                self.assertEqual(round(change, 2), -9.58)

    def test_followup_integrity(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            previous = root / MODULE["ARCHIVE"]
            previous.mkdir(parents=True)
            (previous / "builds.json").write_bytes((ARCHIVE / "builds.json").read_bytes())
            folder = root / MODULE["FOLLOWUP"]
            folder.mkdir()
            for name in ("inputs.json", "builds.json", "samples.csv"):
                (folder / name).write_bytes((ROOT / MODULE["FOLLOWUP"] / name).read_bytes())
            MODULE["followup"](root)

            def reject(name, data):
                file = folder / name
                original = file.read_bytes()
                file.write_text(data)
                with self.assertRaises(ValueError):
                    MODULE["followup"](root)
                file.write_bytes(original)

            inputs = json.loads((folder / "inputs.json").read_text())
            block = inputs["blocks"]["26608673"]
            for field, bad in (("parent", "wrong"), ("transactions", 0), ("frames", [2120])):
                old = block[field]
                block[field] = bad
                reject("inputs.json", json.dumps(inputs))
                block[field] = old
            builds = json.loads((folder / "builds.json").read_text())
            builds["geth"]["binaries"]["driver"] = "different"
            reject("builds.json", json.dumps(builds))
            rows = (folder / "samples.csv").read_text().splitlines(keepends=True)
            reject("samples.csv", "".join(rows[:-1]))
            rows[1], rows[2] = rows[2], rows[1]
            reject("samples.csv", "".join(rows))
