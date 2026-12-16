import csv
from pathlib import Path
import runpy
import shutil
import tempfile
import unittest

index = runpy.run_path(str(Path(__file__).with_name("render-readme.py")))
archive = index["ROOT"] / index["WITNESS_RESULTS"]


class WitnessResults(unittest.TestCase):
    def test_archive(self):
        rows = index["witness_results"](archive)[-6:]
        self.assertEqual([row.split("|")[-2].strip() for row in rows],
                         ["4/12", "11/12", "9/12", "0/12", "12/12", "1/12"])
        self.assertIn("100.672 | 100.189 | 1.003×", rows[2])
        self.assertIn("49.575 | 50.482 | 0.977×", rows[5])

    def test_incomplete_or_inconsistent_samples(self):
        with (archive / "samples.csv").open() as f:
            header, *rows = csv.reader(f)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            shutil.copy(archive / "inputs.json", root)

            def reject(data):
                with (root / "samples.csv").open("w", newline="") as f:
                    csv.writer(f).writerows([header, *data])
                with self.assertRaises(ValueError):
                    index["witness_results"](root)

            reject(rows[:-1])
            reject(rows + rows[:1])
            reject([rows[1], rows[0], *rows[2:]])
            for slot, column, value in [(0, "position", "1"), (0, "native", "1"),
                                        (1, "interpreted", "0"), (1, "prior_ns", "0"),
                                        (1, "scored_ns", "-1"), (1, "height", "26599538")]:
                with self.subTest(column=column):
                    bad = rows[slot].copy()
                    bad[header.index(column)] = value
                    reject(rows[:slot] + [bad] + rows[slot+1:])
