# Sharing verified contract code in witness replays

This opt-in benchmark extends the [frame engine](../README.md) for the Geth and ethrex witness drivers. Both clients load the same VM binary. The VM computes Keccak over each logical code slice during witness validation. The host consumes the result for its code database. The VM can reuse that result during execution. Ordinary EVMC clients keep their existing ABI and behavior.

Use one synchronous scope per block on the validation thread. Geth locks its goroutine to the OS thread. The Rust example drops its guard even on unwinding. Starting a second scope fails. An explicit request with an unavailable provider fails the benchmark. Work on other threads continues on the normal VM path. The driver reads its environment once per process.

| GUILLOTINE_WITNESS_CODE | Purpose |
| --- | --- |
| unset or off | Default host hashing |
| hash | Engine Keccak without sharing. For Geth controls set GUILLOTINE_WITNESS_HASH_LIB to the standalone provider. |
| share | Copy the witness bytes into VM storage. Require length and full byte equality on each hit. |
| verify | Same as share, plus an independent host hash and VM recomputation on every hit |
| retain | Rust only. Transfer one strong reference per admitted executable allocation. |
| audit | Rust only. Repeat both checks on the retained path. |

Each thread owns at most 1,024 entries representing up to 8 MiB of logical code. Entries above 24,576 bytes, a full table or an index collision beyond the probe limit leave the normal digest path available. A table miss does not switch to a different EVM.

## Ownership contract

Only a trusted in-process adapter can make the immutable transfer. The Rust constructor builds the final padded Code privately. It passes the unpadded logical slice of that allocation to the engine, which computes Keccak itself. Only then does Rust publish the Code with its digest. The engine returns 2 when taking ownership of a boxed Bytes clone. On any other return Rust drops the clone immediately. The VM checks address and length only while that particular immutable allocation has a live strong owner. It detaches the table before releasing each reference once at block end. Arbitrary buffers, including Go and mutable VM memory, must use the copying path. The extension accepts no supplied code hashes. Do not expose its ownership callback across a process boundary.

The [optional ethrex experiment](deferred/README.md) delays construction of each host jump map until its first reader. It includes a matched LEVM control.

The [dispatch experiment](admission/README.md) uses a single VM binary to compare two interpreter preparation policies in Geth and ethrex.

The [December 17 engine adapter](current/README.md) runs the same drivers with Guillotine bca6022b. The commands below continue to export the historical engine.

## Build and check

From this directory, provide upstream checkouts in VM, GETH and ETHREX and use a new absolute directory OUT. Each preparation command calls the corresponding pinned benchmark exporter. The upstream trees remain untouched. The commands below target the measured arm64 macOS configuration with Zig 0.17.1, Go 1.27.4 and Rust 1.100.0.

```sh
set -eu
mkdir -p "$OUT"
bash prepare.sh engine "$VM" "$OUT/engine"
bash prepare.sh geth "$GETH" "$OUT/geth"
bash prepare.sh ethrex "$ETHREX" "$OUT/ethrex"
zig test evmc_code_scope.zig
zig test evmc_owned_scope.zig
(
  cd "$OUT/engine"
  zig build evmc -Dcpu=apple_m3 -Doptimize=ReleaseFast -Dllvm-jit=false -Dstrip=true -j1
)
mkdir "$OUT/standalone"
cp hash.zig "$OUT/engine/lib/voltaire/src/crypto/keccak_fast.zig" \
  "$OUT/engine/lib/voltaire/src/crypto/keccak_x64.zig" "$OUT/standalone/"
(
  cd "$OUT/standalone"
  zig build-lib hash.zig -OReleaseFast -mcpu=apple_m3 -fllvm -dynamic -fstrip -lc -femit-bin=hash.dylib
)
lib="$OUT/engine/zig-out/lib/libguillotine_evmc.dylib"
bash check.sh "$lib" "$OUT/standalone/hash.dylib"
(
  cd "$OUT/geth"
  CGO_ENABLED=1 go build -mod=readonly -o "$OUT/driver" ./cmd/guillotine-witness
  go test -mod=readonly ./core/stateless ./cmd/guillotine-witness
)
(
  cd "$OUT/ethrex"
  CARGO_PROFILE_RELEASE_DEBUG=0 cargo rustc --features ethrex-vm/c-kzg,ethrex-crypto/blst \
    --release --locked --target-dir "$OUT/target-adapter" -p ethrex-guest-program --example witness -- \
    -C "link-arg=$PWD/bridge.o" -C "link-arg=$PWD/witness_code.o"
)
```

The Rust patch targets only this native example. Both object files must be linked.

Build the baseline from an unmodified stock ethrex tree with a separate `--target-dir "$OUT/target-stock"`. These trees have identical package names and versions. Sharing a target directory can reuse the stock common and VM crates in the adapter, even when Cargo relinks the witness example. During qualification, require the prepared code count to equal the number of witness code entries and confirm that Guillotine accounted for every expected frame.

The hash-only provider lets stock Geth measure the same code hashing without loading a replacement VM.

## Qualify before measuring

Freeze the signed transactions for training, warmup and scoring separately. Check all three sets for pairwise overlap, including the warmup even when it is outside the scoring timer. Keep warmup and scored block order identical across arms.

Set both GUILLOTINE_EVMC and GUILLOTINE_EVMC_LIB to the same absolute library path. Use BENCH_MODE=guillotine for replacement runs, JIT=1, BENCH_JIT=1, FUSION=1, GUILLOTINE_OSAKA_ONLY=1 and GOMAXPROCS=2. For Geth supply a fresh zeroed 96-byte COVERAGE file per process, then run the driver with `--timed` and alternating payload JSON and witness RLP paths. Use GUILLOTINE_WITNESS_RECHECK=1 in qualification only. For ethrex run the example with decimal heights in a directory containing matching .block and .rlp files and stock/cmd/ethrex/networks/mainnet/genesis.json.

Require matching block hash, state and receipts roots, gas, transactions and frame coverage. Reject failures, unaccounted frames and missing sharing on these fixtures. Both hosts report five counters per block in the order prepared, hits, misses, lookups and logical bytes on hits. Geth uses timing.Checks and ethrex writes WITNESS_CODE after stopping its timer. A hit can replace a regular cache hit. It does not imply that a Keccak computation would otherwise have run. Include setup and teardown in the comparison, including any warmup in a separate result.
