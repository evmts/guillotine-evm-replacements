import hashlib
import json
from pathlib import Path
import struct
import subprocess
import tempfile
import unittest
from unittest.mock import patch

if __package__:
    from . import geth_witness as runner
else:
    import geth_witness as runner


class WitnessTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = Path(tmp.name)

    def test_pin_covers_unselected_blocks(self):
        stream = self.tmp / "stream"
        data = b"a\nb\nc\n"
        pin = hashlib.sha256(data).hexdigest()
        stream.write_bytes(data)
        with patch.object(runner, "WINDOWS", {pin: 10, "another": 12}):
            self.assertEqual(runner.select(stream, [12]), (pin, {12: b"c\n"}))
            for heights in ([], [9], [10, 13]):
                with self.assertRaisesRegex(ValueError, "outside"):
                    runner.select(stream, heights)
            stream.write_bytes(b"x\nb\nc\n")
            with self.assertRaisesRegex(ValueError, "unrecognized"):
                runner.select(stream, [12])

    def test_frame_banks(self):
        valid = [0, 0, 0, 0, 4, 0]
        raw = struct.pack("=12Q", *valid, *([0] * 6))
        self.assertEqual(runner.coverage(raw, "stock"), tuple(valid))
        for index in (2, 3, 4, *range(6, 12)):
            bad = valid + [0] * 6
            bad[index] += 1
            with self.assertRaises(ValueError):
                runner.coverage(struct.pack("=12Q", *bad), "stock")
        for data in (raw, raw[:-1], raw + b"x", bytes(96)):
            with self.assertRaises(ValueError):
                runner.coverage(data, "guillotine")

    def pair(self, extra=0, **changes):
        witness = self.tmp / "42.rlp"
        witness.write_bytes(b"proof")
        line = json.dumps({"params": [dict(blockHash="h", stateRoot="s", receiptsRoot="r",
                                           gasUsed="0x20", transactions=["tx"])]}).encode()

        def run(args, *, env, **kwargs):
            replacement = env["BENCH_MODE"] == "guillotine"
            counter = Path(env["COVERAGE"])
            self.assertEqual(counter.read_bytes(), bytes(96))
            bank = [1, 2 + (extra if replacement else 0), 0, 0, 4, 0]
            zero = [0] * 6
            counts = zero + bank if replacement else bank + zero
            counter.write_bytes(struct.pack("=12Q", *counts))
            result = dict(number=42, hash="h", stateRoot="s", receiptsRoot="r",
                          gasUsed=32, transactions=1, replacement=replacement)
            result["stats"] = dict.fromkeys(runner.COUNTERS, 0)
            result["stats"].update(replacement=replacement, frames=counts)
            if replacement:
                result["stats"].update(jit_supported=1, jit_enabled_total_sentinel=2**64-1,
                                       native=1, interpreted=sum(bank)-1, wb_frames=sum(bank))
                result.update(changes)
            return subprocess.CompletedProcess(args, 0, json.dumps(result).encode())

        with patch.object(runner.subprocess, "run", side_effect=run):
            return runner.verify("bin", "lib", line, witness, 42, self.tmp)

    def test_matched_nested(self):
        result = self.pair()
        self.assertEqual(result["frames"]["guillotine"], (1, 2, 0, 0, 4, 0))
        self.assertEqual(result["witness_sha256"], hashlib.sha256(b"proof").hexdigest())

    def test_wrong_result(self):
        for key in ("number", "hash", "stateRoot", "receiptsRoot", "gasUsed",
                    "transactions", "replacement"):
            with self.subTest(key=key), self.assertRaisesRegex(ValueError, "result mismatch"):
                self.pair(**{key: 1 if key == "replacement" else 0})

    def test_frame_disagreement(self):
        with self.assertRaisesRegex(ValueError, "frame counts differ"):
            self.pair(extra=1)

    def test_reconcile_tiers(self):
        raw = struct.pack("=12Q", *([0] * 6), 1, 2, 0, 0, 4, 0)
        receipt = dict(self.pair()["stats"]["guillotine"], replacement=True,
                       frames=list(struct.unpack("=12Q", raw)))
        for native in (0, 1, 7):
            stats = dict(receipt, native=native, interpreted=7-native)
            self.assertEqual(runner.execution_stats(stats, "guillotine", raw)[1]["native"], native)
        for key, bad in [("native", True), ("compiled", -1), ("hits", 2**64),
                         ("wb_frames", 6), ("interpreted", 7), ("native", 2),
                         ("frames", [0] * 12), ("replacement", 1), ("jit_supported", 0),
                         ("jit_enabled_total_sentinel", 1), ("unhashed", 1),
                         ("failures", 1), ("compile_failures", 1), ("contention", 1)]:
            with self.subTest(key=key), self.assertRaises(ValueError):
                runner.execution_stats(dict(receipt, **{key: bad}), "guillotine", raw)
        for missing in (None, {}, {k: v for k, v in receipt.items() if k != "failures"}):
            with self.assertRaises(ValueError):
                runner.execution_stats(missing, "guillotine", raw)

    def test_stock_cannot_report_engine_activity(self):
        counts = [1, 2, 0, 0, 4, 0] + [0] * 6
        stats = dict(self.pair()["stats"]["stock"], replacement=False, frames=counts, native=1)
        with self.assertRaisesRegex(ValueError, "activity"):
            runner.execution_stats(stats, "stock", struct.pack("=12Q", *counts))
