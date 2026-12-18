from collections import Counter
import itertools
import json
from pathlib import Path
import runpy
import unittest

ROOT = Path(__file__).resolve().parents[1]
REPORT = runpy.run_path(str(ROOT / "scripts/light_report.py"))
RUN = REPORT["RUN"]
DIR = ROOT / REPORT["DIR"]


class LightReplayTests(unittest.TestCase):
    def setUp(self):
        self.n = 26608745
        self.data = REPORT["inputs"](ROOT, self.n)
        self.raw = (DIR / "m3" / f"{self.n}.jsonl").read_bytes().splitlines()

    def case(self, client, cell):
        key = (str(self.n), client, 0, cell)
        pos = list(RUN["order"](self.n)).index(key)
        return key, json.loads(self.raw[pos])

    def test_balanced_orders(self):
        for n in RUN["BLOCKS"]:
            keys = list(RUN["order"](n))
            self.assertEqual(len(keys), 154)
            self.assertTrue(all(k[0] == str(n) for k in keys))
            for name in RUN["CLIENTS"]:
                orders = Counter(tuple(k[3] for k in keys if k[1:3] == (name, i)) for i in range(24))
                self.assertEqual(orders, Counter({o: 4 for o in itertools.permutations(RUN["CELLS"])}))

    def test_invalid_point_and_frame_accounting(self):
        for client in RUN["CLIENTS"]:
            key, row = self.case(client, "combined")
            RUN["validate"](row, self.data, key)
            index = row["stderr"].index("POINT point 0 0 0 0")
            for invalid in ("POINT point 1 1 1 0", "POINT both 0 0 0 0", "POINT client 0 0 0 0"):
                row["stderr"][index] = invalid
                with self.assertRaises(ValueError):
                    RUN["validate"](row, self.data, key)
        key, row = self.case("geth", "combined")
        row["coverage"][0] += 1
        with self.assertRaises(ValueError):
            RUN["validate"](row, self.data, key)
        key, row = self.case("ethrex", "combined")
        stats = json.loads(row["stderr"][-1].split(" ", 1)[1])
        stats["compile_failures"] = 1
        row["stderr"][-1] = "GUILLOTINE_RUN " + json.dumps(stats)
        with self.assertRaises(ValueError):
            RUN["validate"](row, self.data, key)

    def test_wrong_block_and_load(self):
        for client in RUN["CLIENTS"]:
            key, row = self.case(client, "control")
            with self.assertRaises(ValueError):
                RUN["validate"](row | {"load": [10, 200]}, self.data, key)
            if client == "geth":
                row["blocks"][-1]["stateRoot"] = "0x00"
            else:
                row["blocks"][-1] = row["blocks"][0]
            with self.assertRaises(ValueError):
                RUN["validate"](row, self.data, key)

    def test_all_rows_required(self):
        for lines in (self.raw[1:], self.raw[::-1], [self.raw[0], *self.raw[:-1]]):
            with self.assertRaises(ValueError):
                REPORT["audit"](lines, self.data, self.n)

    def test_missing_sibling_is_required(self):
        row = json.loads((DIR / "rejections.json").read_bytes())[str(self.n)]
        REPORT["check_rejections"](row, self.n, self.data)
        row["rejections"]["ethrex-combined"]["exit"] = 0
        with self.assertRaises(ValueError):
            REPORT["check_rejections"](row, self.n, self.data)
        row["rejections"]["ethrex-combined"]["exit"] = 101
        row["rejections"]["geth-control"]["missing"] = "0x" + "00" * 32
        with self.assertRaises(ValueError):
            REPORT["check_rejections"](row, self.n, self.data)

    def test_archives(self):
        for n in RUN["BLOCKS"]:
            for host in REPORT["HOSTS"]:
                scores = REPORT["read"](ROOT, host, n)
                self.assertEqual(len(scores), 144)
                for name in RUN["CLIENTS"]:
                    result = REPORT["compare"](scores, name, "control")
                    self.assertLessEqual(result["lo"], result["delta"])
                    self.assertGreaterEqual(result["hi"], result["delta"])
