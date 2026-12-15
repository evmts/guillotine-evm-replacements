#!/usr/bin/env bash
# Run bridge, OCC cancellation, worker lifecycle -race tests, and differential runtime
# parity tests (stock vs Guillotine) on a prepared stateful Erigon tree.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
shared="$(cd "$here/../../go-stateful" && pwd)"
tree="${1:?usage: verify.sh <prepared-erigon-dir> <libguillotine_evmc.so|dylib>}"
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

GOMAXPROCS="$jobs" go test -p "$jobs" -mod=readonly -race -count=1 -run '^TestGuillotineUndoRelease$' ./execution/state

echo "=== 1. Erigon stateful bridge + OCC + lifecycle -race (GOMAXPROCS=$jobs) ==="
dd if=/dev/zero of="$tmp/bridge.cov" bs=96 count=1 2>/dev/null
GOMAXPROCS="$jobs" BENCH_MODE=guillotine COVERAGE="$tmp/bridge.cov" \
    go test -p "$jobs" -mod=readonly -race -count=1 -v ./execution/vm/stateful

echo "=== 2. Erigon runtime differential parity (stock vs guillotine, -race) ==="
for mode in stock guillotine; do
    dd if=/dev/zero of="$tmp/$mode.cov" bs=96 count=1 2>/dev/null
    GOMAXPROCS="$jobs" BENCH_MODE="$mode" COVERAGE="$tmp/$mode.cov" \
        go test -p "$jobs" -mod=readonly -race -count=1 -v \
        -run '^(TestStatefulBridge|TestLiveAccounts|TestNestedWorkerJournal|TestDifferentialStateParity)$' \
        ./execution/vm/runtime > "$tmp/$mode.log" 2>&1 || { tail -40 "$tmp/$mode.log"; exit 1; }
    grep -E 'deep | => |live (commit|child-revert|parent-revert)|parity ' "$tmp/$mode.log" > "$tmp/$mode.logic"
    echo "  $mode: $(wc -l < "$tmp/$mode.logic" | tr -d ' ') matched logic records"
done

diff -u "$tmp/stock.logic" "$tmp/guillotine.logic"
echo "PASS: Erigon stateful bridge + OCC + differential parity matched ($(wc -l < "$tmp/stock.logic" | tr -d ' ') records)"
