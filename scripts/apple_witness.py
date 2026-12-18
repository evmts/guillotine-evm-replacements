"""Audit Apple common-engine observations and recover balanced paired estimates."""
import argparse
import hashlib
import json
import runpy
from pathlib import Path
from statistics import median

REPLAY = runpy.run_path(str(Path(__file__).with_name("apple_replay.py")))
LINUX = REPLAY["LINUX"]
require = REPLAY["require"]
ARCHIVE = Path("results/m3-witness-20261217")
CODES = (12, 281, 40, 68, 87, 408, 376, 257, 191, 127, 115)


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def references(root):
    previous = json.loads((root / "results/mainnet-sequence-20261216/inputs.json").read_bytes())
    later = json.loads((root / "results/witness-code-20261217/inputs.json").read_bytes())
    prior = json.loads((root / "results/owned-code-20261217/builds.json").read_bytes())
    epyc = json.loads((root / LINUX["ARCHIVE"] / "builds.json").read_bytes())
    heights = list(map(str, REPLAY["heights"]("ten")))
    refs = previous["blocks"] | later["blocks"]
    binaries = {name: prior["binaries"][name] for name in REPLAY["BINARY"]}
    network = "stock/cmd/ethrex/networks/mainnet/genesis.json"
    binaries[network] = previous["binaries"][network]
    training = {name: dict(sha256=epyc["training"][name], count=count, overlap=0)
                for name, count in (("prior", 28458), ("prior-26599502-26599601", 29481))}
    return dict(ref={n: refs[n] for n in heights}, codes=dict(zip(heights, CODES)),
                binaries=binaries, training=training)


def check_inputs(root, data):
    require(data == references(root), "inputs disagree with independent manifests")


def check_split(warmup, scored, training):
    seen = set(warmup + scored)
    require(len(seen) == len(warmup) + len(scored), "repeated evaluation transaction")
    for stream in training:
        require(seen.isdisjoint(stream), "training overlap")


def transactions(line):
    return [bytes.fromhex(t.removeprefix("0x")) for t in json.loads(line)["params"][0]["transactions"]]


def recheck_transactions(data, inputs, training):
    """Recheck original datastreams without giving a benchmark driver training data."""
    panels = []
    for n in REPLAY["heights"]("ten"):
        ref = data["ref"][str(n)]
        for ext in ("json", "rlp", "block"):
            require(digest(inputs / f"{n}.{ext}") == ref["sha256"][ext], "witness digest")
        signed = transactions((inputs / f"{n}.json").read_bytes())
        require(len(signed) == ref["transactions"], "wrong input length")
        panels.append(signed)
    priors = []
    for name, pin in data["training"].items():
        src = training / name / "payloads.jsonl"
        require(digest(src) == pin["sha256"], "unrecognized training input")
        with src.open("rb") as stream:
            signed = [raw for line in stream for raw in transactions(line)]
        require(len(signed) == len(set(signed)) == pin["count"], "prior count")
        priors.append(signed)
    check_split(panels[0], [t for p in panels[1:] for t in p], priors)


def check_record(row, data, native):
    require(all(type(row[k]) is int and row[k] >= 0 for k in ("t", "end", "free")), "bad clocks")
    require(type(row["rep"]) is int and all(type(x) in (int, float) for x in row["load"]),
            "bad launch data")
    if row["client"] == "geth":
        require(all(type(x) is int for x in row["coverage"]), "invalid coverage trace")
        for block in row["blocks"]:
            t = block["timing"]
            require(all(type(t[k]) is int for k in ("Create", "Done", "process_ns", "validate_ns",
                                                    "Whole", "Count")), "non-integral Geth timer")
    elif row["arm"] != "stock":
        stats = json.loads(row["stderr"][-1].split(" ", 1)[1])
        keys = {"frames", "native", "compiled", "interpreted", "compile_failures", "unhashed",
                "contention", "published", "discarded", "failures"}
        require(set(stats) == keys and all(type(v) is int and v >= 0 for v in stats.values()),
                "invalid ethrex counters")
    return REPLAY["validate"](row, data, native)


def metrics(row, times):
    result = dict(order=row["t"], scored=sum(times[1:]), all=sum(times), first=times[1],
                  remaining=sum(times[2:]), wall=row["end"] - row["t"], load=max(row["load"]))
    if row["panel"] == "ten":
        heights = REPLAY["heights"]("ten")
        point = times[heights.index(26608601)]
        result.update(point=point, point_share=100 * point / result["scored"], warm=times[0])
        for panel in ("sequence", "fresh"):
            result[panel] = sum(times[heights.index(n)] for n in REPLAY["heights"](panel)[1:])
    if row["client"] == "geth":
        for key in ("Create", "process_ns", "validate_ns", "Done"):
            result[key] = sum(b["timing"][key] for b in row["blocks"][1:])
    return result


def recover(lines, data, expected_native):
    order = list(REPLAY["schedule"]())
    require(len(lines) == len(order) == 268, "incomplete run")
    native = {k: v[2] for k, v in LINUX["PANELS"].items()}
    scores = {k: {} for k in REPLAY["PANELS"]}
    end = 0
    # Two Python 3.9 processes on macOS have separate monotonic clock origins.
    # Qualification ends after row 28. The 240 timed launches share a single clock.
    for i, (raw, key) in enumerate(zip(lines, order)):
        if i == 28:
            end = 0
        panel, client, rep, arm = key
        row = json.loads(raw)
        require(tuple(row[k] for k in ("panel", "client", "rep", "arm")) == key, "changed schedule")
        require(end <= row["t"], "overlapping clocks")
        end = row["end"]
        if key == ("ten", "ethrex", -1, "shared"):
            count = json.loads(row["stderr"][-1].split(" ", 1)[1])["native"]
            require(type(count) is int and count > 0, "invalid qualification")
            native[panel] = count
        times = check_record(row, data, native.get(panel))
        if rep >= 0:
            scores[panel][client, rep, arm] = metrics(row, times)
    require(native == expected_native and all(type(n) is int for n in expected_native.values()),
            "qualification mismatch")
    return scores


REPEAT = (("ethrex", "verify"), ("geth", "stock"), ("geth", "shared"),
          ("ethrex", "shared"), ("ethrex", "stock"))


def repeat_check(rows, data):
    """Audit a separate first-use diagnostic. Repeated transactions are never scored."""
    heights = [26599886, 26608601, 26608601]
    refs = [data["ref"][str(n)] for n in heights]
    sizes = [data["codes"][str(n)] for n in heights]
    require(len(rows) == len(REPEAT), "incomplete diagnostic")
    result = ["| Client | Arm | First validation ms | Immediate repeat ms |", "|---|---|---:|---:|"]
    end = 0
    for line, key in zip(rows, REPEAT):
        item = json.loads(line)
        row = item["row"]
        require(item["heights"] == heights, "unexpected diagnostic inputs")
        require((row["client"], row["arm"]) == key and row["rep"] == -1, "wrong diagnostic")
        require(end <= row["t"] < row["end"], "bad diagnostic clocks")
        end = row["end"]
        require(len(row["load"]) == 2 and all(0 <= x < 200 for x in row["load"])
                and row["free"] > 1.3 * 2**30, "diagnostic load or disk limit")
        require(key[0] != "geth" or not row["stderr"], "unexpected Geth output")
        times = LINUX["COMMON"]["validate_process"](row, refs, sizes, 0, stock_hash=False)
        require(sum(times) <= end - row["t"], "diagnostic timers exceed wall time")
        if key[1] != "verify":
            result.append(f"| {key[0]} | {key[1]} | {times[1] / 1e6:.2f} | {times[2] / 1e6:.2f} |")
    return result


def check_rejections(rows, data):
    """Reproduce the strict reuse rejections. Never return timing from these probes."""
    common = LINUX["COMMON"]
    refs = [data["ref"][n] for n in ("26599886", "26608601", "26608601")]
    sizes = [data["codes"][str(ref["number"])] for ref in refs]
    rejected = []
    require(len(rows) == 6, "incomplete Geth rechecks")
    for i, raw in enumerate(rows):
        row = json.loads(raw)
        require((row["client"], row["arm"], row["rep"]) == ("geth", "shared", -1)
                and not row["stderr"], "unexpected Geth recheck")
        try:
            common["validate_process"](row, refs, sizes, None, stock_hash=False)
        except ValueError as exc:
            if str(exc) != "missing code reuse":
                raise
            # validate_process stops at the failed hit test. Check the final
            # host bank independently, keeping the failed sample excluded.
            prev = row["blocks"][-2]["stats"]
            last = row["blocks"][-1]
            require(all(row["blocks"][n]["timing"]["Checks"][1] > 0 for n in (0, 1))
                    and last["timing"]["Checks"] == [sizes[-1], 0, 0, 0, 0],
                    "unexpected code query counters")
            bank, _ = common["GETH"]["block_stats"](last["stats"], prev, "guillotine")
            require(list(bank) == refs[-1]["frames"] and row["coverage"] == last["stats"]["frames"],
                    "coverage mismatch on rejected repeat")
            rejected.append(i)
    require(rejected == [0, 1, 3, 4], "changed Geth rejection set")


def audit(root):
    archive = root / ARCHIVE
    data = json.loads((archive / "inputs.json").read_bytes())
    check_inputs(root, data)
    manifest = json.loads((archive / "checks.json").read_bytes())
    for name in ("inputs.json", "native.json", "plan.md", "samples.jsonl",
                 "repeat.jsonl", "rechecks.jsonl"):
        require(digest(archive / name) == manifest["files"][name], f"changed {name}")
    require(digest(root / "scripts/apple_replay.py") == manifest["runner"], "changed live runner")
    raw = (archive / "samples.jsonl").read_bytes().splitlines(keepends=True)
    prefix = hashlib.sha256(b"".join(raw[:28])).hexdigest()
    require(prefix == manifest["qualification"], "changed qualification")
    native = json.loads((archive / "native.json").read_bytes())
    repeat_check((archive / "repeat.jsonl").read_bytes().splitlines(), data)
    check_rejections((archive / "rechecks.jsonl").read_bytes().splitlines(), data)
    return recover(raw, data, native)


def comparison(samples, client, control, metric="scored"):
    def get(arm):
        return [samples[client, i, arm] for i in range(12)]

    x, y = get(control), get("shared")
    changes = [100 * (b[metric] / a[metric] - 1) for a, b in zip(x, y)]
    order = [a["order"] < b["order"] for a, b in zip(x, y)]
    require(sum(order) == 6, "process order imbalance")
    load = [max(a["load"], b["load"]) for a, b in zip(x, y)]
    lower = sorted(range(12), key=lambda i: (load[i], i))[:6]
    drops = [median(changes[:i] + changes[i + 1:]) for i in range(12)]
    return dict(base=median(a[metric] for a in x) / 1e6, trial=median(b[metric] for b in y) / 1e6,
                delta=median(changes), wins=sum(v < 0 for v in changes),
                first=median(v for v, o in zip(changes, order) if o),
                second=median(v for v, o in zip(changes, order) if not o),
                quiet=median(changes[i] for i in lower), lo=min(drops), hi=max(drops))


def tables(scores):
    lines = ["| Reference | Transactions | Control ms | Guillotine ms | Change (95% interval) | Wins | Including warmup | Process wall |",
             "|---|---:|---:|---:|---:|---:|---:|---:|"]
    counts = {"ten": 1579, "sequence": 815, "mixed": 513, "fresh": 460}
    for panel, data in scores.items():
        for client, control, label in LINUX["CONTROLS"]:
            c = comparison(data, client, control)
            point, wins, lo, hi = LINUX["COMMON"]["effect"](
                data, client, control, "scored", True, pairs=12, seed=239521)
            require((point, wins) == (c["delta"], c["wins"]), "paired estimate mismatch")
            warm = comparison(data, client, control, "all")["delta"]
            wall = comparison(data, client, control, "wall")["delta"]
            lines.append(f"| {label} | {counts[panel]:,} | {c['base']:.2f} | {c['trial']:.2f} | "
                         f"{point:+.2f}% ({lo:+.2f} to {hi:+.2f}%) | {wins}/12 | {warm:+.2f}% | {wall:+.2f}% |")
    return lines


def sensitivity(scores):
    lines = ["| Reference | Sample | Control first | Guillotine first | Lower-load half | Drop one pair |",
             "|---|---|---:|---:|---:|---:|"]
    for panel, data in scores.items():
        for client, control, label in LINUX["CONTROLS"]:
            d = comparison(data, client, control)
            lines.append(f"| {label} | {panel} | {d['first']:+.2f}% | {d['second']:+.2f}% | "
                         f"{d['quiet']:+.2f}% | {d['lo']:+.2f} to {d['hi']:+.2f}% |")
    return lines


def details(scores):
    lines = ["| Reference | Ten-block metric | Control ms | Guillotine ms | Change (95% interval) | Wins |",
             "|---|---|---:|---:|---:|---:|"]
    for client, control, label in LINUX["CONTROLS"]:
        parts = [("first", "26,600,107"), ("remaining", "Following nine"),
                 ("point", "26,608,601"), ("sequence", "26,608,672–674"),
                 ("fresh", "26,608,787–789"), ("warm", "Warmup only")]
        if client == "geth":
            parts.extend([("Create", "Witness setup"), ("process_ns", "Processing"),
                          ("validate_ns", "Validation")])
        for key, title in parts:
            d = comparison(scores["ten"], client, control, key)
            _, _, lo, hi = LINUX["COMMON"]["effect"](
                scores["ten"], client, control, key, True, pairs=12, seed=239521)
            lines.append(f"| {label} | {title} | {d['base']:.2f} | {d['trial']:.2f} | "
                         f"{d['delta']:+.2f}% ({lo:+.2f} to {hi:+.2f}%) | {d['wins']}/12 |")
    return lines


def concentration(scores):
    data = scores["ten"]
    lines = ["| Reference | Median share of time at 26,608,601 | Guillotine share |", "|---|---:|---:|"]
    for client, control, label in LINUX["CONTROLS"]:
        shares = [median(data[client, i, arm]["point_share"] for i in range(12))
                  for arm in (control, "shared")]
        lines.append(f"| {label} | {shares[0]:.2f}% | {shares[1]:.2f}% |")
    return lines


def render(root):
    scores = audit(root)
    return ["## Common engine on Apple M3 Max with a separate warmup", "",
            "The ten-block comparison uses each client's own default. The second Geth control "
            "changes only witness-code hashing. Negative changes mean less elapsed time. "
            "The 33 warmup and 1,579 scored transactions were disjoint from both training sets. "
            "Block 26,608,601 consumed over 80% of each default's validation time. "
            "The small ethrex advantage disappeared on process wall time. "
            "These development blocks have appeared in earlier studies.", "",
            *tables({"ten": scores["ten"]}), "",
            f"[Workload sensitivity, timing boundaries and raw observations]({ARCHIVE}/README.md)"]


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--inputs", type=Path)
    parser.add_argument("--training", type=Path)
    args = parser.parse_args()
    if (args.inputs is None) != (args.training is None):
        parser.error("pass both --inputs and --training to recheck the original signed bytes")
    base = Path(__file__).resolve().parents[1]
    results = audit(base)
    if args.inputs is not None:
        recheck_transactions(references(base), args.inputs, args.training)
    groups = (tables, sensitivity, details, concentration)
    print("\n\n".join("\n".join(group(results)) for group in groups))
    repeated = (base / ARCHIVE / "repeat.jsonl").read_bytes().splitlines()
    print()
    print("\n".join(repeat_check(repeated, references(base))))
