import csv
from pathlib import Path
import runpy
import tempfile
import unittest

index = runpy.run_path(str(Path(__file__).with_name("render-readme.py")))


class GoResults(unittest.TestCase):
    def test_recorded_results(self):
        text = "\n".join(index["go_results"](index["ROOT"] / index["GO_RESULTS"]))
        self.assertEqual(text.count("| Geth |"), 7)
        self.assertEqual(text.count("| Erigon |"), 7)
        self.assertIn("0.866× | 0/8", text)

    def test_invalid_samples(self):
        with (index["ROOT"] / index["GO_RESULTS"] / "samples.csv").open() as stream:
            header, *rows = csv.reader(stream)
        with tempfile.TemporaryDirectory() as tmp:
            def reject(data):
                with (Path(tmp) / "samples.csv").open("w", newline="") as stream:
                    csv.writer(stream).writerows([header, *data])
                with self.assertRaises(ValueError):
                    index["go_results"](Path(tmp))

            reject(rows[:-1])
            reject(rows + [rows[0]])
            for column, value in [("position", "1"), ("ns", "nan"),
                                  ("coverage_hex", "00" * 96), ("coverage_hex", "00"),
                                  ("coverage_hex", rows[1][-1])]:
                with self.subTest(column=column):
                    first = rows[0].copy()
                    first[header.index(column)] = value
                    reject([first, *rows[1:]])
