import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import audit_osaka
import replay


class DispatchTests(unittest.TestCase):
    def setUp(self):
        addresses = [
            "0x000F3df6D732807Ef1319fB7B8bB8522d0Beac02",
            "0x0000F90827F1C53a10cb7A02335B175320002935",
            "0x" + "12" * 20,
            "0x00000961Ef480Eb55e80D19ad83579A64c007002",
            "0x0000BBdDc7CE488642fb579F8B00f3a590007251",
        ]
        self.stock = [dict(engine="stock", backend="evm2", stack=replay.STACK,
                           to=address, system=i != 2, gas=100, left=10, refund=0,
                           revision=14, frames=1, max_depth=0, children="0x" + "00" * 32,
                           output="0x", status="success", stop="Stop")
                      for i, address in enumerate(addresses)]
        self.stock[2].update(frames=4, max_depth=1, children="0x" + "ab" * 32)
        self.candidate = [dict(e, engine="guillotine", backend="evmc", fusion="1")
                          for e in self.stock]

    def test_siblings_and_block_without_bytecode_transactions(self):
        def trace(events):
            return iter(events[:2] + events[3:] + events)
        self.assertEqual(audit_osaka.compare(trace(self.stock), trace(self.candidate), [0, 3]),
                         dict(blocks=2, roots=9, frames=12))

    def test_wrong_dispatch_or_execution(self):
        for key, value in dict(children="0x" + "cd" * 32, backend="evm2", frames=3,
                               max_depth=2, revision=13, output="0xab", left=11).items():
            with self.subTest(key=key), self.assertRaises(ValueError):
                bad = self.candidate.copy()
                bad[2] = dict(bad[2], **{key: value})
                audit_osaka.compare(iter(self.stock), iter(bad), [1])

    def test_matching_but_invalid(self):
        for fields in (dict(frames=0), dict(max_depth=4), dict(max_depth=0),
                       dict(children="0x" + "00" * 32), dict(revision=13), dict(gas=0)):
            with self.subTest(fields=fields), self.assertRaises(ValueError):
                def trace(events):
                    return (dict(e, **fields) if i == 2 else e for i, e in enumerate(events))
                audit_osaka.compare(trace(self.stock), trace(self.candidate), [1])

    def test_incomplete_or_extra(self):
        for indices in ([0, 1, 2, 3], [1, 0, 2, 3, 4], [0, 1, 2, 2, 3, 4],
                        [0, 1, 2, 3, 4, 0], [0, 1, 3, 4], [0, 2, 1, 3, 4]):
            with self.subTest(indices=indices), self.assertRaises(ValueError):
                audit_osaka.compare((self.stock[i] for i in indices),
                                    (self.candidate[i] for i in indices), [1])
        with self.assertRaises(ValueError):
            audit_osaka.compare(iter(self.stock), iter(self.candidate + [False]), [1])

    def test_cli_reconciles_frames_and_rejects_missing_counter(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            train, score, ref, stock, candidate = [root / key for key in
                                                    ("prior", "score", "ref", "stock", "candidate")]
            for path, events in ((stock, self.stock), (candidate, self.candidate)):
                path.mkdir()
                (path / "dispatch.jsonl").write_text("".join(json.dumps(e) + "\n" for e in events))
            ref.mkdir()
            header = ref / "canonical.jsonl"
            header.write_text('{"transactions": 2}\n')
            ev = dict(jit=1, stats_available=1, keccak_cache=1, native=3, interpreted=5,
                      unhashed=0, failures=0, contention=0, initial_state=0, threshold=2)
            wb = dict(enabled=1, frames=8, failures=0, stores=2, published=1, discarded=1)
            log = candidate / "node.log"
            args = ["audit_osaka.py", *map(str, (train, score, ref, stock, candidate))]
            gate = audit_osaka.check_expb
            with patch("sys.argv", args), patch("sys.stdout", new_callable=io.StringIO) as out, \
                    patch.object(gate, "check", return_value={}) as validate, \
                    patch.dict(gate.PINS["reference"], {"canonical.jsonl": replay.digest(header)}):
                log.write_text("RETH_EVMC_STATS " + json.dumps(ev) + "\n")
                with self.assertRaises(ValueError):
                    audit_osaka.main()
                log.write_text(log.read_text() + "RETH_WB_STATS " + json.dumps(wb) + "\n")
                audit_osaka.main()
                validate.assert_called_with(train, score, ref, [stock, candidate])
                self.assertEqual(json.loads(out.getvalue())["dispatch"]["frames"], 8)
                log.write_text(log.read_text().replace('"native": 3', '"native": 2'))
                with self.assertRaisesRegex(ValueError, "frame count"):
                    audit_osaka.main()
