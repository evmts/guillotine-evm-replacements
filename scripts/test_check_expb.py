import hashlib
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

if __package__:
    from . import check_expb as gate
else:
    import check_expb as gate


class ReplayTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)

    def write(self, name, rows):
        data = b"".join(json.dumps(r).encode() + b"\n" for r in rows)
        (self.root / name).write_bytes(data)
        return hashlib.sha256(data).hexdigest()

    def segment(self, role, height, parent, tx, seen, head="next"):
        block = dict(blockNumber=hex(height), blockHash="next", parentHash=parent,
                     gasUsed="0x1", stateRoot="state", receiptsRoot="receipts",
                     transactions=[tx])
        pins = {
            "payloads.jsonl": self.write("payloads.jsonl", [dict(id=height, params=[block])]),
            "fcus.jsonl": self.write("fcus.jsonl", [dict(id=height, params=[dict(headBlockHash=head)])]),
        }
        with patch.dict(gate.PINS, {role: pins}):
            return gate.window(self.root, role, height, 1, parent, seen)

    def test_signed_bytes_overlap_despite_distinct_hex_case(self):
        seen = set()
        train = self.segment("train", 1, "prior", "0xabcdef", seen)
        with self.assertRaisesRegex(ValueError, "duplicate signed"):
            self.segment("score", 2, train[-1]["hash"], "0xABCDEF", seen)

    def test_wrong_head(self):
        with self.assertRaisesRegex(ValueError, "fork choice"):
            self.segment("score", 2, "parent", "0x33", set(), head="other")

    def test_hash_checked_at_end_of_stream(self):
        pin = self.write("records", [1, 2])
        self.write("records", [1, 3])
        with self.assertRaisesRegex(ValueError, "frozen replay"):
            list(gate.records(self.root / "records", pin))

    def test_require_complete_matching_headers_and_receipts(self):
        headers = [dict(stateRoot="a", transactions=1)]
        rows = [[gate.FIRST, 1, "abc"]]
        self.write("canonical.jsonl", headers)
        self.write("receipts.jsonl", rows)
        gate.compare(self.root, headers, rows)
        for name, invalid in [
            ("canonical.jsonl", [dict(stateRoot="b", transactions=1)]),
            ("canonical.jsonl", headers * 2),
            ("receipts.jsonl", []),
            ("receipts.jsonl", rows + [None]),
            ("receipts.jsonl", [[gate.FIRST, True, "abc"]]),
            ("receipts.jsonl", [[gate.FIRST, 1, "bad"]]),
        ]:
            with self.subTest(name=name, rows=invalid):
                self.write("canonical.jsonl", headers)
                self.write("receipts.jsonl", rows)
                self.write(name, invalid)
                with self.assertRaises(ValueError):
                    gate.compare(self.root, headers, rows)
