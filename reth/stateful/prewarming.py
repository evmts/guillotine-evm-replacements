"""Untimed Reth prewarming diagnostic on five synthetic Prague blocks."""

import argparse
import json
from pathlib import Path

import replay
from replay import check, digest

GENESIS = "5d54fc988e85c7cc5dd680a8cce0997b69f86cf575c4e77e4663ff984b1370ee"
BLOCKS = "60262fd6a759904d42898aa17ccf9681e7dd2726cf7b6bb16744e597a7ba5d98"
COUNTS = (4, 5, 32, 128, 384)
TARGET = "0x0000000000000000000000000000dEaDbeEF1666"
RECEIPTS = Path(__file__).with_name("prewarm") / "receipts.json"


def verify_events(events, mode, disabled):
    # Speculative work may interleave with block processing. Check all events,
    # but only identify individual canonical frames in the disabled control.
    expected = sum(COUNTS) + 4 * len(COUNTS)
    check(len(events) >= expected, "missing frames")
    if disabled:
        check(len(events) == expected, "extra frames with prewarming disabled")
    for event in events:
        check(event["engine"] == mode, "engine")
        check(event["backend"] == ("evm2" if mode == "stock" else "evmc"), "backend")
        check(type(event["system"]) is bool, "system flag")
        for key in ("frames", "max_depth", "stack", "revision"):
            check(type(event[key]) is int, key)
        check(event["frames"] == 1 and event["max_depth"] == 0, "unexpected child")
        check(event["stack"] >= replay.STACK and event["revision"] == 13, "configuration")
        check(event["status"] == "success", "execution failed")
        if mode == "guillotine":
            check(event["fusion"] == "1", "fusion")
        if not event["system"]:
            check(event["to"] == TARGET, "contract")
    systems = [e for e in events if e["system"]]
    check(len(systems) == 4 * len(COUNTS), "system count")
    start = 0
    for i, count in enumerate(COUNTS):
        if disabled:
            group = events[start:start + count + 4]
            check(all(not e["system"] for e in group[2:-2]), "unexpected system call")
            replay.verify_group(group, TARGET, count)
            start += count + 4
        else:
            group = systems[i * 4:i * 4 + 4]
            replay.verify_group(group, TARGET, 0)
    return len(events) - expected


def run(args, blocks, receipts, mode, disabled, iteration):
    name = "disabled" if disabled else "default"
    stem = args.out / f"{iteration}-{name}-{mode}"
    results = []
    with replay.node(args, mode, stem, True, blocks[0]["payload"]["parentHash"], disabled) as call:
        for row, receipt in zip(blocks, receipts):
            p = row["payload"]
            ref = dict(case=row["count"], phase=name, block=row["block"], state=p["stateRoot"],
                       root=p["receiptsRoot"], gas=int(p["gasUsed"], 16), receipts=receipt)
            payload = dict(method="engine_newPayloadV4", params=[p, [], row["beacon"], []])
            head = dict.fromkeys(("headBlockHash", "safeBlockHash", "finalizedBlockHash"), row["block"])
            choice = dict(method="engine_forkchoiceUpdatedV3", params=[head, None])
            result = replay.replay_block(call, ref, payload, choice)
            results.append({k: result[k] for k in ref})
    events = list(map(json.loads, stem.with_suffix(".coverage").read_text().splitlines()))
    excess = verify_events(events, mode, disabled)
    if mode == "guillotine":
        stats = replay.verify_stats(stem.with_suffix(".log").read_text(), len(events), require_discard=False)
        check(stats["writeback"]["discarded"] == 0, "unexpected discarded writes")
    stem.with_suffix(".json").write_text(json.dumps(results, indent=2) + "\n")
    return events, dict(run=stem.name, frames=len(events), excess=excess)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for key in ("binary", "library", "fixtures", "out"):
        parser.add_argument(key, type=lambda arg: Path(arg).resolve())
    args = parser.parse_args()
    args.cache_mib = 4096
    args.genesis = args.fixtures / "genesis.json"
    source = args.fixtures / "blocks.json"
    check(digest(args.genesis) == GENESIS and digest(source) == BLOCKS, "fixture digest")
    blocks = json.loads(source.read_text())
    receipts = json.loads(RECEIPTS.read_text())
    check(tuple(len(b["payload"]["transactions"]) for b in blocks) == COUNTS, "block sizes")
    check(len(receipts) == len(blocks), "receipt count")
    paths = [args.binary, args.library, args.genesis, source, RECEIPTS, Path(__file__), Path(replay.__file__)]
    pins = {str(p): digest(p) for p in paths}
    args.out.mkdir()
    summary = []
    for iteration, step in enumerate((1, -1)):
        for disabled in (True, False)[::step]:
            traces = {}
            for mode in replay.ARMS[::step]:
                traces[mode], row = run(args, blocks, receipts, mode, disabled, iteration)
                print(row, flush=True)
                summary.append(row)
            if disabled:
                for a, b in zip(traces["stock"], traces["guillotine"]):
                    replay.verify_pair(a, b, frames=1)
    check(all(digest(p) == pins[str(p)] for p in paths), "changed inputs")
    (args.out / "results.json").write_text(json.dumps(dict(pins=pins, runs=summary), indent=2) + "\n")


if __name__ == "__main__":
    main()
