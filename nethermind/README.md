# Nethermind with Guillotine

## Upstream benchmark

The primary comparison uses Nethermind 2.3.0's `OpcodeChainBenchmarks` at commit `8b187c8c`. The selected cases are `Arithmetic`, `Bitwise`, and `Stack`. Each uses the upstream Osaka bytecode, calldata, state setup, 3,846-opcode normalization, 100,000 workload warmups, and 400,000 STOP refreshes. [Upstream benchmark source](https://github.com/NethermindEth/nethermind/blob/8b187c8ce01590ea60cfae0aa6cc0665bb70c74e/src/Nethermind/Nethermind.Evm.Benchmark/OpcodeChainBenchmarks.cs)

The [harness overlay](upstream/inject.py) selects the noncancelable cases, injects Guillotine via the existing `FrameCodeRunner<EthereumGasPolicy>` seam, and captures parity and coverage. Both variants still use the upstream frame entry, RETURN, cleanup, and in-memory state. The stock VM counts 3,846 opcodes per call, and the replacement adapter reports the fixture's known count at that boundary. The preflight checks gas, returned bytes, logs, refunds, and account state. The run rejects any selected frame that the replacement runner fails to finish.

BenchmarkDotNet medians on an AMD Ryzen 5 PRO 3600 with Ubuntu 24.04 and .NET 11.0.1. Each engine ran in a separate CLR process on logical CPU 2. Times are normalized per opcode using the upstream 3,846-opcode divisor. Guillotine used ReleaseFast EVMC with fusion enabled and the plug-in's fixed JIT-off setting. [Raw BenchmarkDotNet reports](upstream-results.json) · [Parity and frame coverage](upstream-parity.json)

| Upstream case | Nethermind | Guillotine | Speedup |
| --- | ---: | ---: | ---: |
| `Arithmetic` | 2.892 ns/opcode | 3.895 ns/opcode | 0.74× |
| `Bitwise` | 2.481 ns/opcode | 2.943 ns/opcode | 0.84× |
| `Stack` | 2.173 ns/opcode | 2.971 ns/opcode | 0.73× |

## Run

Use Linux x86-64, the .NET 11.0.101 SDK, Python 3, a C compiler, and the [pinned Guillotine build](../METHOD.md). From the repository root:

```sh
export GUILLOTINE_SOURCE=/absolute/path/to/guillotine
export GUILLOTINE_EVMC_LIB=/absolute/path/to/libguillotine_evmc.so
nethermind/upstream/run.sh --verify
taskset -c 2 nethermind/upstream/run.sh
```

The setup downloads the pinned Nethermind source and pins `Microsoft.Bcl.Cryptography` 10.0.16 for both variants. BenchmarkDotNet 0.15.8 uses its in-process toolchain for .NET 11, with separate invocations and JSON exports under `nethermind/upstream/.build/results/`. [Microsoft advisory](https://github.com/advisories/GHSA-jhxf-6qff-p2jg)

## Hosted JIT comparison

The default build retains the interpreter configuration used in the table above.
For a separate hosted JIT run on Linux x86-64 or Apple silicon, use the same
.NET SDK and the [frame build prerequisites](../evmc/stateful/README.md#build).
From the repository root, set `GUILLOTINE_SOURCE` as in [Run](#run) to a Git
clone of `evmts/guillotine` containing `d2462d8c634f966bce325cf2b49dcff12a3a80f7`.
`prepare.sh` exports that commit to a new directory without changing your checkout.

```bash
set -eu
work=$(mktemp -d)
evmc/stateful/prepare.sh "$GUILLOTINE_SOURCE" "$work/frame" frame
(cd "$work/frame" && zig build evmc -Doptimize=ReleaseFast -Dllvm-jit=false -Dstrip=true)
suffix=so
if [[ $(uname) == Darwin ]]; then suffix=dylib; fi
export GUILLOTINE_EVMC_LIB="$work/frame/zig-out/lib/libguillotine_evmc.$suffix"
export NETHERMIND_FRAME_MODE=hosted
export BENCH_BUILD_DIR="$work/benchmark"
nethermind/upstream/run.sh --verify
nethermind/upstream/run.sh
```

The frame library uses Guillotine’s native JIT. The build flag disables the
separate LLVM runtime JIT. The adapter passes a caller-owned output word and
a host whose callbacks abort on any unexpected access. It supports only the
prevalidated pure fixtures. A compilation failure, missing code hash or
contended VM fails verification. The tier counts include warmup. Check the
native count before interpreting a result as JIT performance.

Both modes compare the first and last warmup receipts before timing. The
runner checks that Guillotine completed every selected frame. The additional
STOP calls used for CLR warmup are outside the selected chains. This harness
does not measure execution of arbitrary contracts or full blocks.

### Paired hosted measurements

[Apple M5 results and raw measurements](upstream/results/m5-20261216) cover three warmed opcode chains.

With the same frame library and environment as above, choose a new output
directory and run both commands from the repository root.

```bash
nethermind/upstream/run.sh --hosted-pairs "$work/pairs"
python3 nethermind/upstream/hosted_pairs.py --recheck "$work/pairs"
```

The runner compares both engines against the archived receipts, then runs
Nethermind, Guillotine, Guillotine and Nethermind in separate CLR processes.
Each process uses four warmups and eight measured iterations per chain.
The result is two stock-to-Guillotine ratios per chain using the median
raw workload time per opcode, before BenchmarkDotNet overhead adjustment.
The output includes input hashes, logs, JSON reports and `summary.json`.

The audit counts setup, calibration, warmup, timed work and the GC sample. It
requires native execution and the same interpreted frame count as verification.
A failed run leaves the logs in place for diagnosis. Rechecking reads the
archived measurements without starting a CLR.

## Whole-node EXPB suite

Nethermind's default EXPB workflow uses Docker, 100 superblocks, and the AMD64 runner's staged `/mnt/sda/nethermind-flat-snapshot` plus `/mnt/sda/expb-data/github-action-compressed-mainnet-flat.yaml`. The block-pinned flat fixture lives at `/mnt/sda/nethermind-flat-25490000`. The exact staged snapshot and payload sizes are unavailable in the public workflow. Its campaign preflight checks for 2 GiB free at root and 10 GiB beyond staged data, and the job has a 12-hour limit. [Upstream EXPB workflow](https://github.com/NethermindEth/nethermind/blob/8b187c8ce01590ea60cfae0aa6cc0665bb70c74e/.github/workflows/run-expb-reproducible-benchmarks.yml) · [EXPB tool](https://github.com/NethermindEth/execution-payloads-benchmarks)

For sizing context, Nethermind documents a separate public Mainnet archive at block 26,032,570 with a 2.00 TB download, roughly 2.2 TB extracted, and 2.99 TB free required for restore. A whole-node Guillotine comparison needs the matching EXPB snapshot and payload corpus and a validated stateful integration. [Nethermind archive snapshot sizes](https://docs.nethermind.io/fundamentals/archive-snapshots/)

## Stateful integration (Osaka / BPO2)

The reproducible full-client stateful integration lives under [stateful/](stateful/README.md) with Linux x86_64 reproduction, prior-only PGO/BOLT (`26,607,930..26,608,029`), and scored EXPB (`26,608,030..26,609,029`) instructions in [LINUX.md](LINUX.md). It patches pinned canonical `evmts/guillotine` (`d2462d8c`) and `NethermindEth/nethermind` (`8b187c8c`) via `nm_execute_osaka_v4`, retaining Cold Tier 0, fused Tier 1, adaptive Tier 2 non-LLVM native JIT, `2^17` Keccak TLS caching, real `IWorldState` + non-opaque `FootprintRecorder` semantics, cooperative mid-execution cancellation, rollback, and multi-threaded worker pooling. Fair Linux x86_64 EXPB benchmarks are pending and are not reported in the root table yet.

The earlier shared arithmetic benchmark and its raw samples are kept as a [secondary synthetic example](SYNTHETIC.md).
