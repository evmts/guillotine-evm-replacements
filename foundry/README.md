# Foundry

The experimental adapter runs the compute fixture inside `forge test` using Guillotine's native JIT. The fork uses Foundry `160bc881`, an evm2-based development revision, and keeps Forge's inspector lifecycle, transaction processing and state. It takes over the known Osaka, static, host-independent ALU frame after initialization. Forge still handles all surrounding bytecode. [Pinned fork source](https://github.com/roninjin10/foundry/tree/555d17060b27f905e6c07a512be86889c6696f23)

## Run

Follow the [native build instructions](../reth/README.md#run) for `libguillotine_ffi.so`. Run `python3 scripts/checkout-forks.py foundry` from the repository root to populate `foundry/upstream`, then build from the `foundry` directory with Rust `nightly-2026-12-04` and Foundry's native build dependencies. These flags enable evm2's optimized tail-call dispatch.

```sh
RUSTFLAGS='-C target-cpu=native --cfg tco' cargo +nightly-2026-12-04 build \
  --manifest-path upstream/Cargo.toml --release --locked -p forge
```

Run the paired benchmark with the resulting Forge executable, the native library and [Solidity 0.8.34](https://github.com/ethereum/solidity/releases/tag/v0.8.34). Both paths use the same binary. The benchmark enables Guillotine by setting `FOUNDRY_GUILLOTINE_LIB`.

```sh
taskset -c 40 python3 bench.py upstream/target/release/forge \
  /tmp/guillotine-release/lib/libguillotine_ffi.so /path/to/solc-0.8.34
```

Each process executes the same test and checks all 4,096 return words. The benchmark requires matching Forge test gas and a native-execution diagnostic in the Guillotine run. Timing includes process startup, test discovery and the compilation of this program into native code. Solidity compilation is performed before the timed pairs.

## Results

Measured December 11, 2026 on Ubuntu 24.04, AMD EPYC 7443P, one test worker pinned to logical CPU 40 (`nyc-01`). Both engines passed all checks and reported 171,206,908 test gas in all 11 pairs. The table reports median wall time per Forge process.

| Workload | evm2 TCO | Guillotine Tier 2 JIT | Speedup |
| --- | ---: | ---: | ---: |
| `forge test`, 4,096 Osaka ALU calls | 78.095 ms | 29.693 ms | 2.63× |

[Raw samples](results.json)

## Earlier full-suite measurements

Earlier measurements on Linux EPYC 7443P covered 2,356 tests across Solady, Uniswap V4 Core, Morpho Blue and Spark PSM. The project reports a 1.52× aggregate wall-time ratio for Guillotine JIT. The published methodology records different host load windows for some engine runs. [Project status](https://github.com/evmts/guillotine/blob/50df26d6f4bb2dac581a9971fbc1f05ba9726287/docs/src/pages/status.mdx) · [Measurement caveats](https://github.com/evmts/guillotine/blob/50df26d6f4bb2dac581a9971fbc1f05ba9726287/bench/site/METHODOLOGY.md)

The [Guillotine Foundry accelerator](https://github.com/evmts/guillotine/tree/50df26d6f4bb2dac581a9971fbc1f05ba9726287/tools/foundry-accel) is available as a separate runner for a broader subset of Foundry artifacts.
