# Source snapshots for the code reuse experiment

These are isolated benchmark variants for macOS arm64. Neither callback
is part of the standard EVMC contract. Keep the experimental libraries
separate from production clients. In particular, the ethrex callback
relies on the witness constructor and the Rust owner being in the same
trusted process. Only that constructor supplies hashes, and it computes
them on the immutable bytes in the same call.

The patches target generated benchmark trees. Apply them in disposable
copies with `git apply --no-index` from each tree's root. Never patch a
running node. The compiled artifacts are identified in [builds.json](../builds.json).
Inputs are the [earlier archived digests](../../mainnet-sequence-20261216/inputs.json).
You need the corresponding RLP witnesses, block files and payloads to run
the clients. The index and its tests require only the archive.

## VM libraries

1. Prepare the [stateful engine](../../../evmc/stateful/prepare.sh) in
   `frame` mode at the pinned Guillotine revision. Keep three independent
   copies. Leave one unchanged for `engine.dylib`. Apply
   [geth-engine.patch](geth-engine.patch) to one for `shared103.dylib`
   and [ethrex-engine.patch](ethrex-engine.patch) to the last for
   `shared104.dylib`. All three retain JIT eligibility, the gas schedule,
   the host writeback path and the normal interpreter.
2. Use Zig 0.17.1 and run
   `zig build evmc -Dcpu=apple_m3 -Doptimize=ReleaseFast -Dllvm-jit=false -Dstrip=true -j1`.
   Save each resulting `zig-out/lib/libguillotine_evmc.dylib` under the
   name above. The measured builds reused the same prebuilt Rust libraries
   after [SHA-256 checks](static.sha) in place of the Cargo substep.
3. For the standalone Geth hash provider, put [hash.zig](hash.zig)
   alongside copies of the same tree's
   `lib/voltaire/src/crypto/keccak_fast.zig` and `keccak_x64.zig`.
   Build with `zig build-lib hash.zig -OReleaseFast -mcpu=apple_m3 -fllvm -dynamic -fstrip -lc -femit-bin=hash.dylib`.
   This library exports the hash and two accounting hooks. It cannot
   execute EVM frames.

## Geth

Use a [prepared Geth tree](../../../geth/stateful/prepare.sh) and apply
[geth-host.patch](geth-host.patch). Copy the
[witness driver](../../../geth/stateful/witness/main.go) and
[lookup.h](lookup.h) to a separate example directory under that module.
Apply [driver.patch](driver.patch) inside that directory.
The Go diffs have zero context. Use `git apply --no-index --unidiff-zero`
for these two files only, on the pinned inputs. The expected SHA-256
prefixes of database.go and main.go after patching are
`e063e589ee524acc` and `1a4e10eed38a3839`, respectively. For Darwin the
benchmark also includes a copy of the stateful package's
`receipt_linux.go` under `receipt_darwin.go`. Build the example with
Go 1.27.4, CGO enabled, and `go build -mod=readonly`. Use `--timed`
followed by alternating payload JSON and witness RLP paths. Supply
a fresh 96-byte zeroed file as `COVERAGE` per process and verify its
twelve counters against the last statistics record.

| Arm | BENCH_MODE | MODE105 | CODE_HASH105 | EVMC library |
| --- | --- | ---: | --- | --- |
| stock | stock | 3 | hash.dylib | engine.dylib, never loaded |
| current | guillotine | 3 | hash.dylib | engine.dylib |
| shared | guillotine | 1 | shared103.dylib | shared103.dylib |

The driver locks the calling goroutine to its OS thread. Each validation
opens and closes its own table. Any other thread still uses the ordinary
digest path. Set `RECHECK106=1` in the untimed qualification process for
every arm. Also run shared with `MODE105=2` to rehash each reuse in the
engine. The archive uses the driver's Whole clock. Excluding database
creation would move part of the experiment outside the measurement.

## ethrex

Start from the stock source at the [v34 pin](../../../ethrex/stateful/pins.json)
and from the [prepared adapter](../../../ethrex/stateful/prepare.sh)
in timed mode. Both use the [standard driver](standard.rs) as
`crates/guest-program/examples/witness.rs`. In a second copy of the adapter,
apply [ethrex-host.patch](ethrex-host.patch), replace that example with
[adapter.rs](adapter.rs), and compile [hook.c](hook.c) with
`clang -O2 -Wall -Wextra -Werror -c hook.c -o hook.o`.

Run Cargo in each tree with release debug information disabled. The
standard stock command is below. For adapters use `cargo rustc` with the
same arguments, then `-- -C "link-arg=$PWD/bridge.o"`. For the second
adapter add `-C "link-arg=$PWD/hook.o"` after the bridge object.

```sh
cargo build --features ethrex-vm/c-kzg,ethrex-crypto/blst --release --locked \
  -p ethrex-guest-program --example witness
```

| Arm | Example | MODE104 | EVMC library |
| --- | --- | ---: | --- |
| stock | standard, stock tree | 0 | unused |
| current | standard, prepared tree | 0 | engine.dylib |
| host | adapter | 0 | shared104.dylib |
| separate | adapter | 3 | shared104.dylib |
| shared | adapter | 1 | shared104.dylib |
| qualification only | adapter | 2 | shared104.dylib |

In the separate control, the host retains references but the engine
uses its ordinary path. Mode 2 checks every identity hit with a separate
Keccak calculation in the engine. Run from a directory containing
`stock/cmd/ethrex/networks/mainnet/genesis.json` and each height's
`.block` and `.rlp` files. Pass decimal heights in order.

For an isolated ownership test, append [identity.rs](identity.rs) to
`crates/common/types/block_execution_witness.rs` **after** applying the
host patch in a separate tree. Build the same adapter with this example.

```rust
fn main() {
    ethrex_common::types::block_execution_witness::check_identity(
        &ethrex_guest_program::crypto::NativeCrypto,
    );
}
```

## Run conditions

Use absolute paths for the shared libraries. Both `GUILLOTINE_EVMC` and
`GUILLOTINE_EVMC_LIB` point to the EVMC library. Set `GOMAXPROCS=2`,
`FUSION=1`, `JIT=1`, `BENCH_JIT=1` and `GUILLOTINE_OSAKA_ONLY=1`.
Use `BENCH_MODE=stock` for the default engine and `guillotine` otherwise.
Never include qualification timings. Use the [archived order](../samples.csv)
with one new process per row. At each height check hash, gas, state and
receipt roots and transaction count. Reject incomplete or mixed execution
using the original frame counters. The experiment aborts on a missing
library symbol or bad lifecycle. The callback interface has no production
recovery contract.
