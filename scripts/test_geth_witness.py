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

    def pair(self, extra=0, *, pairs=None, order=None, **changes):
        witness = self.tmp / "42.rlp"
        witness.write_bytes(b"proof")
        line = json.dumps({"params": [dict(blockHash="h", stateRoot="s", receiptsRoot="r",
                                           gasUsed="0x20", transactions=["tx"])]}).encode()

        def run(args, *, env, **kwargs):
            replacement = env["BENCH_MODE"] == "guillotine"
            self.assertEqual("--timed" in args, pairs is not None)
            if order is not None:
                order.append(env["BENCH_MODE"])
            counter = Path(env["COVERAGE"])
            self.assertEqual(counter.read_bytes(), bytes(96))
            bank = [1, 2 + (extra if replacement else 0), 0, 0, 4, 0]
            zero = [0] * 6
            counts = zero + bank if replacement else bank + zero
            counter.write_bytes(struct.pack("=12Q", *counts))
            result = dict(number=42, hash="h", stateRoot="s", receiptsRoot="r",
                          gasUsed=32, transactions=1, replacement=replacement)
            if pairs is not None:
                result["timing"] = dict(process_ns=2 if replacement else 5, validate_ns=1)
            result["stats"] = dict.fromkeys(runner.COUNTERS, 0)
            result["stats"].update(replacement=replacement, frames=counts)
            if replacement:
                result["stats"].update(jit_supported=1, jit_enabled_total_sentinel=2**64-1,
                                       native=1, interpreted=sum(bank)-1, wb_frames=sum(bank))
                result.update(changes)
            return subprocess.CompletedProcess(args, 0, json.dumps(result).encode())

        with patch.object(runner.subprocess, "run", side_effect=run):
            if pairs is not None:
                return runner.paired_replay("bin", "lib", [(42, line, witness)], self.tmp, pairs)
            return runner.verify("bin", "lib", line, witness, 42, self.tmp)

    def test_timed_orders_and_total(self):
        order = []
        results = self.pair(pairs=2, order=order)["pairs"]
        self.assertEqual(order, ["stock", "guillotine", "guillotine", "stock"])
        self.assertEqual([r["first"] for r in results], ["stock", "guillotine"])
        for result in results:
            self.assertEqual(result["stock_over_guillotine"], 2)
            self.assertEqual(result["prior_blocks"], [])
        self.assertNotIn("timing", self.pair())

    def test_timed_rejects_bad_samples(self):
        for pairs in (-2, 0, 1, 3):
            with self.assertRaisesRegex(ValueError, "even"):
                self.pair(pairs=pairs)
        for bad in (None, {}, {"process_ns": 1}, {"process_ns": 1, "validate_ns": 2, "other": 3},
                    *[dict(process_ns=v, validate_ns=1) for v in (0, True, -1, 1.2)]):
            with self.subTest(bad=bad), self.assertRaisesRegex(ValueError, "invalid timing"):
                self.pair(pairs=2, timing=bad)
        with self.assertRaisesRegex(ValueError, "result mismatch"):
            self.pair(pairs=2, receiptsRoot="wrong")
        with self.assertRaisesRegex(ValueError, "frame counts"):
            self.pair(pairs=2, extra=1)

    def test_only_evaluation_timed_and_stable(self):
        def row(n, a, b, pin="proof"):
            return dict(number=n, witness_sha256=pin, frames={},
                        timing=dict(stock=dict(process_ns=a, validate_ns=1),
                                    guillotine=dict(process_ns=b, validate_ns=1)))
        one = [row(1, 9000, 3), row(2, 5, 2)]
        with patch.object(runner, "verify_sequence", return_value=one):
            samples = runner.paired_replay("bin", "lib", [], self.tmp, 2)["pairs"]
            self.assertEqual(samples[0]["stock_over_guillotine"], 2)
            self.assertEqual(samples[0]["prior_blocks"], one[:1])
        changed = [row(1, 9000, 3, "other"), one[1]]
        with patch.object(runner, "verify_sequence", side_effect=[one, changed]):
            with self.assertRaisesRegex(ValueError, "between pairs"):
                runner.paired_replay("bin", "lib", [], self.tmp, 2)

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

    def test_distinct_prior_transactions(self):
        def block(tx):
            return json.dumps({"params": [{"transactions": [tx]}]})
        a, b, c = map(block, ["0xaa", "0xbb", "0xcc"])
        runner.check_split({1: a, 2: b}, {3: c})
        for prior in ({}, {2: b, 1: a}, {4: a}, {3: a}, {1: a, 2: a}, {1: block("0xCC")}):
            with self.subTest(prior=prior), self.assertRaises(ValueError):
                runner.check_split(prior, {3: c})

    def test_prior_pin_separate_from_evaluation(self):
        path = self.tmp / "prior"
        path.write_bytes(b"prior\n")
        with patch.object(runner, "PRIORS", {runner.digest(path): 1}):
            self.assertEqual(runner.select(path, [1], prior=True)[1], {1: b"prior\n"})
            with self.assertRaisesRegex(ValueError, "unrecognized"):
                runner.select(path, [1])

    def test_sequence_deltas(self):
        row = self.pair()
        frames = [0] * 6 + list(row["frames"]["guillotine"])
        first = dict(row["stats"]["guillotine"], frames=frames, replacement=True, peak_slots=5)
        second = dict(first, native=2, interpreted=12, wb_frames=14, frames=[2*x for x in frames])
        counts, values = runner.block_stats(second, first, "guillotine")
        self.assertEqual(counts, row["frames"]["guillotine"])
        self.assertEqual((values["native"], values["interpreted"], values["peak_slots"]), (1, 6, 5))
        for changes in (dict(native=0, interpreted=14), dict(native=True), dict(wb_frames=13),
                        dict(frames=frames), dict(frames=[0]*12), dict(frames=frames+[1])):
            with self.subTest(changes=changes), self.assertRaises(ValueError):
                runner.block_stats(dict(second, **changes), first, "guillotine")

    def test_sequence_truncation_and_final_coverage(self):
        line = json.dumps({"params": [dict(blockHash="h", stateRoot="s", receiptsRoot="r",
                                           gasUsed="0x20", transactions=[])]}).encode()
        proof = self.tmp / "proof"
        proof.write_bytes(b"rlp")
        inputs = [(1, line, proof), (2, line, proof)]
        with patch.object(runner.subprocess, "run") as proc:
            proc.return_value.stdout = b"{}\n"
            with self.assertRaisesRegex(ValueError, "block count"):
                runner.verify_sequence("bin", "lib", inputs, self.tmp)
            records = []
            for i in (1, 2):
                stats = dict.fromkeys(runner.COUNTERS, 0)
                stats.update(replacement=False, frames=[0]*4 + [4*i] + [0]*7)
                records.append(json.dumps(dict(number=i, hash="h", stateRoot="s", receiptsRoot="r",
                                               gasUsed=32, transactions=0, replacement=False, stats=stats)))
            proc.return_value.stdout = "\n".join(records).encode()
            with self.assertRaisesRegex(ValueError, "coverage file"):
                runner.verify_sequence("bin", "lib", inputs, self.tmp)
