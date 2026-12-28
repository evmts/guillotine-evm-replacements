#!/usr/bin/env python3
"""Verify exact stock vs Guillotine Osaka/BPO2 parity from ManagedParity JSONL outputs."""
import json
import sys
from pathlib import Path

if not __debug__:
    raise SystemExit("Run without -O so assertions execute")


def main() -> None:
    out_dir = Path(sys.argv[1])
    stock = [json.loads(line) for line in (out_dir / "stock.jsonl").read_text().splitlines() if line.strip()]
    native = [json.loads(line) for line in (out_dir / "guillotine.jsonl").read_text().splitlines() if line.strip()]
    events = [json.loads(line) for line in (out_dir / "events.jsonl").read_text().splitlines() if line.strip()]

    assert len(stock) == len(native) == len(events), (len(stock), len(native), len(events))
    assert len(stock) >= 100 and len(stock) % 2 == 0, len(stock)
    n = len(stock) // 2
    assert stock[:n] == stock[n:], "Stock pass 1 != pass 2"
    assert native[:n] == native[n:], "Guillotine pass 1 != pass 2"

    expected_outputs = {
        "clz-zero": 256,
        "clz-one": 255,
        "p256-exact": (1 << 256) + 1,
        "p256-bad": 1,
        "p256-low": 0,
        "modexp-exact": 1,
        "modexp-low": 0,
        "modexp-bound": 0,
        "modexp-valid": (3 << 504) + 1,
    }

    for i, (s_row, g_row, ev) in enumerate(zip(stock, native, events)):
        name = s_row["name"]
        assert ev["engine"] == "guillotine" and ev["fork"] == "Osaka-BPO2", (name, ev)
        assert ev["jit"] == 1 and ev["failures"] == 0 and ev["frames"] > 0, (name, ev)
        assert 0 <= ev["native"] <= ev["frames"], (name, ev)
        assert ev["gas"] - ev["left"] == g_row["rawFrameDelta"], (name, ev, g_row)

        s_cmp = dict(s_row)
        g_cmp = dict(g_row)
        if s_cmp["IsError"]:
            assert g_cmp["IsError"] and g_cmp["gas"] == s_cmp["gas"] == ev["gas"], (name, s_cmp, g_cmp, ev)
            s_cmp.pop("rawFrameDelta", None)
            g_cmp.pop("rawFrameDelta", None)
        assert s_cmp == g_cmp, f"Parity mismatch on {name} (pass {i // n + 1}): {[k for k in s_cmp if s_cmp[k] != g_cmp.get(k)]}\nSTOCK={s_cmp}\nGUILL={g_cmp}"

        if name in expected_outputs:
            assert int(s_row["output"], 16) == expected_outputs[name], (name, s_row["output"])
        if name == "p256-warm":
            assert s_row["gas"] < 200, (name, s_row["gas"])
        if name in ("nested-revert", "outer-reverts-child"):
            assert s_row["child"] == "0" and not s_row["logs"], (name, s_row)
        if name == "nested-success":
            assert s_row["child"] == "9", (name, s_row)
        if name.startswith("deep"):
            assert ev["frames"] == 1025, (name, ev)
        if name == "deep-storage":
            assert ev["loads"] == 1, (name, ev)
        if name.endswith("-hot") and i >= n:
            assert ev["native"] > 0, f"Expected Tier 2 JIT native frames on pass 2 of {name}: {ev}"
        if name == "negative-child-refund":
            assert ev["refund"] == 0 and s_row["first"] == "42", (name, ev, s_row)
        if name == "reverted-child-after-write":
            assert s_row["first"] == "42" and not s_row["logs"], (name, s_row)
        if name == "create-and-call":
            assert int(s_row["output"], 16) == 42 and ev["creates"] == 1 and ev["frames"] == 3, (name, s_row, ev)
        if name == "reset-zero":
            assert ev["refund"] == 19900, (name, ev)
        if name == "delegate-refund":
            assert ev["refund"] == 4800, (name, ev)
        if name == "revert-transient":
            assert int(s_row["output"], 16) == 0, (name, s_row)
        if name.startswith("delegate-code"):
            assert s_row["child"] == "42" and s_row["first"] == "100" and int(s_row["output"][:64], 16) == 0x1002, (name, s_row)
        if name == "reentrant":
            assert ev["frames"] > 100, (name, ev)
        if name in ("create", "create2"):
            assert ev["creates"] == 1 and int(s_row["output"], 16) > 0, (name, s_row, ev)

    assert events[-1]["codeHits"] >= n - 2, f"Expected high WorkerCodeStore hit count across pass 2: {events[-1]}"
    jit_native_total = sum(ev["native"] for ev in events)
    jit_compiles_total = sum(ev["compiles"] for ev in events)
    print(
        f"PASS: {len(stock)} managed Osaka/BPO2 state-root parity checks "
        f"(2x {n} cases, Tier 2 native_frames={jit_native_total}, compiles={jit_compiles_total}, "
        f"codeHits={events[-1]['codeHits']})"
    )


if __name__ == "__main__":
    main()
