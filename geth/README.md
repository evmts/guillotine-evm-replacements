# Geth

[Linux mainnet witness comparisons and raw validation records](../results/epyc-witness-20261217/README.md) cover the opt-in stateful driver.

The fork adds an opt-in `vm.Config.OsakaFrameExecutor` to Geth v1.17.11. The benchmark enters `vm.EVM.Run` in both modes. Stock Geth dispatches through its interpreter, and Guillotine dispatches through the EVMC v12 adapter. The adapter accepts registered bytecode that uses stack, calldata, memory, arithmetic and control flow. Its scope is untraced Osaka frames without state access, precompiles, nested calls or block context opcodes.

- [Geth fork and example](https://github.com/roninjin10/go-ethereum-guillotine/blob/dda80f11f66d0ad3437454bd90863ab6aca6e829/core/vm/guillotine_bench_test.go)
- [Upstream v1.17.11](https://github.com/ethereum/go-ethereum/tree/8f1cb1550562e2066276b9b815af025758e03926)

## Official workload

Geth's `BenchmarkSimpleLoop` provides `loop-100M` and `loop2-100M`. The patch enables the Guillotine executor in the benchmark's existing runtime helper, using its default Cancun rules and its 100 million gas budget. Both modes retain the same timed `runtime.Call`. The warm-up verifies empty output, exhausted gas, and the out-of-gas status. [Upstream benchmark](https://github.com/ethereum/go-ethereum/blob/8f1cb1550562e2066276b9b815af025758e03926/core/vm/runtime/runtime_test.go#L465) · [Benchmark patch](official-runtime.patch)

The measured checkout applies that patch to the fork above. These selected cases are tight stateless loops that exercise stack operations, jumps, and fused dispatch.

Median of nine alternating pairs on an AMD Ryzen 5 PRO 3600 running Ubuntu 24.04. Both engines used logical CPU 2 and `GOMAXPROCS=1`. Guillotine used ReleaseFast EVMC with fusion enabled and the EVMC plug-in's fixed JIT-off setting. [Raw samples and parity receipts](upstream-results.json)

| Upstream case | Geth | Guillotine | Speedup |
| --- | ---: | ---: | ---: |
| `loop-100M` | 136.22 ms/call | 17.24 ms/call | 7.90× |
| `loop2-100M` | 211.55 ms/call | 12.28 ms/call | 17.23× |

See [Reproduce](#reproduce) for the commands to run both suites.

## Secondary frame measurements

Median warm frame latency from nine alternating pairs, with `GOMAXPROCS=1` and affinity to logical CPU 36 on a shared Linux AMD EPYC 7443P host. The timed path includes frame execution, gas accounting and result handling. Guillotine uses fusion with the stock EVMC cold tier and fixed JIT-off setting. [Raw samples and parity log](results.json) · [Frame summary](summary.json)

| Workload | Geth | Guillotine | Speedup |
| --- | ---: | ---: | ---: |
| `add-one` | 264.3 ns/call | 1,794.0 ns/call | 0.15× |
| `add-loop-1024` | 59,509.0 ns/call | 9,530.0 ns/call | 6.24× |

Guillotine took 6.8× as long as Geth for `add-one`. Both variants returned 42 at 24 gas and 1,065 at 38,935 gas. The parity test also covers REVERT and out-of-gas.

The Guillotine library was built with Zig 0.17.1 and `zig build evmc shared napi -Doptimize=ReleaseFast -Dstrip=true -j6`. [Guillotine source pin](https://github.com/evmts/guillotine/tree/50df26d6f4bb2dac581a9971fbc1f05ba9726287)

## Reproduce

Use Go 1.26.8, a C compiler, Python 3.11 or later, and the Guillotine EVMC library built with Zig 0.17.1 and `-Doptimize=ReleaseFast`.

Run from the benchmark repository root with `jj` and `patch` on your PATH. Set `GUILLOTINE_EVMC_LIB` to the absolute path of the shared library. Run the frame suite on the clean fork first. Then apply the official workload patch once and run the upstream suite.

```sh
(
  set -e
  python3 scripts/checkout-forks.py geth
  python3 geth/measure.py geth geth/upstream --suite frames \
    --library "$GUILLOTINE_EVMC_LIB" --out /tmp/geth-results.json

  patch -d geth/upstream -p1 < geth/official-runtime.patch
  python3 geth/measure.py geth geth/upstream --suite upstream \
    --library "$GUILLOTINE_EVMC_LIB" --out /tmp/geth-upstream-results.json
)
```

Add `--cpu <logical-cpu>` to either measurement on Linux to pin both backends to the same core. The frame suite runs the Go parity test before collecting samples. The upstream suite checks the pinned revision and verifies that the patch can be reversed.

### Repeat a run

The patch stays in `geth/upstream`. The checkout script requires a clean fork at the pinned revision, so inspect `jj --no-pager -R geth/upstream diff --git` before repeating the setup.

- **Upstream suite only** — With just the official patch applied, rerun the last `measure.py` command.
- **Both suites** — If the only changes are from the patch, undo it with `patch -d geth/upstream -R -p1 < geth/official-runtime.patch` and repeat the sequence.
- **Other local edits** — Leave the checkout intact. From the benchmark repository root, run `jj --no-pager workspace add -r @ ../geth-bench-clean`. Run the sequence in that new workspace.

## Stateful node integration

The reproducible full-node stateful integration for upstream `ethereum/go-ethereum` v1.17.11 (`8f1cb1550562e2066276b9b815af025758e03926`) lives under [stateful/](stateful/README.md) with shared C/ABI runtime files in [../go-stateful/](../go-stateful/README.md). It embeds the shared stateful EVMC v12 library ([../evmc/stateful/](../evmc/stateful/README.md)) with batched write-back, pooled 128 MiB deep-call workers, full `StateDB` journaling, rollback, and EIP-7702 delegation.

