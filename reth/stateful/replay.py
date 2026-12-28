"""Cold Engine API comparisons on Reth's Prague gas benchmark fixtures."""

import argparse
import base64
from contextlib import contextmanager
import hashlib
import hmac
import json
import os
from pathlib import Path
import secrets
import socket
import statistics
import subprocess
import tempfile
import time
import urllib.error
import urllib.request

REFERENCE = Path(__file__).with_name("prague.json")
GENESIS = "bd9545ac35013408cb6fc953bfda1aae9f170e7420852978c7c52befe86c045a"
HEAD = "0x58b0689a8ff37dc82cd2840dabcd79afae585d9a261ac5658e4720a9a5ade187"
STACK = 128 * 1024 * 1024
ARMS = ("stock", "guillotine")
# The node is always on loopback, so ignore any configured HTTP proxy.
OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def check(ok, detail):
    if not ok:
        raise ValueError(detail)


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def fixtures(root):
    rows = []
    for ref in json.loads(REFERENCE.read_text()):
        path, = (root / ref["phase"] / f"{ref['case']:06}").glob("*.txt")
        check(digest(path) == ref["fixture_sha256"], path)
        payload, choice = map(json.loads, path.read_bytes().splitlines())
        check(payload["method"] == "engine_newPayloadV4", path)
        check(choice["method"] == "engine_forkchoiceUpdatedV3", path)
        block = payload["params"][0]
        check(block["blockHash"] == ref["block"], path)
        check(choice["params"][0]["headBlockHash"] == ref["block"], path)
        rows.append((ref, payload, choice))
    check(len(rows) == 9, "incomplete fixture set")
    return rows


def encode(data):
    return base64.urlsafe_b64encode(data).rstrip(b"=")


def rpc(ports, key, method, params):
    engine = method.startswith("engine_")
    headers = {"Content-Type": "application/json"}
    if engine:
        message = encode(b'{"alg":"HS256","typ":"JWT"}') + b"." + encode(
            json.dumps({"iat": int(time.time())}).encode()
        )
        signature = encode(hmac.digest(key, message, "sha256"))
        headers["Authorization"] = "Bearer " + (message + b"." + signature).decode()
    body = json.dumps(dict(method=method, params=params, id=1, jsonrpc="2.0")).encode()
    req = urllib.request.Request(f"http://127.0.0.1:{ports[int(engine)]}", body, headers)
    with OPENER.open(req, timeout=240) as reply:
        response = json.load(reply)
    check(response.get("error") is None, (method, response.get("error")))
    return response["result"]


def replay_block(call, ref, payload, choice):
    times = []
    for request in (payload, choice):
        start = time.perf_counter_ns()
        result = call(request["method"], request["params"])
        times.append(time.perf_counter_ns() - start)
        status = result.get("payloadStatus", result)
        check(status["status"] == "VALID" and status["latestValidHash"] == ref["block"], status)
    h = call("eth_getBlockByNumber", ["latest", False])
    receipts = call("eth_getBlockReceipts", [h["hash"]])
    check(len(receipts) == len(payload["params"][0]["transactions"]), ref["case"])
    actual = dict(block=h["hash"], state=h["stateRoot"], root=h["receiptsRoot"],
                  gas=int(h["gasUsed"], 16),
                  receipts=hashlib.sha256(json.dumps(receipts, sort_keys=True).encode()).hexdigest())
    for field, value in actual.items():
        check(value == ref[field], (ref["case"], ref["phase"], field, value, ref[field]))
    return dict(actual, case=ref["case"], phase=ref["phase"], payload_ns=times[0], fc_ns=times[1])


def verify_stats(log, frames=45, *, require_discard=True):
    def record(tag):
        row, = [line for line in log.splitlines() if line.startswith(tag + " ")]
        return json.loads(row.split(" ", 1)[1])

    ev = record("RETH_EVMC_STATS")
    wb = record("RETH_WB_STATS")
    for counters in (ev, wb):
        for key, value in counters.items():
            check(type(value) is int and value >= 0, ("invalid counter", key, value))
    check(ev["jit"] == ev["stats_available"] == ev["keccak_cache"] == wb["enabled"] == 1,
          "missing instrumentation or unexpected configuration")
    check(ev["native"] + ev["interpreted"] == wb["frames"] == frames, "frame count")
    check(ev["unhashed"] == ev["failures"] == ev["contention"] == wb["failures"] == 0,
          "EVMC counters")
    check(ev["initial_state"] == 0 and ev["threshold"] == 2, "cold admission")
    check(wb["stores"] > 0 and wb["published"] > 0 and (not require_discard or wb["discarded"] > 0),
          "writeback paths missing")
    return dict(evmc=ev, writeback=wb)


def verify_group(events, destination, transactions=1):
    # Two pre-block system calls, transactions, then two request contracts.
    expected = [
        (True, "0x000F3df6D732807Ef1319fB7B8bB8522d0Beac02"),
        (True, "0x0000F90827F1C53a10cb7A02335B175320002935"),
        *[(False, destination)] * transactions,
        (True, "0x00000961Ef480Eb55e80D19ad83579A64c007002"),
        (True, "0x0000BBdDc7CE488642fb579F8B00f3a590007251"),
    ]
    check([(e["system"], e["to"]) for e in events] == expected, "block execution coverage")


def verify_audit(stock, candidate):
    check(len(stock) == len(candidate) == 45, "missing execution events")
    for i in range(0, len(stock), 5):
        group = stock[i:i + 5]
        system = [x["to"] for x in group if x["system"]]
        check(len(system) == len(set(system)) == 4, "system execution coverage")
    for a, b in zip(stock, candidate):
        verify_pair(a, b, frames=1)


def verify_pair(a, b, frames, *, revision=13, depth=None):
    check(a["engine"] == "stock" and b["engine"] == "guillotine", "unexpected engine")
    check(a["backend"] == "evm2" and b["backend"] == "evmc", "unexpected backend")
    for event in (a, b):
        check(type(event["system"]) is bool, "system flag")
        for key in ("stack", "revision", "frames", "max_depth", "gas", "left", "refund"):
            check(type(event[key]) is int, ("invalid execution field", key))
        check(event["stack"] >= STACK, "worker stack")
    check(b["fusion"] == "1" and b["revision"] == revision, "unexpected execution configuration")
    if depth is None:
        depth = frames - 1
    check(b["frames"] == frames and b["max_depth"] == depth, "frame")
    # EVMC_SUCCESS has no discriminator for STOP vs RETURN with zero bytes.
    if a["stop"] != b["stop"]:
        check(a["stop"] == "Return" and b["stop"] == "Stop"
              and a["status"] == "success" and a["output"] == "0x", "halt mismatch")
    for field in ("system", "to", "gas", "left", "status", "output", "refund",
                  "revision", "frames", "max_depth", "children"):
        check(a[field] == b[field], (field, a[field], b[field]))


def nested_checks(call, coverage):
    # On the untimed node after the block audit. All eth_call overrides are local.
    caller, parent, child = ["0x" + b * 20 for b in ("af", "ab", "cd")]
    target = "73" + child[2:]
    delegate = "5f5f5f5f" + target + "5af45f525f546020525f5c60405260605ff3"
    write = "602a5f55602b5f5d"
    prior = "602a5f55"
    # Size the child, then copy one byte of either the child or the parent.
    # Keep it above the three words returned by the existing delegate probe.
    def copy_then_call(source):
        prefix = target + "3b50" + "60015f6060" + source + "3c"
        return prefix + delegate.removesuffix("60605ff3") + "60805ff3"

    cases = [
        (delegate, write + "00", [1, 42, 43]),
        (delegate, write + "5f5ffd", [0, 0, 0]),
        (prior + delegate, "5f546001015f5500", [1, 43, 0]),
        (prior + delegate, "602b5f555f5fa05f5ffd", [0, 42, 0]),
        ("5f5f5f5f" + target + "5afa5f5260205ff3", write + "00", [0]),
        (copy_then_call(target), write + "00", [1, 42, 43, 0x60 << 248]),
        (copy_then_call("30"), write + "00", [1, 42, 43, 0x73 << 248]),
    ]
    events = []
    for body, callee, words in cases:
        request = {"from": caller, "to": parent, "gas": hex(12_000_000)}
        overrides = {parent: {"code": "0x" + body}, child: {"code": "0x" + callee},
                     caller: {"balance": hex(10**21)}}
        offset = coverage.stat().st_size
        output = call("eth_call", [request, "latest", overrides])
        check(output == "0x" + "".join(f"{x:064x}" for x in words), "child state")
        event, = map(json.loads, coverage.read_bytes()[offset:].splitlines())
        check(event["frames"] == 2 and event["max_depth"] == 1, "missing nested frame")
        check(event["status"] == "success" and event["output"] == output, "call outcome")
        events.append(event)
    return events


def verify_nested(stock, candidate):
    check(len(stock) == len(candidate) == 7, "missing nested checks")
    check(all(x["calls"] == 1 for x in candidate), "call callback missing")
    check(candidate[0]["tstore"] and candidate[3]["logs"], "transient or log callback missing")
    for a, b in zip(stock, candidate):
        verify_pair(a, b, frames=2)
        check(b["system"] is False, "unexpected system invocation in nested probe")


@contextmanager
def node(args, mode, stem, audit, genesis_hash=HEAD, disable_prewarming=False):
    env = dict(os.environ, RUST_MIN_STACK=str(STACK), BENCH_MODE=mode,
               GUILLOTINE_EVMC_LIB=str(args.library), GUILLOTINE_JIT="1",
               RETH_WB="1", FUSION="1", BENCH_FUSION="1")
    for name in ("COVERAGE", "GUILLOTINE_NO_KECCAK_CACHE"):
        env.pop(name, None)
    if audit:
        env["COVERAGE"] = str(stem.with_suffix(".coverage"))
    with tempfile.TemporaryDirectory() as tmp, stem.with_suffix(".log").open("x") as log:
        key = secrets.token_bytes(32)
        Path(tmp, "jwt").write_text(key.hex())
        with socket.socket() as http, socket.socket() as auth:
            ports = []
            for sock in (http, auth):
                sock.bind(("127.0.0.1", 0))
                ports.append(sock.getsockname()[1])
        cmd = [args.binary, "node", "--full", "--chain", args.genesis, "--datadir", "data",
               "--disable-discovery", "--max-inbound-peers", "0", "--max-outbound-peers", "0",
               "--addr", "127.0.0.1", "--nat", "none", "--no-persist-peers", "--ipcdisable",
               "--http", "--http.addr", "127.0.0.1", "--http.port", str(ports[0]),
               "--authrpc.addr", "127.0.0.1", "--authrpc.port", str(ports[1]),
               "--authrpc.jwtsecret", "jwt", "--log.file.directory", "logs",
               "--engine.cross-block-cache-size", str(args.cache_mib)]
        if disable_prewarming:
            cmd.append("--engine.disable-prewarming")
        proc = subprocess.Popen(cmd, cwd=tmp, env=env, stdout=log, stderr=log)
        try:
            def call(method, params):
                return rpc(ports, key, method, params)

            deadline = time.monotonic() + 180
            while True:
                check(proc.poll() is None, stem)
                try:
                    head = call("eth_getBlockByNumber", ["latest", False])
                    break
                except (urllib.error.URLError, ConnectionError):
                    if time.monotonic() >= deadline:
                        raise
                    time.sleep(0.1)
            check(head["hash"] == genesis_hash, "unexpected genesis")
            yield call
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=45)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
                raise
        check(proc.returncode == 0, stem)


def run(args, rows, mode, tag, audit=False):
    stem = args.out / f"{tag}-{mode}"
    with node(args, mode, stem, audit) as call:
        samples = []
        for row in rows:
            samples.append(replay_block(call, *row))
            if audit:
                events = stem.with_suffix(".coverage").read_text().splitlines()
                check(len(events) == 5 * len(samples), "missing or excess block events")
                verify_group(list(map(json.loads, events[-5:])), row[0]["destination"])
        if audit:
            trace = stem.with_suffix(".coverage")
            blocks = list(map(json.loads, trace.read_text().splitlines()))
            check(mode == "stock" or (sum(x["sstore"] for x in blocks) > 0 and
                  sum(x["creates"] for x in blocks) > 0), "missing writeback or create")
            nested = nested_checks(call, trace)
    if mode == "guillotine":
        stats = verify_stats(stem.with_suffix(".log").read_text(), 59 if audit else 45)
        stem.with_suffix(".stats.json").write_text(json.dumps(stats, indent=2) + "\n")
    stem.with_suffix(".json").write_text(json.dumps(samples, indent=2) + "\n")
    if audit:
        return blocks, nested
    return totals(samples)


def totals(samples):
    setup = sum(row["payload_ns"] for row in samples if row["phase"] == "setup")
    testing = sum(row["payload_ns"] for row in samples if row["phase"] == "testing")
    forkchoice = sum(row["fc_ns"] for row in samples)
    return dict(setup=setup, testing=testing, forkchoice=forkchoice,
                combined=setup + testing + forkchoice)


def summarize(pairs):
    summary = {}
    for metric in ("setup", "testing", "forkchoice", "combined"):
        ratios = [p["stock"][metric] / p["guillotine"][metric] for p in pairs]
        summary[metric] = dict(median_ratio=statistics.median(ratios),
                               wins=sum(x > 1 for x in ratios))
    return summary


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for arg in ("binary", "library", "genesis", "eest_tests", "out"):
        parser.add_argument(arg, type=Path)
    parser.add_argument("--rounds", type=int, default=12)
    parser.add_argument("--cache-mib", type=int, default=4096)
    args = parser.parse_args()
    for name in ("binary", "library", "genesis", "eest_tests", "out"):
        setattr(args, name, getattr(args, name).resolve())
    check(args.rounds >= 2 and args.rounds % 2 == 0, "need balanced pairs")
    check(args.cache_mib > 0, "cache size")
    check(digest(args.genesis) == GENESIS, "genesis digest")
    rows = fixtures(args.eest_tests)
    args.out.mkdir()

    def pins():
        return dict(binary=digest(args.binary), library=digest(args.library),
                    genesis=digest(args.genesis), reference=digest(REFERENCE),
                    driver=digest(Path(__file__)))

    before = pins()
    stock, candidate = [run(args, rows, mode, "audit", True) for mode in ARMS]
    verify_audit(stock[0], candidate[0])
    verify_nested(stock[1], candidate[1])
    pairs = []
    for i in range(args.rounds):
        order = ARMS[::-1] if i % 2 else ARMS
        pairs.append({mode: run(args, rows, mode, i) for mode in order})
    check(pins() == before, "inputs changed")
    counters = [json.loads((args.out / f"{i}-guillotine.stats.json").read_text())
                for i in range(args.rounds)]
    result = dict(pins=before, cache_mib=args.cache_mib, pairs_ns=pairs,
                  baseline="instrumented evm2 interpreter", counters=counters,
                  summary=summarize(pairs))
    (args.out / "results.json").write_text(json.dumps(result, indent=2) + "\n")
    print(result["summary"])


if __name__ == "__main__":
    main()
