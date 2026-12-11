# Geth

The fork adds an opt-in `vm.Config.OsakaFrameExecutor` to Geth v1.17.11. The benchmark enters `vm.EVM.Run` in both modes. Stock Geth dispatches through its interpreter, and Guillotine dispatches through the EVMC v12 adapter. The adapter accepts registered bytecode that uses stack, calldata, memory, arithmetic and control flow. Its scope is untraced Osaka frames without state access, precompiles, nested calls or block context opcodes.

- [Geth fork and example](https://github.com/roninjin10/go-ethereum-guillotine/blob/dda80f11f66d0ad3437454bd90863ab6aca6e829/core/vm/guillotine_bench_test.go)
- [Upstream v1.17.11](https://github.com/ethereum/go-ethereum/tree/8f1cb1550562e2066276b9b815af025758e03926)

## Results

Median warm frame latency from nine alternating pairs, with `GOMAXPROCS=1` and affinity to logical CPU 36 on a shared Linux AMD EPYC 7443P host. The timed path includes frame execution, gas accounting and result handling. Guillotine uses fusion with the stock EVMC cold tier and fixed JIT-off setting. [Raw samples and parity log](results.json)

| Workload | Geth | Guillotine | Speedup |
| --- | ---: | ---: | ---: |
| `add-one` | 264.3 ns/call | 1,794.0 ns/call | 0.15× |
| `add-loop-1024` | 59,509.0 ns/call | 9,530.0 ns/call | 6.24× |

Guillotine took 6.8× as long as Geth for `add-one`. Both variants returned 42 at 24 gas and 1,065 at 38,935 gas. The parity test also covers REVERT and out-of-gas.

The Guillotine library was built with Zig 0.17.1 and `zig build evmc shared napi -Doptimize=ReleaseFast -Dstrip=true -j6`. [Guillotine source pin](https://github.com/evmts/guillotine/tree/50df26d6f4bb2dac581a9971fbc1f05ba9726287)

## Reproduce

Use Go 1.26.8, a C compiler, Python 3.11 or later, and the Guillotine EVMC library built with Zig 0.17.1 and `-Doptimize=ReleaseFast`.

Run from the benchmark repository root. Set `GUILLOTINE_EVMC_LIB` to the absolute path of the Guillotine shared library.

```sh
python3 scripts/checkout-forks.py geth
python3 geth/measure.py geth geth/upstream \
  --library "$GUILLOTINE_EVMC_LIB" --out /tmp/geth-results.json
```

Add `--cpu <logical-cpu>` on Linux to pin both backends to the same core. The script runs the Go parity example before collecting samples.
