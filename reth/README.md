# Reth

For Engine API measurements, use the [stateful full-node replay](stateful/README.md). The example below measures a host-independent loop.

[Reth v2.12.1](https://github.com/paradigmxyz/reth/tree/v2.12.1) exposes `EvmFactory::configure_evm`. The example creates an `EthEvmConfig` with a custom factory that sets evm2's `InterpreterRunner`. It uses the unchanged upstream Reth crates.

The runner hands the example's Osaka ALU loop to Guillotine and returns the same halt reason, gas and output to Reth's EVM. Reth still owns the message lifecycle. The runner accepts the fixed, host-independent fixture, with evm2 handling other bytecode or fork rules. This scope excludes node consensus, synchronization and RPC timing.

## Run

Build the native library from [Guillotine `50df26d6`](https://github.com/evmts/guillotine/tree/50df26d6f4bb2dac581a9971fbc1f05ba9726287) with Zig 0.17.1. Run these commands from its checkout.

```sh
zig build shared -Doptimize=ReleaseFast -Dcpu=native --prefix /tmp/guillotine-release
```

From the `reth` directory, use Rust `nightly-2026-12-04`, Cargo and Reth's native build tools. Use the same Reth binary and CPU for both engines. The `--cfg tco` option enables evm2's tail-call dispatch for the baseline. The fixture uses arithmetic and memory, so the example leaves evm2's optional cryptographic accelerator features off.

```sh
RUSTFLAGS='-C target-cpu=native --cfg tco' cargo +nightly-2026-12-04 build --release --locked
taskset -c 40 target/release/reth-guillotine-example /tmp/guillotine-release/lib/libguillotine_ffi.so jit
taskset -c 40 target/release/reth-guillotine-example /tmp/guillotine-release/lib/libguillotine_ffi.so tier1
```

The JIT configuration disables the cold tier, enables opcode fusion, and compiles after one call. The fused Tier 1 run uses the same configuration with JIT disabled. Timing starts after 4,000 calls per engine and alternates baseline and Guillotine across 11 pairs of 50,000 calls. The parity gate expects `RETURN`, a 32-byte output word of `1065`, and `38,935` frame gas used. The JIT run additionally requires its native-frame counter to cover every warmed and timed call.

## Results

Measured December 11, 2026 on Ubuntu 24.04, AMD EPYC 7443P, one thread pinned to logical CPU 40 (`nyc-02`). All 554,001 fixture calls per configuration ran through the adapter. All 554,001 JIT calls executed native frames.

| Configuration | evm2 TCO | Guillotine | Speedup |
| --- | ---: | ---: | ---: |
| Warm Tier 2 JIT | 13.626 µs | 1.954 µs | 6.97× |
| Warm fused Tier 1 | 13.672 µs | 7.485 µs | 1.83× |

[JIT samples](results-jit.json) · [Tier 1 samples](results-tier1.json)

## Earlier mainnet replay

Guillotine's existing 100-block Osaka replay measured 29,560 transactions in blocks 26,498,000–26,498,099. Cold replay on Linux EPYC 7443P took 1,461.3 ms for Guillotine Tier 2 with threshold 512, 1,514.8 ms for Guillotine Tier 1, 1,579.6 ms for evm2 TCO and 2,208.1 ms for REVM v43. The historical replay used an unpublished Reth harness. [Project status](https://github.com/evmts/guillotine/blob/50df26d6f4bb2dac581a9971fbc1f05ba9726287/docs/src/pages/status.mdx) · [Measurement caveats](https://github.com/evmts/guillotine/blob/50df26d6f4bb2dac581a9971fbc1f05ba9726287/bench/site/METHODOLOGY.md)
