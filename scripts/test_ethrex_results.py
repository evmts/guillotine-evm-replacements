import runpy
import tempfile
import unittest
from pathlib import Path

renderer = runpy.run_path(str(Path(__file__).with_name("render-readme.py")))
results = renderer["ROOT"] / renderer["ETHREX_RESULTS"]


class EthrexResults(unittest.TestCase):
    def test_index_matches_the_measured_pairs(self):
        lines = renderer["ethrex_results"](results)
        self.assertEqual(sum(line.endswith("12/12 |") for line in lines), 14)
        self.assertIn("| large | 1,192.8 | 781.8 | 1.54× | 12/12 |", lines)
        self.assertIn("| compute_storage_jit | 10,638.3 | 980.9 | 10.84× | 12/12 |", lines)

    def test_rejects_partial_duplicate_or_invalid_evidence(self):
        with tempfile.TemporaryDirectory() as directory:
            folder = Path(directory)
            for name in ("samples.csv", "receipts.jsonl"):
                (folder / name).write_bytes((results / name).read_bytes())
            for name, old, new in [
                ("samples.csv", ",stock before after,", ",after before stock,"),
                ("samples.csv", ",10000,", ",9999,"),
                ("samples.csv", ",2911.35,", ",nan,"),
                ("receipts.jsonl", '"failures": 0', '"failures": 1'),
                ("receipts.jsonl", '"frames": 230000', '"frames": 229999'),
            ]:
                path = folder / name
                original = path.read_text()
                self.assertIn(old, original)
                lines = original.splitlines(keepends=True)
                for changed in (original.replace(old, new, 1), "".join(lines[:-1]), original + lines[-1]):
                    with self.subTest(name=name, field=old):
                        path.write_text(changed)
                        with self.assertRaises(ValueError):
                            renderer["ethrex_results"](folder)
                path.write_text(original)


if __name__ == "__main__":
    unittest.main()
