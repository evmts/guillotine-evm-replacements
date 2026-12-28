import json
import os
import unittest
import tempfile
import threading
import urllib.request
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch
from copy import deepcopy

import replay


class RpcTests(unittest.TestCase):
    def serve(self, reply):
        paths = []

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                self.rfile.read(int(self.headers["Content-Length"]))
                paths.append(self.path)
                body = json.dumps(reply).encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *args):
                pass

        server = HTTPServer(("127.0.0.1", 0), Handler)
        self.addCleanup(server.server_close)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.shutdown)
        return server.server_port, paths

    def test_loopback_ignores_proxy_environment(self):
        port, paths = self.serve(dict(jsonrpc="2.0", id=1, result="0x1"))
        # Drop any cached default opener so proxy settings are read again.
        urllib.request.install_opener(None)
        self.addCleanup(urllib.request.install_opener, None)
        # The server doubles as the proxy. A proxied request has an absolute URL.
        with patch.dict(os.environ, {"http_proxy": f"http://127.0.0.1:{port}"}, clear=True):
            self.assertEqual(replay.rpc([port, port], b"key", "eth_chainId", []), "0x1")
        self.assertEqual(paths, ["/"])

    def test_error_names_method_code_and_message(self):
        error = dict(code=-32602, message="bad payload")
        port, _ = self.serve(dict(jsonrpc="2.0", id=1, error=error))
        with self.assertRaisesRegex(ValueError, "engine_newPayloadV4.*-32602.*bad payload"):
            replay.rpc([port, port], b"key", "engine_newPayloadV4", [])


class ParityTests(unittest.TestCase):
    def setUp(self):
        fields = dict(stack=replay.STACK, frames=1, max_depth=0, gas=100,
                      revision=13, left=75, refund=0, output="0x", status="success",
                      stop="Return", children="0x00")
        self.stock = [dict(fields, engine="stock", backend="evm2", system=i % 5 != 2, to=str(i % 5))
                      for i in range(45)]
        self.candidate = [dict(x, engine="guillotine", backend="evmc", fusion="1", stop="Stop")
                          for x in self.stock]

    def test_equivalent_empty_success(self):
        replay.verify_audit(self.stock, self.candidate)

    def test_mismatches(self):
        for name, value in dict(backend="evm2", gas=99, left=76, refund=1, status="revert",
                                output="0x01", children="0xab", stack=1, frames=2,
                                revision=14, max_depth=1, stop="Revert", fusion="0").items():
            with self.subTest(name=name), self.assertRaises(ValueError):
                bad = deepcopy(self.candidate)
                bad[0][name] = value
                replay.verify_audit(self.stock, bad)

    def test_wrong_engine_with_expected_backend(self):
        for events, wrong in [(self.stock, "guillotine"), (self.candidate, "stock")]:
            engine = events[0]["engine"]
            events[0]["engine"] = wrong
            with self.assertRaisesRegex(ValueError, "engine"):
                replay.verify_audit(self.stock, self.candidate)
            events[0]["engine"] = engine

    def test_malformed_frame_types(self):
        for key, value in dict(frames=True, system=1, max_depth=0.0, revision=13.0).items():
            with self.subTest(key=key), self.assertRaises(ValueError):
                replay.verify_audit([dict(self.stock[0], **{key: value})] + self.stock[1:],
                                    self.candidate)

    def test_nonempty_stop_is_not_return(self):
        self.candidate[0]["output"] = self.stock[0]["output"] = "0xff"
        with self.assertRaises(ValueError):
            replay.verify_audit(self.stock, self.candidate)

    def test_missing_frames_and_duplicate_system_calls(self):
        with self.assertRaises(ValueError):
            replay.verify_audit(self.stock[:-1], self.candidate[:-1])
        self.candidate[0]["to"] = self.stock[0]["to"] = self.stock[1]["to"]
        with self.assertRaises(ValueError):
            replay.verify_audit(self.stock, self.candidate)

    def test_per_block_destinations(self):
        calls = [
            "0x000F3df6D732807Ef1319fB7B8bB8522d0Beac02",
            "0x0000F90827F1C53a10cb7A02335B175320002935",
            "target",
            "0x00000961Ef480Eb55e80D19ad83579A64c007002",
            "0x0000BBdDc7CE488642fb579F8B00f3a590007251",
        ]
        events = [dict(to=to, system=i != 2) for i, to in enumerate(calls)]
        replay.verify_group(events, "target")
        for bad in (events[:4], events[::-1], events * 2):
            with self.assertRaises(ValueError):
                replay.verify_group(bad, "target")
        with self.assertRaises(ValueError):
            replay.verify_group(events, "other")

    def test_counters(self):
        wb = dict(frames=45, failures=0, enabled=1, stores=3, published=2, discarded=1)
        ev = dict(jit=1, initial_state=0, threshold=2, stats_available=1, keccak_cache=1, native=0,
                  interpreted=45, failures=0, unhashed=0, contention=0)

        def report(stats):
            return f"RETH_EVMC_STATS {json.dumps(stats)}\nRETH_WB_STATS {json.dumps(wb)}"

        replay.verify_stats(report(ev))
        for change in [dict(native=-1, interpreted=46), dict(native=True, interpreted=44),
                       dict(native=0.5, interpreted=44.5)]:
            with self.subTest(change=change), self.assertRaises(ValueError):
                replay.verify_stats(report(dict(ev, **change)))
        for field in ("failures", "unhashed", "contention", "native"):
            with self.subTest(field=field), self.assertRaises(ValueError):
                replay.verify_stats(report(dict(ev, **{field: 1})))
        with self.assertRaises(ValueError):
            replay.verify_stats(report(ev) + "\n" + report(ev))

    def test_metrics_include_fork_choice_only_in_combined(self):
        a = replay.totals([dict(phase="setup", payload_ns=20, fc_ns=1),
                           dict(phase="testing", payload_ns=30, fc_ns=4)])
        self.assertEqual(a, dict(setup=20, testing=30, forkchoice=5, combined=55))
        b = {k: v * 2 for k, v in a.items()}
        pairs = [dict(stock=a, guillotine=b), dict(stock=b, guillotine=a)]
        self.assertEqual(replay.summarize(pairs)["combined"], dict(median_ratio=1.25, wins=1))

    def test_missing_code_copy_probe(self):
        with self.assertRaisesRegex(ValueError, "missing nested checks"):
            replay.verify_nested(self.stock[:6], self.candidate[:6])

    def test_missing_child_digest(self):
        a, b = self.stock[:7], self.candidate[:7]
        for e in a + b:
            e.update(frames=2, max_depth=1, system=False)
        for e in b:
            e.update(calls=1, tstore=1, logs=1)
        replay.verify_nested(a, b)
        for field, bad in dict(engine="stock", backend="evm2", stack=1, fusion="0",
                               revision=14, system=True, frames=1, max_depth=0, stop="Revert").items():
            changed = deepcopy(b)
            changed[0][field] = bad
            with self.subTest(field=field), self.assertRaises(ValueError):
                replay.verify_nested(a, changed)
        b[0]["children"] = "0xff"
        with self.assertRaisesRegex(ValueError, "children"):
            replay.verify_nested(a, b)

    def test_timing_uses_rpc_from_live_node(self):
        with tempfile.TemporaryDirectory() as tmp:
            args = SimpleNamespace(out=Path(tmp))
            with patch.object(replay, "node") as node, patch.object(replay, "replay_block") as block:
                block.return_value = dict(phase="testing", payload_ns=20, fc_ns=4)
                totals = replay.run(args, [("ref", "payload", "choice")], "stock", 0)
                node.assert_called_once_with(args, "stock", Path(tmp) / "0-stock", False)
                block.assert_called_once_with(node.return_value.__enter__.return_value,
                                              "ref", "payload", "choice")
                self.assertEqual(totals["combined"], 24)

    def test_wrong_receipt_digest(self):
        ref = dict(block="hash", case=1, phase="setup", state="s", root="r", gas=5,
                   receipts="wrong")
        replies = iter([dict(status="VALID", latestValidHash="hash")] * 2 + [
            dict(hash="hash", stateRoot="s", receiptsRoot="r", gasUsed="0x5"), []])
        request = dict(method="test", params=[dict(transactions=[])])
        with self.assertRaisesRegex(ValueError, "receipts"):
            replay.replay_block(lambda *_: next(replies), ref, request, request)


if __name__ == "__main__":
    unittest.main()
