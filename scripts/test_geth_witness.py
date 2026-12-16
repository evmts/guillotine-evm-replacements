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
            if replacement:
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
