#!/usr/bin/env python3
"""Build the repository index from per-client benchmark summaries."""

import csv
from itertools import permutations
import json
import math
import runpy
from pathlib import Path
from statistics import median

ROOT = Path(__file__).resolve().parents[1]
CLIENTS = (
    ("Reth", "reth"),
    ("Geth", "geth"),
    ("Nethermind", "nethermind"),
    ("EthereumJS", "ethereumjs"),
    ("Foundry", "foundry"),
    ("Besu", "besu"),
    ("Erigon", "erigon"),
    ("ethrex", "ethrex"),
    ("ZEVM", "zevm"),
    ("evmone / EVMC", "evmc"),
    ("Py-EVM", "py-evm"),
)


def display_times(baseline, guillotine, unit):
    if unit.startswith("ns/"):
        tick = min(baseline, guillotine)
        for threshold, prefix in ((1_000_000, "ms"), (1_000, "µs")):
            if tick >= threshold:
                return baseline / threshold, guillotine / threshold, prefix + unit[2:]
    return baseline, guillotine, unit


ETHREX_RESULTS = Path("ethrex/stateful/results/m3-20261215")
ETHREX_CASES = {
    "core": {"return", "large", "write", "revert", "nested", "deep", "caught"},
    "extra": {"erc20_transfer", "dex_swap", "multicall_8", "nested8_4slots",
              "nested8_each_rw", "compute_storage_jit", "precompile_and_state"},
}


HOSTED_RESULTS = "nethermind/upstream/results/m5-20261216"


WITNESS_RESULTS = Path("results/mainnet-witness-20261216")


def witness_results(directory):
    """Check the two archived schedules before computing within-round ratios."""
    light = (26599886, 26608340, 26608802, 26608976, 26609001)
    heavy = (26600107,)
    refs = json.loads((directory / "inputs.json").read_text())
    rows = {}
    with (directory / "samples.csv").open(newline="") as stream:
        samples = csv.reader(stream)
        if next(samples, None) != "client round height position engine prior_ns scored_ns interpreted native".split():
            raise ValueError("invalid witness sample columns")
        for client in ("Geth", "ethrex"):
            for panel in (light, heavy):
                for i in range(12):
                    for j, height in enumerate(panel[::(-1)**i]):
                        prior = (26599538,) if height in (26599886, 26600107) else (26607954, 26608018)
                        count = 0
                        for n in (*prior, height):
                            ref = refs[str(n)]
                            frames = ref["frames"]["stock"]
                            if (ref["number"] != n or frames != ref["frames"]["guillotine"]
                                    or frames[2:] != [0, 0, 4, 0]):
                                raise ValueError(f"invalid frame reference at {n}")
                            count += sum(frames)
                        for pos in range(2):
                            engine = ("stock", "guillotine")[(i + j + pos) % 2]
                            row = next(samples, [])
                            if row[:5] != [client, str(i), str(height), str(pos), engine]:
                                raise ValueError(f"missing or misordered {client} sample at {height}")
                            warm, timed, interpreted, native = map(int, row[5:])
                            expected = count if engine == "guillotine" else 0
                            if (min(warm, timed) <= 0 or min(interpreted, native) < 0
                                    or interpreted + native != expected):
                                raise ValueError(f"invalid timing or coverage at {height}")
                            rows[client, i, height, engine] = (warm, timed)
        if next(samples, None) is not None:
            raise ValueError("extra witness samples")

    lines = [
        "## Mainnet witness replay",
        "",
        "Stateless execution and validation in milliseconds. Each row compares stock with "
        "Guillotine on the same host. The five lighter blocks are summed within each round. "
        "Speedup is the median of 12 paired ratios. "
        f"[Samples, block selection and limits]({WITNESS_RESULTS.as_posix()}/README.md)",
        "",
        "| Client | Workload | Stock | Guillotine | Speedup | Pairs won |",
        "| --- | --- | ---: | ---: | ---: | ---: |",
    ]
    for client, host in (("Geth", "M3 Max"), ("ethrex", "M5")):
        for label, panel, start in (("Five lighter blocks", light, 1),
                                    ("Heavy block", heavy, 1),
                                    ("Heavy block with warmup", heavy, 0)):
            stock, replacement = [
                [sum(sum(rows[client, i, h, arm][start:]) for h in panel) for i in range(12)]
                for arm in ("stock", "guillotine")
            ]
            ratios = [a / b for a, b in zip(stock, replacement)]
            lines.append(f"| {client} ({host}) | {label} | {median(stock)/1e6:.3f} | "
                         f"{median(replacement)/1e6:.3f} | {median(ratios):.3f}× | "
                         f"{sum(r > 1 for r in ratios)}/12 |")
    return lines


SEQUENCE_RESULTS = Path("results/mainnet-sequence-20261216")


def sequence_results(directory):
    """Validate balanced whole-process pairs before summing the same three blocks."""
    warmup = (26599538, 26599886, 26600107, 26607954, 26608018, 26608340, 26608601, 26608602)
    scored = (26608787, 26608788, 26608789)
    blocks = json.loads((directory / "inputs.json").read_text())["blocks"]
    frames = {}
    for n in warmup + scored:
        ref = blocks[str(n)]
        counts = ref["frames"]
        if (ref["number"] != n or len(counts) != 6 or counts[2:] != [0, 0, 4, 0]
                or any(type(x) is not int or x < 0 for x in counts)):
            raise ValueError(f"invalid frame reference at {n}")
        frames[n] = sum(counts)
    for prev, n in zip(scored, scored[1:]):
        if blocks[str(prev)]["hash"] != blocks[str(n)]["parent"]:
            raise ValueError(f"broken chain at {n}")

    clients = ("geth", "ethrex")
    engines = ("stock", "guillotine")
    pairs = {(c, k): [] for c in clients for k in (1, 8)}
    header = "warmup_blocks round client position engine interpreted native".split()
    header += [f"ns_{n}" for n in warmup + scored]
    with (directory / "samples.csv").open(newline="") as stream:
        reader = csv.reader(stream)
        if next(reader, None) != header:
            raise ValueError("invalid sequence columns")
        for k in (1, 8):
            expected = sum(frames[h] for h in warmup[:k] + scored)
            for i in range(24):
                seen = set()
                for _ in clients:
                    pair_client = None
                    times = {}
                    for position in range(2):
                        row = next(reader, [])
                        if len(row) != len(header):
                            raise ValueError("incomplete sequence sample")
                        client, engine = row[2], row[4]
                        if (client not in clients or client in seen or engine not in engines
                                or engine in times or row[:2] != [str(k), str(i)]
                                or row[3] != str(position) or (position and client != pair_client)):
                            raise ValueError(f"invalid pair at warmup {k} round {i}")
                        pair_client = client
                        interpreted, native = map(int, row[5:7])
                        if (min(interpreted, native) < 0 or (k == 1 and native != 0)
                                or interpreted + native != (expected if engine == "guillotine" else 0)):
                            raise ValueError("inconsistent sequence coverage")
                        prior = list(map(int, row[7:7+k]))
                        timed = list(map(int, row[-3:]))
                        if any(row[7+k:-3]) or min(prior + timed) <= 0:
                            raise ValueError("invalid time or unexpected warmup block")
                        times[engine] = (sum(timed), sum(timed) + sum(prior))
                    seen.add(pair_client)
                    pairs[pair_client, k].append(times)
        if next(reader, None) is not None:
            raise ValueError("extra sequence sample")

    lines = [
        "### Three consecutive blocks after different warmups",
        "",
        "Blocks 26,608,787–789 on the same Apple M3 Max. The two time columns show "
        "median milliseconds for the three blocks. The last column includes warmup "
        "in both sides of the speedup ratio. "
        f"[Timing boundaries, coverage and samples]({SEQUENCE_RESULTS.as_posix()}/README.md)",
        "",
        "| Client | Warmup blocks | Stock | Guillotine | Speedup | Pairs won | Speedup with warmup |",
        "| --- | ---: | ---: | ---: | ---: | ---: | ---: |",
    ]
    for (client, k), runs in pairs.items():
        if sum(next(iter(run)) == "stock" for run in runs) != 12:
            raise ValueError("unbalanced sequence order")
        stock, replacement = [[r[a][0] for r in runs] for a in engines]
        ratios = [a / b for a, b in zip(stock, replacement)]
        inclusive = [r["stock"][1] / r["guillotine"][1] for r in runs]
        name = "Geth" if client == "geth" else "ethrex"
        lines.append(f"| {name} | {k} | {median(stock)/1e6:.3f} | {median(replacement)/1e6:.3f} | "
                     f"{median(ratios):.3f}× | {sum(r > 1 for r in ratios)}/24 | {median(inclusive):.3f}× |")
    return lines


def hosted_results(directory):
    score = runpy.run_path(str(ROOT / "nethermind/upstream/hosted_pairs.py"))["score"]
    rows = score(directory)
    if rows != json.loads((directory / "summary.json").read_text()):
        raise ValueError("Nethermind summary differs from the measured workloads")
    cpu = json.loads((directory / "other-cpu.json").read_text())
    if (len(cpu) < 30 or not all(0 <= x < 200 for x in cpu)
            or sum(x >= 100 for x in cpu) > len(cpu) * 0.05):
        raise ValueError("Nethermind run failed the background CPU check")
    lines = [
        "## Nethermind hosted JIT on Apple M5",
        "",
        "Warmed pure opcode chains, December 16, 2026. Each ratio divides stock time per opcode "
        "by Guillotine time. The second pair reverses process order. "
        f"[Raw results and scope]({HOSTED_RESULTS})",
        "",
        "| Chain | Stock first | Guillotine first |",
        "| --- | ---: | ---: |",
    ]
    for name, row in rows.items():
        first, second = row["paired_speedups"]
        lines.append(f"| {name} | {first:.2f}× | {second:.2f}× |")
    return lines


def ethrex_results(directory):
    """Keep stateful synthetic measurements separate from upstream timings."""
    samples = {}
    orders = list(permutations(("stock", "before", "after")))
    with (directory / "samples.csv").open(newline="") as stream:
        for row in csv.DictReader(stream):
            suite, name, i = row["suite"], row["workload"], int(row["round"])
            key = (suite, name, i)
            times = tuple(float(row[k]) for k in ("stock_ns", "before_ns", "after_ns"))
            if (row["client"] != "ethrex" or name not in ETHREX_CASES.get(suite, ())
                    or key in samples or not 0 <= i < 12 or row["transactions"] != "10000"
                    or tuple(row["order"].split()) != orders[min(i, 11 - i)]
                    or not all(math.isfinite(t) and t > 0 for t in times)):
                raise ValueError(f"invalid ethrex sample {key}")
            samples[key] = times
    if len(samples) != 168:
        raise ValueError("expected twelve rounds of fourteen ethrex workloads")

    expected = {(suite, i, arm): counts
                for suite, counts in (("core", (230000, 30000, 20000)), ("extra", (350000, 330000, 0)))
                for i in range(12) for arm in ("before", "after")}
    for arm in ("before", "after"):
        expected["extra", "parity", arm] = (55, 49, 17)
        expected["extra", "journal", arm] = (1734, 492, 480)
    for line in (directory / "receipts.jsonl").read_text().splitlines():
        record = json.loads(line)
        key = (record["suite"], record["round"], record["arm"])
        counts = tuple(record[k] for k in ("frames", "published", "discarded"))
        if (counts != expected.pop(key, None)
                or record["native"] + record["interpreted"] != record["frames"]
                or min(record["native"], record["interpreted"]) < 0
                or any(record[k] for k in ("failures", "compile_failures", "contention", "unhashed"))):
            raise ValueError(f"invalid ethrex engine counters {key}")
    if expected:
        raise ValueError("missing ethrex engine counters")

    lines = [
        "## Stateful ethrex transactions",
        "",
        "Stock LEVM and guillotine-ethrex ran the same synthetic transactions on ethrex v34.0.0 "
        "on an Apple M3 Max. Each sample covers 10,000 transactions. These timings exclude node I/O "
        "and consensus. [Method and samples](" + ETHREX_RESULTS.as_posix() + "/README.md)",
        "",
        "Times are medians in ns/transaction. Speedup is the median of the twelve paired ratios.",
        "",
        "| Workload | Stock LEVM | guillotine-ethrex | Speedup | Pairs won |",
        "| --- | ---: | ---: | ---: | ---: |",
    ]
    for suite, names in ETHREX_CASES.items():
        for name in sorted(names):
            stock, _, after = zip(*(samples[suite, name, i] for i in range(12)))
            ratios = [x / y for x, y in zip(stock, after)]
            wins = sum(r > 1 for r in ratios)
            lines.append(f"| {name} | {median(stock):,.1f} | {median(after):,.1f} | "
                         f"{median(ratios):.2f}× | {wins}/12 |")
    return lines


GO_RESULTS = Path("go-stateful/results/m5-20261215")


def go_results(directory):
    runner = runpy.run_path(str(ROOT / "scripts/go-stateful-pairs.py"))
    records = {}
    modes = runner["MODES"]
    builds = {"Geth": ("base",), "Erigon": ("base", "root")}
    with (directory / "samples.csv").open(newline="") as stream:
        for row in csv.DictReader(stream):
            client, workload, i = row["client"], row["workload"], int(row["round"])
            build, mode = row["build"], row["mode"]
            key = (client, workload, i, build, mode)
            ns = float(row["ns"])
            if (client not in builds or workload not in runner["WORKLOADS"]
                    or key in records or not 0 <= i < 8 or not math.isfinite(ns) or ns <= 0):
                raise ValueError(f"invalid Go sample {key}")
            order = [(b, m) for b in builds[client] for m in modes]
            if client == "Erigon":
                order = order[i % 4:] + order[:i % 4]
                if i >= 4:
                    order.reverse()
            elif i % 2:
                order.reverse()
            if (build, mode) not in order or order.index((build, mode)) != int(row["position"]):
                raise ValueError(f"unexpected Go sample order {key}")
            raw = bytes.fromhex(row["coverage_hex"])
            if len(raw) != 96:
                raise ValueError(f"incomplete Go coverage {key}")
            records[key] = ns, runner["coverage"](raw, mode)

    lines = [
        "## Stateful Geth and Erigon calls",
        "",
        "Each Apple M5 sample timed 10,000 in-memory calls. Times are medians in ns/call. "
        "Speedup is the median of eight paired stock-to-Guillotine ratios. "
        f"[Method, build hashes and samples]({GO_RESULTS}/README.md)",
        "",
        "| Client | Workload | Stock | Guillotine | Speedup | Pairs won |",
        "| --- | --- | ---: | ---: | ---: | ---: |",
    ]
    for client, variants in builds.items():
        for workload in runner["WORKLOADS"]:
            pairs = []
            for i in range(8):
                for build in variants:
                    keys = [(client, workload, i, build, m) for m in modes]
                    if not all(k in records for k in keys):
                        raise ValueError(f"missing Go sample {keys}")
                    counts = {k[-1]: records[k][1] for k in keys}
                    runner["checked_counts"](workload, counts, 10000)
                    if build == variants[-1]:
                        pairs.append(tuple(records[k][0] for k in keys))
            stock, candidate = zip(*pairs)
            ratios = [a / b for a, b in pairs]
            lines.append(f"| {client} | {workload} | {median(stock):,.1f} | "
                         f"{median(candidate):,.1f} | {median(ratios):.3f}× | "
                         f"{sum(x > 1 for x in ratios)}/8 |")
    return lines


GO_M3_RESULTS = Path("go-stateful/results/m3-max-20261216")


def go_m3_results(directory):
    runner = runpy.run_path(str(ROOT / "scripts/go-stateful-pairs.py"))
    orders = list(permutations(("stock", "base", "new")))
    orders += orders[::-1]
    clients = ("Geth", "Erigon")
    records = {}
    with (directory / "samples.csv").open(newline="") as stream:
        for row in csv.DictReader(stream):
            client, name, i = row["client"], row["workload"], int(row["round"])
            mode, build = row["mode"], row["build"]
            ns = float(row["ns"])
            arm = "stock" if mode == "stock" else build
            key = client, name, i, arm
            if (client not in clients or name not in runner["WORKLOADS"]
                    or not 0 <= i < len(orders) or key in records
                    or build not in ("new", "base") or mode not in runner["MODES"]
                    or not math.isfinite(ns) or ns <= 0):
                raise ValueError(f"invalid M3 sample {key}")
            if mode == "stock" and build != ("base" if i % 2 else "new"):
                raise ValueError(f"unexpected stock binary {key}")
            if orders[i].index(arm) != int(row["position"]):
                raise ValueError(f"unexpected launch order {key}")
            raw = bytes.fromhex(row["coverage_hex"])
            if len(raw) != 96:
                raise ValueError(f"incomplete M3 coverage {key}")
            records[key] = ns, runner["coverage"](raw, mode)

    lines = [
        "## Stateful Geth and Erigon calls",
        "",
        "Apple M3 Max, 30,000 timed in-memory calls per sample. Times are medians in ns/call. "
        "Speedup uses all 12 paired ratios. Stock alternated between two adapter builds. "
        "The last column uses only the six pairs where both engines ran the same binary. "
        f"[Method and samples]({GO_M3_RESULTS}/README.md) · [Earlier M5 run]({GO_RESULTS}/README.md)",
        "",
        "| Client | Workload | Stock | Guillotine | Speedup | Pairs won | Same binary |",
        "| --- | --- | ---: | ---: | ---: | ---: | ---: |",
    ]
    for client in clients:
        for name in runner["WORKLOADS"]:
            pairs = []
            for i, order in enumerate(orders):
                try:
                    trial = {a: records[client, name, i, a] for a in order}
                except KeyError as exc:
                    raise ValueError(f"missing M3 sample {exc}") from exc
                for arm in ("base", "new"):
                    counts = dict(stock=trial["stock"][1], guillotine=trial[arm][1])
                    runner["checked_counts"](name, counts, 30000)
                pairs.append((trial["stock"][0], trial["new"][0]))
            stock, new = zip(*pairs)
            ratios = [a / b for a, b in pairs]
            lines.append(f"| {client} | {name} | {median(stock):,.1f} | {median(new):,.1f} | "
                         f"{median(ratios):.4f}× | {sum(x > 1 for x in ratios)}/12 | "
                         f"{median(ratios[::2]):.4f}× |")
    return lines


def render():
    lines = [
        "# Guillotine EVM replacements",
        "",
        "Runnable integrations and paired upstream benchmark results. [Benchmark method](METHOD.md) · [Check the tables](METHOD.md#checking-the-tables)",
        "",
        " · ".join(f"[{name}]({directory}/README.md)" for name, directory in CLIENTS),
    ]
    results = []
    for name, directory in CLIENTS:
        path = ROOT / directory
        example = f"[{name}]({directory}/README.md)"
        if not (path / "README.md").is_file():
            raise ValueError(f"{path} needs a README")
        summary = path / "upstream-summary.json"
        if not summary.is_file():
            continue
        rows = json.loads(summary.read_text())
        if not rows:
            raise ValueError(f"{summary} contains no results")
        for row in rows:
            baseline, guillotine = row["baseline"], row["guillotine"]
            if not all(math.isfinite(value) and value > 0 for value in (baseline, guillotine)):
                raise ValueError(f"{summary} contains invalid measurements")
            values = {
                key: str(row[key]).replace("|", r"\|").replace("\n", " ")
                for key in ("workload", "mode", "unit", "baseline_name")
            }
            stock_time, replacement_time, unit = display_times(baseline, guillotine, values["unit"])
            results.append(
                f"| {example} | {values['workload']} | {values['mode']} | "
                f"{stock_time:,.2f} {unit} ({values['baseline_name']}) | "
                f"{replacement_time:,.2f} {unit} | {baseline / guillotine:.2f}× |"
            )
    if results:
        lines.extend([
            "",
            "| Client | Upstream workload | Mode | Baseline | Guillotine | Speedup |",
            "| --- | --- | --- | ---: | ---: | ---: |",
            *results,
            "",
            "Compare timings within each row.",
        ])
    lines.extend(["", *witness_results(ROOT / WITNESS_RESULTS)])
    lines.extend(["", *sequence_results(ROOT / SEQUENCE_RESULTS)])
    linux_witness = runpy.run_path(str(ROOT / "scripts/linux_witness.py"))
    lines.extend(["", *linux_witness["render"](ROOT)])
    light_report = runpy.run_path(str(ROOT / "scripts/light_report.py"))
    lines.extend(["", *light_report["render"](ROOT)])
    point_report = runpy.run_path(str(ROOT / "scripts/point_report.py"))
    lines.extend(["", *point_report["render"](ROOT)])
    engine_report = runpy.run_path(str(ROOT / "scripts/engine_report.py"))
    lines.extend(["", *engine_report["render"](ROOT)])
    apple_witness = runpy.run_path(str(ROOT / "scripts/apple_witness.py"))
    lines.extend(["", *apple_witness["render"](ROOT)])
    shared_witness = runpy.run_path(str(ROOT / "scripts/owned_witness.py"))
    lines.extend(["", *shared_witness["render"](ROOT)])
    code_reuse = runpy.run_path(str(ROOT / "scripts/witness_code.py"))
    lines.extend(["", *code_reuse["render"](ROOT)])
    lines.extend(["", *ethrex_results(ROOT / ETHREX_RESULTS)])
    lines.extend(["", *go_m3_results(ROOT / GO_M3_RESULTS)])
    lines.extend(["", *hosted_results(ROOT / HOSTED_RESULTS)])
    forks = json.loads((ROOT / "forks.json").read_text())
    links = [
        f"[{name} fork]({forks[directory]['repository'].removesuffix('.git')}/tree/{forks[directory]['commit']})"
        for name, directory in CLIENTS if directory in forks
    ]
    lines.extend(["", " · ".join(links), ""])
    return "\n".join(lines)


if __name__ == "__main__":
    print(render(), end="")
