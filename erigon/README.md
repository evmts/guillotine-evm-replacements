# Erigon

The fork adds an opt-in `vm.Config.OsakaFrameExecutor` to Erigon v3.8.3. Both backends enter `vm.EVM.Run` under the same Osaka rules. The stock path uses Erigon's generated interpreter loop and the replacement path sends registered stateless bytecode to Guillotine through EVMC v12. The example covers untraced frames without state access, precompiles, nested calls or block context opcodes.

- [Erigon fork and example](https://github.com/evmts/erigon/blob/2c36b4da4254ea52d47878e9a9edad7e98abf5dd/execution/vm/guillotine_bench_test.go)
- [Upstream v3.8.3](https://github.com/erigontech/erigon/tree/0c8ba465bd6377e548dc7ab573adb43c1d6f0cd0)

## Official workload

Erigon's `BenchmarkSimpleLoop` provides `loop-100M`, `loop2-100M`, and `loop3-100M`. The patch enables the Guillotine executor in the benchmark's existing runtime helper. Both modes retain the original bytecode, 100 million gas budget, timed `EVM.Call`, snapshot handling, and out-of-gas checks. The patch selects Osaka for both modes because standard EVMC v12 ends at Osaka and Erigon's runtime defaults to Amsterdam. The warm-up also checks for empty output. [Upstream benchmark](https://github.com/erigontech/erigon/blob/0c8ba465bd6377e548dc7ab573adb43c1d6f0cd0/execution/vm/runtime/runtime_bench_test.go#L172) · [Benchmark patch](official-runtime.patch)

The measured checkout applies that patch to the fork above. These selected cases are tight stateless loops that exercise stack operations, jumps, and fused dispatch.

Median of nine alternating pairs on an AMD Ryzen 5 PRO 3600 running Ubuntu 24.04. Both engines used logical CPU 2 and `GOMAXPROCS=1`. Guillotine used ReleaseFast EVMC with fusion enabled and the EVMC plug-in's fixed JIT-off setting. [Raw samples and parity receipts](upstream-results.json)

| Upstream case | Erigon | Guillotine | Speedup |
| --- | ---: | ---: | ---: |
| `loop-100M` | 85.73 ms/call | 17.16 ms/call | 5.00× |
| `loop2-100M` | 103.67 ms/call | 12.30 ms/call | 8.43× |
| `loop3-100M` | 102.90 ms/call | 12.18 ms/call | 8.45× |

See [Reproduce](#reproduce) for the commands to run both suites.

## Secondary frame measurements

Median warm frame latency from nine alternating pairs, with `GOMAXPROCS=1` and affinity to logical CPU 36 on a shared Linux AMD EPYC 7443P host. The timed path includes frame execution, gas accounting and result handling. Guillotine uses fusion with the stock EVMC cold tier and fixed JIT-off setting. [Raw samples and parity log](results.json) · [Frame summary](summary.json)

| Workload | Erigon | Guillotine | Speedup |
| --- | ---: | ---: | ---: |
| `add-one` | 137.0 ns/call | 1,814.0 ns/call | 0.08× |
| `add-loop-1024` | 33,136.0 ns/call | 10,183.0 ns/call | 3.25× |
| `loop3-100M` | 96,596,692.0 ns/call | 13,953,895.0 ns/call | 6.92× |

Guillotine took 13.2× as long as Erigon for `add-one`. Both variants returned 42 at 24 gas and 1,065 at 38,935 gas. The parity test also covers REVERT and out-of-gas. `loop3-100M` uses the upstream benchmark's bytecode and 100,000,000 gas budget at the frame boundary. Both implementations ran out of gas. [Erigon BenchmarkSimpleLoop](https://github.com/erigontech/erigon/blob/0c8ba465bd6377e548dc7ab573adb43c1d6f0cd0/execution/vm/runtime/runtime_bench_test.go#L172)

The Guillotine library was built with Zig 0.17.1 and `zig build evmc shared napi -Doptimize=ReleaseFast -Dstrip=true -j6`. [Guillotine source pin](https://github.com/evmts/guillotine/tree/50df26d6f4bb2dac581a9971fbc1f05ba9726287)

## Reproduce

Use Go 1.26.8, a C/C++ compiler, Python 3.11 or later, and the Guillotine EVMC library built with Zig 0.17.1 and `-Doptimize=ReleaseFast`.

Run from the benchmark repository root with `jj` and `patch` on your PATH. Set `GUILLOTINE_EVMC_LIB` to the absolute path of the shared library. Run the frame suite on the clean fork first. Then apply the official workload patch once and run the upstream suite.

```sh
(
  set -e
  python3 scripts/checkout-forks.py erigon
  python3 geth/measure.py erigon erigon/upstream --suite frames \
    --library "$GUILLOTINE_EVMC_LIB" --out /tmp/erigon-results.json

  patch -d erigon/upstream -p1 < erigon/official-runtime.patch
  python3 geth/measure.py erigon erigon/upstream --suite upstream \
    --library "$GUILLOTINE_EVMC_LIB" --out /tmp/erigon-upstream-results.json
)
```

Add `--cpu <logical-cpu>` to either measurement on Linux to pin both backends to the same core. The frame suite runs the Go parity test before collecting samples. The upstream suite checks the pinned revision and verifies that the patch can be reversed.

### Repeat a run

The patch stays in `erigon/upstream`. The checkout script requires a clean fork at the pinned revision, so inspect `jj --no-pager -R erigon/upstream diff --git` before repeating the setup.

- **Upstream suite only** — With just the official patch applied, rerun the last `measure.py` command.
- **Both suites** — If the only changes are from the patch, undo it with `patch -d erigon/upstream -R -p1 < erigon/official-runtime.patch` and repeat the sequence.
- **Other local edits** — Leave the checkout intact. From the benchmark repository root, run `jj --no-pager workspace add -r @ ../erigon-bench-clean`. Run the sequence in that new workspace.

## Stateful node integration

The reproducible full-node stateful integration for upstream `erigontech/erigon` v3.8.3 (`0c8ba465bd6377e548dc7ab573adb43c1d6f0cd0`) lives under [stateful/](stateful/README.md) with shared C/ABI runtime files in [../go-stateful/](../go-stateful/README.md). It embeds the shared stateful EVMC v12 library ([../evmc/stateful/](../evmc/stateful/README.md)) with batched write-back, pooled 128 MiB deep-call workers, `IntraBlockState` journaling, and OCC `state.ErrDependency` cancellation attribution.

