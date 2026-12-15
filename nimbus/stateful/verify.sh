#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
BRIDGE_DIR="$(cd "$HERE/../../c-stateful" && pwd)"
DSO="${1:?usage: verify.sh /path/to/libguillotine_evmc.so [nimbus-git-repo]}"

echo "==> [1/2] Checking nimbus.patch and stateful.nim ABI & structural invariants"
python3 -E - "$HERE" "$BRIDGE_DIR" <<'PY'
from pathlib import Path
import re
import sys

here = Path(sys.argv[1])
bridge = Path(sys.argv[2])

patch_txt = (here / "nimbus.patch").read_text()
assert "execution_chain/evm/interpreter_dispatch.nim" in patch_txt
assert "+include stateful" in patch_txt
assert "+    if stateModeFast():" in patch_txt
assert "+      c.executeStateful()" in patch_txt
assert "+        stateNative(1)" in patch_txt
assert "+    stateNative(0)" in patch_txt

nim = (here / "stateful.nim").read_text()
for req in (
    "doAssert sizeof(CallMsg) == 184",
    "doAssert sizeof(ReturnMsg) == 72",
    "doAssert sizeof(Context) == 256",
    "doAssert sizeof(StateVtable) == 18 * sizeof(pointer)",
    'importc: "state_run_v2"',
    'importc: "state_mode"',
    'importc: "state_output"',
    'importc: "state_free"',
    "doAssert c.fork == FkOsaka and not c.tracingEnabled",
    "newSeqOfCap[Topic]",
):
    assert req in nim, f"Missing expected invariant in stateful.nim: {req}"

# Cross-check exact StateVtable field order against c-stateful/state_host.h
hdr = (bridge / "state_host.h").read_text()
m_hdr = re.search(r"typedef struct StateVtable \{(.*?)\} StateVtable;", hdr, re.S)
assert m_hdr, "Could not locate StateVtable in state_host.h"
c_fields = re.findall(r"\(\*(\w+)\)\(", m_hdr.group(1))
assert len(c_fields) == 18, f"Expected 18 StateVtable C fields, found {len(c_fields)}"

m_nim = re.search(r"StateVtable \{\.bycopy\.\} = object\n(.*?)\n\nstatic:", nim, re.S)
assert m_nim, "Could not locate StateVtable in stateful.nim"
nim_fields = [line.strip().split(":")[0] for line in m_nim.group(1).splitlines() if ":" in line]
assert len(nim_fields) == 18, f"Expected 18 StateVtable Nim fields, found {len(nim_fields)}"

# Check case-insensitive underscore-stripped name alignment for all 18 slots!
for idx, (cf, nf) in enumerate(zip(c_fields, nim_fields)):
    assert cf.replace("_", "").lower() == nf.lower(), (
        f"StateVtable slot {idx} mismatch: C={cf} vs Nim={nf}"
    )

print("  OK patch, ABI size assertions, and 18-slot StateVtable field-order alignment")
PY

echo "==> [2/2] Running shared c-stateful real-DSO verification"
"$BRIDGE_DIR/verify.sh" "$DSO"

if [[ -n "${2:-}" ]]; then
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    for mode in timed audit; do
        "$HERE/prepare.sh" "$2" "$tmp/$mode" "$mode"
        test -s "$tmp/$mode/bridge.o"
        cmp "$HERE/stateful.nim" "$tmp/$mode/execution_chain/evm/stateful.nim"
        if [[ -n "${NIM:-}" ]]; then
            # Exercise the actual linker pragma at the same include depth as interpreter_dispatch.
            evm="$tmp/$mode/execution_chain/evm"
            awk '{print} /^[{][.]passl:/ {exit}' "$evm/stateful.nim" > "$evm/link_probe.nim"
            cat >> "$evm/link_probe.nim" <<'NIM'
proc stateMode(): cint {.importc: "state_mode".}
discard stateMode()
NIM
            echo 'include evm/link_probe' > "$tmp/$mode/execution_chain/link_main.nim"
            "$NIM" c --skipParentCfg:on --skipProjCfg:on --hints:off --nimcache:"$tmp/cache-$mode" --passL:-ldl --passL:-pthread \
                "$tmp/$mode/execution_chain/link_main.nim"
        fi
        git -C "$tmp/$mode" submodule status vendor/nimbus-build-system vendor/nimbus-eth2 > "$tmp/$mode.modules"
        test "$(wc -l < "$tmp/$mode.modules")" -eq 2
    done
    cmp "$tmp/timed.modules" "$tmp/audit.modules"
    cmp "$tmp/timed/execution_chain/evm/interpreter_dispatch.nim" "$tmp/audit/execution_chain/evm/interpreter_dispatch.nim"
fi

echo "==> Nimbus bridge checks passed. Compile the node separately with the release Makefile."
