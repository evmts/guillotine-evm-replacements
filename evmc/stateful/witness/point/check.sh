#!/usr/bin/env bash
# Run from the directory containing the freshly built clients and test programs.
set -euo pipefail
root=$PWD
export BENCH_MODE=stock GUILLOTINE_POINT_MODE=both GUILLOTINE_POINT_LIB="$root/point.dylib"
test -s "$GUILLOTINE_POINT_LIB"
symbols=$(nm -gU "$GUILLOTINE_POINT_LIB")
grep -q '_guillotine_verify_point_v1$' <<<"$symbols"
if grep -q '_evmc_' <<<"$symbols"; then
    echo "Verification provider exports VM symbols" >&2
    exit 1
fi
(
    cd geth/core/vm
    "$root/gethtest" -test.run '^Test(WitnessPointParity|PrecompiledPointEvaluation)$' -test.v
)
input=$(python3 -c 'import json;print(json.load(open("geth/core/vm/testdata/precompiles/pointEvaluation.json"))[0]["Input"])')
receipt=$("$root/point_check" "$input" 2>&1)
test "$receipt" = 'POINT both 11 11 8 3'
echo "$receipt"
