import runpy
import struct
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

runner = runpy.run_path(str(Path(__file__).with_name("go-stateful-pairs.py")))


class GoPairs(unittest.TestCase):
    def test_active_bank_only(self):
        stock = struct.pack("=12Q", 7, 28, *([0] * 10))
        self.assertEqual(runner["coverage"](stock, "stock"), (7, 28))
        self.assertEqual(runner["coverage"](stock[48:] + stock[:48], "guillotine"), (7, 28))
        for raw in (stock, bytes(96), stock[:48] * 2):
            with self.assertRaises(ValueError):
                runner["coverage"](raw, "guillotine")

    def test_missing_or_extra_frames(self):
        check = runner["checked_counts"]
        for left, right in [((10, 40), (10, 39)), ((10, 39), (10, 39)), ((1, 4), (1, 4))]:
            with self.assertRaises(ValueError):
                check("NestedStorageD4", dict(stock=left, guillotine=right), 10)
        with self.assertRaises(ValueError):
            check("MultiInitcodeCreate", dict(stock=(12, 0), guillotine=(12, 0)), 10)

    def test_exact_frame_counts_including_setup(self):
        check = runner["checked_counts"]
        for case, iters, roots, nested in [
                ("ERC20Transfer", 1, 4, 0), ("ERC20Transfer", 10, 17, 0),
                ("Repeated16KiB", 1, 2, 0), ("Repeated16KiB", 10, 13, 0),
                ("NestedStorageD4", 10, 13, 52), ("Nested16KiBD4", 1, 2, 8),
                ("MultiInitcodeCreate", 1, 3, 2), ("MultiInitcodeCreate", 10, 15, 13)]:
            with self.subTest(case=case, iterations=iters):
                pair = dict.fromkeys(("stock", "guillotine"), (roots, nested))
                self.assertEqual(check(case, pair, iters), (roots, nested))
                for delta in (-1, 1):
                    for bad in ((roots + delta, nested), (roots, nested + delta)):
                        with self.assertRaises(ValueError):
                            check(case, dict.fromkeys(pair, bad), iters)

    def test_rejects_missing_mismatched_and_duplicate_timings(self):
        line = "BenchmarkStatefulWorkloads/Repeated16KiB-2 100 12.3 ns/op 10 B/op\n"
        self.assertEqual(runner["timing"](line, "Repeated16KiB", 100), 12.3)
        for text in ("", line + line, line.replace("100 ", "99 "), line.replace("12.3", "0"),
                     line.replace("Repeated16KiB", "ERC20Transfer")):
            with self.assertRaises(ValueError):
                runner["timing"](text, "Repeated16KiB", 100)

    def test_rejects_changed_receipt_or_coverage(self):
        text = ("parity direct-log-batch sig=123\nparity direct-warm-revert val=42\n"
                "--- PASS: TestDifferentialStateParity (0.01s)\n")
        qualify = runner["qualify"]
        for second in [(text.replace("123", "999"), (5, 3)), (text, (5, 2)), ("", (5, 3))]:
            with patch.dict(qualify.__globals__, sample=lambda a, l, m, f: (
                    (text, (5, 3)) if m == "stock" else second)):
                with self.assertRaises(ValueError):
                    qualify(SimpleNamespace())


if __name__ == "__main__":
    unittest.main()
