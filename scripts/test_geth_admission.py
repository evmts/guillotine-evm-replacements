from copy import deepcopy
import unittest

if __package__:
    from . import geth_admission as runner
else:
    import geth_admission as runner


class AdmissionTest(unittest.TestCase):
    def setUp(self):
        row = dict(frames={"guillotine": [1]}, stats={"guillotine": dict(
            interpreted=1, native=0, compiled=0)})
        block = dict(row, prior_blocks=[row], number=123)
        self.control = dict(binary_sha256="stock", prior_sha256="prior", blocks=[block])
        self.traced = deepcopy(self.control)
        self.traced["binary_sha256"] = "instrumented"
        self.line = "WORK " + "a" * 64 + " 256 "

    def run_trace(self, *lines):
        return runner.audit(self.control, self.traced, lines)[0]

    def test_compile_floor_and_rounding(self):
        self.assertEqual([runner.credit(g) for g in (0, 1, 7, 8, 15, 16)], [0, 1, 1, 1, 1, 2])
        for gas, possible in [(762143, 0), (762144, 1)]:
            result = self.run_trace(self.line + str(gas), self.line + "999999")
            self.assertEqual(result["possible_admissions"], possible)
            self.assertEqual(result["counts"], {"seen_in_prior": 1})

    def test_identity_size_and_reset(self):
        tiny = self.line.replace("256", "255") + "9999999"
        self.assertEqual(self.run_trace(tiny, tiny)["counts"], {"below_minimum_size": 1})
        other = self.line.replace("a", "b") + "500"
        self.assertEqual(self.run_trace(self.line + "999999", other)["counts"], {"first_seen": 1})
        for report in (self.control, self.traced):
            report["blocks"] *= 2
        rows = runner.audit(self.control, self.traced, [self.line + "500000"] * 4)
        self.assertEqual([r["possible_admissions"] for r in rows], [0, 0])

    def test_trace_rejections(self):
        line = self.line + "1"
        for trace in ([line], [line]*3, [line, line.replace("256", "257")],
                      [line, line.replace("a", "0")], [line, "bad record"]):
            with self.assertRaises(ValueError):
                self.run_trace(*trace)
        self.traced["prior_sha256"] = "changed"
        with self.assertRaisesRegex(ValueError, "differs"):
            self.run_trace(line, line)
