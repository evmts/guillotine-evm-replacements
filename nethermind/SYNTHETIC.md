# Nethermind with Guillotine

[Nethermind 2.3.0](https://github.com/NethermindEth/nethermind/tree/8b187c8ce01590ea60cfae0aa6cc0665bb70c74e) exposes an experimental `FrameCodeRunner<EthereumGasPolicy>` constructor parameter. [GuillotineRunner.cs](GuillotineRunner.cs) uses that parameter to run the shared Osaka arithmetic loop on Guillotine EVMC. Nethermind still owns world state and frame lifecycle. Its own RETURN operation stages the native output after the adapter restores the terminal memory and gas.

The example accepts the untraced, noncancelable, top-level loop beginning at PC 0. Other frame shapes stay on Nethermind's interpreter. The adapter has no EVMC state callbacks. Nethermind documents runner registration for read-only query environments. This example constructs the VM directly in its benchmark process. [FrameCodeRunner contract](https://github.com/NethermindEth/nethermind/blob/8b187c8ce01590ea60cfae0aa6cc0665bb70c74e/src/Nethermind/Nethermind.Evm/FrameCodeRunner.cs)

## Run

Use Linux x86-64, the .NET 11.0.101 SDK, a C compiler, Python 3 and the pinned Guillotine EVMC release build. From the standalone repository root:

```sh
export GUILLOTINE_SOURCE=/absolute/path/to/guillotine
export GUILLOTINE_EVMC_LIB=/absolute/path/to/libguillotine_evmc.so
nethermind/run.sh --verify
nethermind/run.sh
```

The script builds from Nethermind's pinned upstream source archive. It pins `Microsoft.Bcl.Cryptography` 10.0.16 in the temporary source tree for both variants so the .NET package audit remains enabled. [Microsoft advisory](https://github.com/advisories/GHSA-jhxf-6qff-p2jg)

## Historical synthetic benchmark

[Program.cs](Program.cs) follows Nethermind's own BenchmarkDotNet [EvmBenchmarks workload harness](https://github.com/NethermindEth/nethermind/blob/8b187c8ce01590ea60cfae0aa6cc0665bb70c74e/src/Nethermind/Nethermind.Evm.Benchmark/EvmBenchmarks.cs). It runs the same VM transaction entry point with the stock interpreter or the injected frame runner. Each call rents fresh frame state and resets the same in-memory world state. Setup verifies output word 1065, 38,935 execution gas, 11,273 opcodes, unchanged account state and zero logs or refund. The release build uses .NET tiered PGO. The EVMC library enables fusion and retains its dispatch cache. Its Tier 0 policy is fixed and native JIT is off.

Linux x86-64, AMD EPYC 7443P, CPU 39, .NET 11.0.1, SDK 11.0.101.
BenchmarkDotNet 0.15.8 used its in-process toolchain with six warmup
iterations and twelve measured iterations per engine. The table uses
BenchmarkDotNet's reported median.

| Workload | Nethermind | Guillotine | Speedup |
| --- | ---: | ---: | ---: |
| Osaka add loop × 1,024 | 22.82 µs/call | 9.02 µs/call | 2.53× |

[BenchmarkDotNet report](results.json) · [Raw output and build identity](results.log)
