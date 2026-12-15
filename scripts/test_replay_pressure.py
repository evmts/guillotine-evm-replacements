import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

if __package__:
    from . import replay_pressure as pressure
else:
    import replay_pressure as pressure


class PressureTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.proc = Path(tmp.name)
        (self.proc / "pressure").mkdir()
        (self.proc / "meminfo").write_text("MemTotal: 1000 kB\nMemAvailable: 900 kB\n")
        (self.proc / "stat").write_text("cpu 0 0 0 0 0 0 0 0 0 0\n")
        (self.proc / "diskstats").write_text("1 0 nvme0n1 0 0 0 0 0 0 0 0 8 0 0\n")
        (self.proc / "pressure/io").write_text("some avg10=0.00 total=0\n")
        (self.proc / "vmstat").write_text("pswpin 0\n")
        self.before = pressure.snapshot(self.proc)
        (self.proc / "stat").write_text("cpu 40 0 10 30 15 0 0 5 40 0\n")
        (self.proc / "diskstats").write_text("1 0 nvme0n1 4 0 4096 12 2 0 8192 8 0 100 120\n")
        (self.proc / "pressure/io").write_text("some avg10=0.00 total=200000\n")
        (self.proc / "vmstat").write_text("pswpin 5\n")
        self.after = pressure.snapshot(self.proc)
        self.after["ns"] = self.before["ns"] + 2_000_000_000

    def test_counter_units_and_falling_queue_depth(self):
        result = pressure.interval(self.before, self.after)
        self.assertEqual(result["cpu"]["cpu"], dict(busy_pct=50, iowait_pct=15, steal_pct=5))
        self.assertEqual(result["disks"]["nvme0n1"],
                         dict(read_mib_s=1, write_mib_s=2, read_iops=2, write_iops=1,
                              read_ms=3, write_ms=4, busy_ms=100, weighted_ms=120))
        self.assertEqual(result["stall_pct"]["io_some"], 10)
        self.assertEqual(result["vm"]["pswpin"], 5)

    def test_reset_or_changed_devices(self):
        for update in [dict(disks={}), dict(vm={"pswpin": -1}),
                       dict(ns=self.before["ns"]), dict(cpu={"cpu": [1]})]:
            with self.assertRaises(ValueError):
                pressure.interval(self.before, dict(self.after, **update))

    def test_preserve_failed_run_without_overwriting_evidence(self):
        report = self.proc / "report.json"
        with patch("sys.argv", ["pressure", str(report), "sh", "-c", "exit 7"]), \
                patch.object(pressure, "snapshot", side_effect=[self.before, self.after]), \
                patch("builtins.print"):
            with self.assertRaises(SystemExit) as exit_status:
                pressure.main()
            self.assertEqual(exit_status.exception.code, 7)
            self.assertEqual(json.loads(report.read_text())["exit_code"], 7)
            with self.assertRaises(FileExistsError):
                pressure.main()
