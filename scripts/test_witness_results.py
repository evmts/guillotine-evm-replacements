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


class SequenceResults(unittest.TestCase):
    source = archive.parent / 'mainnet-sequence-20261216'

    def test_report_both_preludes_and_include_their_cost(self):
        table = index["sequence_results"](self.source)
        self.assertEqual(len([r for r in table if "/24 |" in r]), 4)
        self.assertIn("84.230 | 85.041 | 0.996× | 9/24 | 0.961×", table[-4])
        self.assertIn("80.945 | 80.823 | 1.004× | 14/24 | 0.999×", table[-3])
        self.assertIn("59.712 | 63.478 | 0.943× | 0/24 | 0.894×", table[-2])
        self.assertIn("59.028 | 61.597 | 0.964× | 1/24 | 0.998×", table[-1])

    def test_reject_invalid_schedule_times_and_coverage(self):
        with (self.source / 'samples.csv').open() as stream:
            header, *rows = csv.reader(stream)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            shutil.copy(self.source / "inputs.json", root)

            def reject(samples):
                with (root / "samples.csv").open("w", newline="") as stream:
                    csv.writer(stream).writerows([header, *samples])
                with self.assertRaises(ValueError):
                    index["sequence_results"](root)

            reject(rows[:-1])
            reject(rows + rows[:1])
            reject(rows[:2] + rows[:2] + rows[4:])
            changed = rows[0].copy()
            changed[header.index("interpreted")] = "2875"
            changed[header.index("native")] = "1"
            reject([changed, *rows[1:]])
            flipped = [rows[1].copy(), rows[0].copy()]
            for i, row in enumerate(flipped):
                row[header.index("position")] = str(i)
            reject(flipped + rows[2:])
            reject([rows[1], rows[0], *rows[2:]])
            for i, col, value in [(0, 'ns_26599886', '12'), (0, 'ns_26608788', ''),
                                  (96, 'ns_26608789', '0'), (96, 'ns_26608602', '-1'),
                                  (0, 'interpreted', '2875'), (1, 'native', '1'),
                                  (1, 'engine', 'guillotine'), (1, 'round', '23')]:
                with self.subTest(column=col):
                    changed = rows[i].copy()
                    changed[header.index(col)] = value
                    reject(rows[:i] + [changed] + rows[i+1:])
