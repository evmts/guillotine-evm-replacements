# Stateful Reth replay

This benchmark runs Reth 2.12.1 through its Engine API on six Prague gas
benchmarks and three setup blocks. It measures full payload processing plus
fork choice, including RPC serialization, transport and response parsing. The blocks branch from a fixture genesis. They do not measure
mainnet sync, and the timed cases contain no nested EVM calls.

The same Reth executable runs both arms. Reth owns transaction processing,
account access, host state, precompiles and receipts. The stock runner calls the instrumented
evm2 1.0.0 interpreter with match dispatch. Reth’s own JIT is off. The replacement sends the frame to Guillotine via EVMC v12 and
publishes storage changes through the stateful writeback interface. The
[patch](strict.patch) aborts on inspector dispatch or missing runner dispatch.
This is a benchmark binary for isolated test data. Inspection and ordinary
node operation outside the benchmark are unsupported.

A frame retains the bytecode loaded by its latest code-size query. A
subsequent copy or call can consume that value once if the source address
matches. The original query still performs account access and warming.
Every child call, creation or self-destruct clears the saved value before
the host can change code or roll back a checkpoint.

## Build from the repository root

Use a 64-bit Unix host with Bash, Git, Python 3.9+, a C/C++ toolchain,
libclang, Rust 1.100.0 stable and Zig 0.17.1. Set
`GUILLOTINE` to a Git checkout containing the [pinned engine](../../evmc/stateful/README.md).
Use the same CPU target for both arms. The build enables jemalloc as in the
upstream Reth default features. This matters because Reth allocates the
cross-block cache on first use. Both arms disable release LTO and enable
the portable cryptography feature for BLST and c-kzg. Upstream release
settings can differ, including thin LTO and JIT support. Use the published
Reth executable as a separate control when comparing against the release.

```bash
set -eu
work=$(mktemp -d)
curl -fLsS https://codeload.github.com/paradigmxyz/reth/tar.gz/refs/tags/v2.12.1 -o "$work/reth.tar.gz"
curl -fLsS https://static.crates.io/crates/evm2/evm2-1.0.0.crate -o "$work/evm2.crate"
RUSTFLAGS='-C target-cpu=native' bash reth/stateful/build.sh \
    "$work/reth.tar.gz" "$work/evm2.crate" "$work/node"
bash evmc/stateful/prepare.sh "$GUILLOTINE" "$work/engine" frame
(cd "$work/engine" && zig build evmc -Doptimize=ReleaseFast -Dllvm-jit=false -Dstrip=true -Dcpu=native)
lib="$work/engine/zig-out/lib/libguillotine_evmc.so"
if [ "$(uname -s)" = Darwin ]; then lib="$work/engine/zig-out/lib/libguillotine_evmc.dylib"; fi
```

Both source archives are checked by SHA-256 before extraction. Use a new
output directory for each build and replay. The standalone EVMC library
lacks the required writeback interface.

## Run the fixture suite

```bash
pin=a41de9a7c4ae711135a678aa851530eb996010a1
curl -fLsS "https://codeload.github.com/NethermindEth/gas-benchmarks/tar.gz/$pin" -o "$work/suite.tar.gz"
tar -xzf "$work/suite.tar.gz" -C "$work"
curl -fLsS "https://media.githubusercontent.com/media/NethermindEth/gas-benchmarks/$pin/scripts/genesisfiles/geth/zkevmgenesis.json" -o "$work/genesis.json"
python3 -m unittest discover -s reth/stateful
python3 reth/stateful/replay.py "$work/node/reth-stateful" "$lib" \
    "$work/genesis.json" "$work/gas-benchmarks-$pin/eest_tests" "$work/run"
```

The [reference](prague.json) pairs the original file digests with saved stock
Reth block commitments and SHA-256 digests of JSON-encoded full RPC receipts
using sorted keys. The driver checks the exact fixture hashes before starting.
Each process starts on a new data directory with discovery disabled. The
first pair audits all 45 frames, including four system calls per block.
It compares gas, refunds, output, status and child digests. EVMC collapses a
successful zero-byte RETURN and STOP into the same status. Seven additional
untimed calls on those audit nodes check nested storage updates, transient
state, child rollback, logs, static calls and code copies with matching
and different source addresses. Each audit process must record 59 frames.
Each timed process must record 45.

The timed runs disable event logging and alternate the first engine over
12 pairs. Both arms use a 128 MiB worker stack minimum and a 4096 MiB
cross-block cache. The total includes the first cache allocation and any lazy library loading. Startup,
receipt queries and shutdown are outside the timer. Use `--cache-mib 64`
for a separately labeled sensitivity run. Keep the default run for comparison.

Each payload and fork choice must be VALID with the expected latest valid
hash. Block hash, gas, state root, receipt root and full receipt digest must
match for every timed block. Check the raw logs for interpreted and native
frame counts. Enabling JIT admission alone does not establish native execution.
The driver writes `results.json` only after all checks pass. It records counters and separate setup, testing, fork choice and combined
totals. Its median ratio
uses stock time divided by replacement time in each pair. Values above one
favor Guillotine.

## Untimed prewarming diagnostic

Reth can execute transactions speculatively. Two nodes can import identical
blocks while recording different numbers of EVM frames. Run this check
separately from timing and training. It uses five synthetic Prague blocks
with 4, 5, 32, 128 and 384 independent signed transactions. The contract
increments one storage slot per sender. Geth supplies the block commitments.
The RPC receipt digests in `prewarm/receipts.json` come from stock Reth.

From this directory, point `GETH` at a pristine go-ethereum checkout at
`8f1cb1550562e2066276b9b815af025758e03926`. Use a fresh directory for the
generated chain. The generator uses deterministic test keys only.
Run these commands in the same shell as the build above. They reuse its
`work` and `lib` variables.

```bash
fixtures=$(mktemp -d)
generator="$PWD/prewarm/generate.go"
(cd "$GETH" && go build -mod=readonly -o "$fixtures/generate" "$generator")
(cd "$fixtures" && ./generate)
python3 -m unittest test_replay test_prewarming
python3 prewarming.py "$work/node/reth-stateful" "$lib" "$fixtures" "$fixtures/results"
```

The driver alternates launch order over eight fresh nodes. With
`--engine.disable-prewarming` each engine must emit 553 user frames and
20 system frames in canonical order. Each pair must agree on gas, status,
return data and child accounting. With default settings the driver checks
engine selection and system calls and reports the number of frames above
573. The default trace alone cannot identify which transaction executions
were speculative. Both settings require the pinned genesis, block hashes,
state roots, receipt roots, RPC receipt digests and gas. No elapsed times
from this diagnostic enter the rankings.

### Untimed Osaka dispatch audit

Use the same strict binary for both arms. Start from independent copies of the
verified post-26,608,029 database. Use one fresh process per arm, with
`--engine.disable-prewarming`, no inspector, no unrelated RPC executions,
`BENCH_MODE=stock` or `BENCH_MODE=guillotine`, and `COVERAGE` pointing to
a new absolute `dispatch.jsonl` in that arm's result directory. Keep the
same worker stack and bridge settings as the Prague audit. Capture stderr
in `node.log` through graceful shutdown for the final counters. Export
`canonical.jsonl` and `receipts.jsonl` as described in METHOD.md.

From the repository root run

```sh
python3 reth/stateful/audit_osaka.py chronology-v2/prior-26607930-26608029 \
  expb-26608029-1000 ref/1000 stock-audit guillotine-audit
```

This checks the frozen input split and both result sets before streaming
the paired traces. It checks four ordered system calls per block, compares
the intervening root outcomes and child digests, and reconciles total
frames with EVMC and writeback counters. Plain transfers and direct
precompiles may have no interpreter entry. Transaction counts therefore
bound the number of user roots from above. Matching traces alone cannot
detect identical omissions in both arms or prove binary provenance.
Retain the strict runner patch, binary and library hashes, launch arguments
and profile provenance. Keep coverage off during timing and match
prewarming between timed arms. Do not apply this check to interleaved
speculative traces.
