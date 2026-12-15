"""Record Linux host counters around a local replay without touching its datadir."""
import argparse
import json
from pathlib import Path
import subprocess
import time


def snapshot(proc=Path("/proc")):
    cpu = {}
    for line in (proc / "stat").read_text().splitlines():
        key, *ticks = line.split()
        if key.startswith("cpu"):
            # Guest time is already counted by the user/nice fields.
            cpu[key] = list(map(int, ticks[:8]))
    mem = {k.rstrip(":"): int(v) for k, v, *_ in
           map(str.split, (proc / "meminfo").read_text().splitlines())}
    vm = {k: int(v) for k, v in map(str.split, (proc / "vmstat").read_text().splitlines())
          if k in ("pswpin", "pswpout", "pgmajfault")}
    disks = {}
    for line in (proc / "diskstats").read_text().splitlines():
        major, minor, name, *stats = line.split()
        if len(stats) >= 11 and not name.startswith(("loop", "ram")):
            disks[name] = list(map(int, stats[:11]))
    pressure = {}
    for resource in ("cpu", "memory", "io"):
        src = proc / "pressure" / resource
        if src.exists():
            for line in src.read_text().splitlines():
                label, *fields = line.split()
                pressure[resource + "_" + label] = int(dict(f.split("=") for f in fields)["total"])
    return dict(ns=time.monotonic_ns(), cpu=cpu, disks=disks, vm=vm,
                available_kib=mem["MemAvailable"], total_kib=mem["MemTotal"],
                dirty_kib=mem.get("Dirty"), pressure_us=pressure)


def delta(before, after):
    if len(before) != len(after):
        raise ValueError("counter layout changed")
    values = [b - a for a, b in zip(before, after)]
    if min(values) < 0:
        raise ValueError("counter decreased")
    return values


def interval(a, b):
    seconds = (b["ns"] - a["ns"]) / 1e9
    if seconds <= 0:
        raise ValueError("invalid sampling interval")
    if any(a[k].keys() != b[k].keys() for k in ("cpu", "disks", "vm", "pressure_us")):
        raise ValueError("host counters changed during measurement")
    cpu = {}
    for key, start in a["cpu"].items():
        d = delta(start, b["cpu"][key])
        total = sum(d)
        cpu[key] = None if not total else dict(
            busy_pct=100 * (total - d[3] - d[4] - d[7]) / total,
            iowait_pct=100 * d[4] / total, steal_pct=100 * d[7] / total)
    disks = {}
    for name, start in a["disks"].items():
        # Field 9 is a gauge of in-flight requests, not a running counter.
        d = delta(start[:8] + start[9:], b["disks"][name][:8] + b["disks"][name][9:])
        disks[name] = dict(read_mib_s=d[2] / 2048 / seconds, write_mib_s=d[6] / 2048 / seconds,
                           read_ms=d[3] / d[0] if d[0] else None,
                           write_ms=d[7] / d[4] if d[4] else None,
                           read_iops=d[0] / seconds, write_iops=d[4] / seconds,
                           busy_ms=d[8], weighted_ms=d[9])
    for key in ("vm", "pressure_us"):
        if any(b[key][name] < v for name, v in a[key].items()):
            raise ValueError(f"{key} counter decreased")
    return dict(seconds=seconds, cpu=cpu, disks=disks,
                vm={k: b["vm"][k] - v for k, v in a["vm"].items()},
                stall_pct={k: (b["pressure_us"][k] - v) / seconds / 10000
                           for k, v in a["pressure_us"].items()})


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("report", type=Path)
    parser.add_argument("command", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    if not args.command:
        parser.error("provide the replay command")
    with args.report.open("x") as out:
        start = snapshot()
        samples = [start]
        with subprocess.Popen(args.command) as proc:
            while proc.poll() is None:
                try:
                    proc.wait(timeout=1)
                except subprocess.TimeoutExpired:
                    samples.append(snapshot())
        end = snapshot()
        samples.append(end)
        json.dump(dict(exit_code=proc.returncode, samples=samples), out)
        out.write("\n")
    summary = interval(start, end)
    summary["exit_code"] = proc.returncode
    summary["min_available_kib"] = min(s["available_kib"] for s in samples)
    print(json.dumps(summary))
    raise SystemExit(proc.returncode if proc.returncode >= 0 else 128 - proc.returncode)


if __name__ == "__main__":
    main()
