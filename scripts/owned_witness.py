"""Reconcile the two common-engine witness panels against frozen block manifests."""
import hashlib
import itertools
import json
import random
import runpy
from pathlib import Path
from statistics import median

ARCHIVE = Path("results/owned-code-20261217")
GETH = runpy.run_path(str(Path(__file__).with_name("geth_witness.py")))
# Each tuple begins with the independent warmup.
HEIGHTS = {
    "sequence": (26599538, 26608672, 26608673, 26608674),
    "mixed": (26599538, 26600107, 26608787, 26608788, 26608789),
}
CODES = {"sequence": (148, 408, 376, 257), "mixed": (148, 281, 191, 127, 115)}
IDENTITY = ("number", "hash", "stateRoot", "receiptsRoot", "gasUsed", "transactions")


def require(ok, message):
    if not ok:
        raise ValueError(message)


def schedule(panel):
    arms = {c: ["stock", "current", "shared"] for c in ("geth", "ethrex")}
    if panel == "sequence":
        arms["geth"].insert(2, "separate")
        arms["ethrex"].insert(2, "copy")
    for client, choices in arms.items():
        for arm in choices + ["verify"]:
            yield client, -1, arm
        if "copy" in choices:
            yield client, -1, "recheck"
    rng = random.Random(157049 if panel == "sequence" else 158303)
    orders = {}
    for client, choices in arms.items():
        orders[client] = list(itertools.permutations(choices)) * (4 if len(choices) == 3 else 1)
        rng.shuffle(orders[client])
    for i in range(24):
        for client in rng.sample(list(arms), 2):
            for arm in orders[client][i]:
                yield client, i, arm


def references(root, panel):
    source = "witness-code-20261217" if panel == "sequence" else "mainnet-sequence-20261216"
    refs = json.loads((root / "results" / source / "inputs.json").read_text())["blocks"]
    result = [refs[str(n)] for n in HEIGHTS[panel]]
    require(sum(b["transactions"] for b in result[1:]) == (815 if panel == "sequence" else 513),
            "wrong sample")
    return result


def check_counts(counts, prepared, frames, sharing):
    require(len(counts) == 5 and all(type(v) is int and v >= 0 for v in counts), "bad code counters")
    n, hits, misses, total, volume = counts
    require(n == prepared and hits + misses == total, "incomplete code accounting")
    if sharing:
        require(0 < hits <= total <= frames and hits <= volume <= 24576 * hits, "missing code reuse")
    else:
        require(total == volume == 0, "sharing in hash-only control")


def validate(row, refs, panel):
    return validate_process(row, refs, CODES[panel], 514 if panel == "sequence" else 719)


def validate_process(row, refs, codes, expected_native, *, stock_hash=True):
    client, arm = row["client"], row["arm"]
    stock = arm == "stock" or (client == "geth" and arm == "stockhash")
    sharing = arm in ("shared", "verify", "copy", "recheck")
    require(len(row["blocks"]) == len(refs), "missing block")
    times = []
    if client == "geth":
        prev = {}
        for idx, (block, ref) in enumerate(zip(row["blocks"], refs)):
            require(all(block[k] == ref[k] for k in IDENTITY), "Geth block mismatch")
            require(block["replacement"] is (not stock), "unexpected Geth engine")
            bank, _ = GETH["block_stats"](block["stats"], prev, "stock" if stock else "guillotine")
            prev = block["stats"]
            require(list(bank) == ref["frames"], "Geth frame mismatch")
            t = block["timing"]
            stages = [t[k] for k in ("Create", "process_ns", "validate_ns", "Done")]
            require(min(stages) > 0 and sum(stages) <= t["Whole"], "incomplete Geth timer")
            require(t["Count"] == codes[idx], "Geth witness size")
            prepared = 0 if arm == "stock" and not stock_hash else t["Count"]
            check_counts(t["Checks"], prepared, sum(bank), sharing)
            times.append(t["Whole"])
        require(row["coverage"] == prev["frames"], "Geth coverage receipt")
    else:
        stderr = row["stderr"].copy()
        for idx, (line, ref) in enumerate(zip(row["blocks"], refs)):
            fields = line.split()
            require(fields[:-1] == [str(ref[k]) for k in IDENTITY], "ethrex block mismatch")
            times.append(int(fields[-1]))
            if sharing:
                require(stderr and stderr[0].startswith("WITNESS_CODE "), "missing code receipt")
                counts = list(map(int, stderr.pop(0).split()[1:]))
                check_counts(counts, codes[idx], sum(ref["frames"]), True)
                require(counts[3] == sum(ref["frames"]), "ethrex missing frame lookup")
        if not stock:
            require(len(stderr) == 1 and stderr[0].startswith("GUILLOTINE_RUN "), "missing VM receipt")
            stats = json.loads(stderr.pop().split(" ", 1)[1])
            frames = sum(sum(ref["frames"]) for ref in refs)
            require(stats["native"] == expected_native
                    and stats["interpreted"] + stats["native"] == stats["frames"] == frames,
                    "ethrex frame mismatch")
            require(not any(stats[k] for k in ("failures", "contention", "compile_failures", "unhashed")),
                    "incomplete ethrex execution")
        require(not stderr, "unexpected output")
    require(all(type(t) is int and t > 0 for t in times), "bad validation timer")
    return times


def panel_data(root, panel):
    directory = root / ARCHIVE
    manifest = json.loads((directory / "builds.json").read_text())
    prior = json.loads((root / "results/mainnet-sequence-20261216/inputs.json").read_text())
    binaries = manifest["binaries"]
    for name in ("stock-probe", "adapter-probe", "engine.dylib"):
        require(binaries[name] == prior["binaries"][name], "changed control")
    for name in ("driver157", "adapter157", "common156.dylib", "hash156.dylib"):
        require(len(bytes.fromhex(binaries[name])) == 32, "invalid binary hash")
    data = (directory / (panel + ".jsonl")).read_bytes()
    require(hashlib.sha256(data).hexdigest() == manifest["plans"][panel]["data"], "changed process log")
    refs = references(root, panel)
    expected = list(schedule(panel))
    lines = data.splitlines()
    require(len(lines) == len(expected), "missing process")
    last = 0
    batches = {}
    for raw, key in zip(lines, expected):
        row = json.loads(raw)
        require((row["client"], row["rep"], row["arm"]) == key, "changed process order")
        require(last <= row["t"] < row["end"], "overlapping processes")
        last = row["end"]
        times = validate(row, refs, panel)
        if key[1] >= 0:
            batches[key] = dict(scored=sum(times[1:]), all=sum(times),
                                wall=(last - row["t"]) * 1e9, order=row["t"],
                                first=times[1], remaining=sum(times[2:]))
    return batches


def effect(data, client, control, metric, intervals=False, *, pairs=24, seed=157521):
    changes = [[], []]
    half = pairs // 2
    for i in range(pairs):
        x = data[client, i, control]
        y = data[client, i, "shared"]
        changes[x["order"] < y["order"]].append(100 * (y[metric] / x[metric] - 1))
    require(list(map(len, changes)) == [half, half], "unbalanced order")
    values = changes[0] + changes[1]
    result = [median(values), sum(d < 0 for d in values)]
    if intervals:
        rng = random.Random(seed)
        boot = sorted(median(rng.choices(changes[0], k=half) + rng.choices(changes[1], k=half))
                      for _ in range(10000))
        result.extend([boot[249], boot[9749]])
    return result


def render(root):
    lines = [
        "## Shared witness engine on M3 Max",
        "",
        "Geth used the default EVM with the same Keccak provider as Guillotine. ethrex used its default implementation. Negative changes mean less time. The 57-transaction warmup overlaps an earlier training window. Scored transactions are separate.",
        "",
        "| Host | Scored transactions | Paired change | Wins | Including warmup |",
        "| --- | ---: | ---: | ---: | ---: |",
    ]
    for panel in HEIGHTS:
        data = panel_data(root, panel)
        for client in ("geth", "ethrex"):
            change, wins = effect(data, client, "stock", "scored")
            full, _ = effect(data, client, "stock", "all")
            n = 815 if panel == "sequence" else 513
            name = "Geth" if client == "geth" else client
            lines.append(f"| {name} | {n} | {change:+.2f}% | {wins}/24 | {full:+.2f}% |")
    lines.extend(["", "[Replay details and controls](results/owned-code-20261217/README.md) · [Build the opt-in drivers](evmc/stateful/witness/README.md)"])
    return lines


if __name__ == "__main__":
    base = Path(__file__).resolve().parents[1]
    for name in HEIGHTS:
        sample = panel_data(base, name)
        for host in ("geth", "ethrex"):
            for field in ("scored", "all", "wall", "first", "remaining"):
                print(name, host, field, *effect(sample, host, "stock", field, True))
