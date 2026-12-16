#!/usr/bin/env bash
# Run bridge race tests, isolation/fault-retirement tests, and differential runtime
# parity tests (stock vs Guillotine) on a prepared stateful Geth tree.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
shared="$(cd "$here/../../go-stateful" && pwd)"
tree="${1:?usage: verify.sh <prepared-geth-dir> <libguillotine_evmc.so|dylib> [--require-hashed]}"
lib="${2:?provide path to libguillotine_evmc.so or .dylib}"
jobs="${BUILD_JOBS:-2}"

lib="$(cd "$(dirname "$lib")" && pwd)/$(basename "$lib")"
test -f "$lib"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

export CGO_ENABLED=1
export BENCH_JIT="${BENCH_JIT:-1}"
export FUSION="${FUSION:-1}"
export TOKEN_INIT="$shared/fixtures/erc20_bytecode.hex"
export GUILLOTINE_EVMC_LIB="$lib"
unset GUILLOTINE_NO_KECCAK_CACHE

cd "$tree"

echo "=== 1. Geth stateful bridge -race (GOMAXPROCS=$jobs) ==="
dd if=/dev/zero of="$tmp/bridge.cov" bs=96 count=1 2>/dev/null
GOMAXPROCS="$jobs" BENCH_MODE=guillotine COVERAGE="$tmp/bridge.cov" \
    go test -p "$jobs" -mod=readonly -race -count=1 -v ./core/vm/stateful

echo "=== 2. Geth fault retirement (GOMAXPROCS=1) ==="
dd if=/dev/zero of="$tmp/retire.cov" bs=96 count=1 2>/dev/null
GOMAXPROCS=1 BENCH_MODE=guillotine COVERAGE="$tmp/retire.cov" \
    go test -p 1 -mod=readonly -race -count=1 -v -run '^TestFaultRetirement$' ./core/vm/stateful

echo "=== 3. Geth runtime differential parity (stock vs guillotine, -race) ==="
for mode in stock guillotine; do
    dd if=/dev/zero of="$tmp/$mode.cov" bs=96 count=1 2>/dev/null
    GOMAXPROCS="$jobs" BENCH_MODE="$mode" COVERAGE="$tmp/$mode.cov" \
        go test -p "$jobs" -mod=readonly -race -count=1 -v \
        -run '^(TestStatefulBridge|TestLiveAccounts|TestNestedWorkerJournal|TestDifferentialStateParity|TestAccessListVisibility|TestWorkerCodeCache|TestCreateTargetJournal|TestTransientSameTransaction)$' \
        ./core/vm/runtime > "$tmp/$mode.log" 2>&1 || { tail -40 "$tmp/$mode.log"; exit 1; }
    grep -q -- '--- PASS: TestAccessListVisibility ' "$tmp/$mode.log"
    grep -q -- '--- PASS: TestWorkerCodeCache ' "$tmp/$mode.log"
    grep -q -- '--- PASS: TestCreateTargetJournal ' "$tmp/$mode.log"
    grep -q -- '--- PASS: TestTransientSameTransaction ' "$tmp/$mode.log"
    grep -E 'deep | => |live (commit|child-revert|parent-revert)|parity ' "$tmp/$mode.log" > "$tmp/$mode.logic"
    echo "  $mode: $(wc -l < "$tmp/$mode.logic" | tr -d ' ') matched logic records"
done

diff -u "$tmp/stock.logic" "$tmp/guillotine.logic"
if [[ ${3:-} == --require-hashed ]]; then
    dd if=/dev/zero of="$tmp/hash.cov" bs=96 count=1 2>/dev/null
    GOMAXPROCS="$jobs" BENCH_MODE=guillotine COVERAGE="$tmp/hash.cov" \
        go test -p "$jobs" -mod=readonly -tags guillotine_hash_audit -race -count=1 -v \
        -run '^TestWorkerCodeCache$' ./core/vm/runtime > "$tmp/hash.log" 2>&1 || {
            tail -40 "$tmp/hash.log"; exit 1;
        }
    for event in 'hashed cold retry succeeded' 'hashed omitted-code hit'; do
        grep -Fxq "$event" "$tmp/hash.log" || { echo "Missing $event" >&2; exit 1; }
        echo "Observed $event"
    done
fi
echo "PASS: Geth stateful bridge + differential parity matched ($(wc -l < "$tmp/stock.logic" | tr -d ' ') records)"
