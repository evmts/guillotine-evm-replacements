# Run the witness drivers with the December 17 Guillotine engine

This optional target pairs [Guillotine bca6022b](https://github.com/evmts/guillotine/commit/bca6022b68430c50177df346286a5ad6cf8e9655) with the stateful Geth and ethrex witness adapter. Use the [original exporter](../README.md) to reproduce the earlier measurements on d2462d8c. Both drivers can select the new library without rebuilding the clients.

## What the library runs

* The exporter starts from a fresh archive of bca6022b. It restores the upstream EVMC and JIT tests omitted by the archive. The checkout is read only.
* The historical exporter produces the adapter in a temporary directory. Only the 20 files in [seed.sha256](seed.sha256) are copied. The [port](port.patch) updates the engine integration to the new revision. The exporter verifies the inputs and [final sources](engine.sha256) around the zero-context patch.
* The witness target has its own API and host database. The two upstream files remain available for inspection. Only the witness API is linked into this benchmark library. It keeps the adapter's batched storage writes, nested calls, scoped code sharing, output buffers and execution counters. Its JIT bridge retains the adapter's host calls. It borrows the engine JIT, releases dispatch entries through the engine cache and keeps the full chain ID.
* The optional EVMC code hash entry point checks supplied digests when requested and executes from the supplied bytes. The witness drivers use their existing scoped interfaces. Their verification modes recompute digests independently. This target measures the integrated adapter, including its benchmark-specific dispatch policy.

## Reproduce on Apple silicon

Use Zig 0.17.1 and a Rust toolchain able to build the locked crates. Set VM to a local Guillotine repository containing both commits and OUT to an existing scratch directory. Run the commands from this directory. The explicit target keeps the Rust archive paths consistent with Zig when selecting the M3 CPU.

```sh
set -eu
bash check.sh "$VM"
bash prepare.sh "$VM" "$OUT/current"
(
  cd "$OUT/current"
  zig build evmc test-evmc -Dtarget=aarch64-macos -Dcpu=apple_m3 \
    -Doptimize=ReleaseFast -Dllvm-jit=false -Dstrip=true -j1 --summary all
)
lib="$OUT/current/zig-out/lib/libguillotine_evmc.dylib"
bash ../check.sh "$lib" "$OUT/standalone/hash.dylib"
zig build-exe ../../test/frames.zig -O ReleaseFast -mcpu=apple_m3 -fllvm -lc -femit-bin="$OUT/frames"
"$OUT/frames" "$OUT/engine/zig-out/lib/libguillotine_evmc.dylib" "$lib"
```

Prepare the original library and standalone hash provider with the [parent instructions](../README.md) before the last two checks. Use the same machine for the drivers and frame tests. A passing frame differential establishes behavior on those cases only. Compare the clients on the same signed transactions, block roots, receipts, gas, frame counts and warmup before interpreting any timing.
