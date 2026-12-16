# Guillotine EVM replacements

Runnable integrations and paired upstream benchmark results. [Benchmark method](METHOD.md)

[Reth](reth/README.md) · [Geth](geth/README.md) · [Nethermind](nethermind/README.md) · [EthereumJS](ethereumjs/README.md) · [Foundry](foundry/README.md) · [Besu](besu/README.md) · [Erigon](erigon/README.md) · [ethrex](ethrex/README.md) · [ZEVM](zevm/README.md) · [evmone / EVMC](evmc/README.md) · [Py-EVM](py-evm/README.md)

| Client | Upstream workload | Mode | Baseline | Guillotine | Speedup |
| --- | --- | --- | ---: | ---: | ---: |
| [Geth](geth/README.md) | loop-100M | warm upstream runtime.Call (Cancun) | 136.22 ms/call (Geth) | 17.24 ms/call | 7.90× |
| [Geth](geth/README.md) | loop2-100M | warm upstream runtime.Call (Cancun) | 211.55 ms/call (Geth) | 12.28 ms/call | 17.23× |
| [Nethermind](nethermind/README.md) | Arithmetic | warm upstream frame (Osaka) | 2.89 ns/opcode (Nethermind) | 3.90 ns/opcode | 0.74× |
| [Nethermind](nethermind/README.md) | Bitwise | warm upstream frame (Osaka) | 2.48 ns/opcode (Nethermind) | 2.94 ns/opcode | 0.84× |
| [Nethermind](nethermind/README.md) | Stack | warm upstream frame (Osaka) | 2.17 ns/opcode (Nethermind) | 2.97 ns/opcode | 0.73× |
| [Besu](besu/README.md) | divadd | warm upstream message call (Istanbul) | 5,504.34 ms/call (Besu) | 252.52 ms/call | 21.80× |
| [Besu](besu/README.md) | divadd_unr100 | warm upstream message call (Istanbul) | 2,960.97 ms/call (Besu) | 211.35 ms/call | 14.01× |
| [Erigon](erigon/README.md) | loop-100M | warm upstream EVM.Call (Osaka) | 85.73 ms/call (Erigon) | 17.16 ms/call | 5.00× |
| [Erigon](erigon/README.md) | loop2-100M | warm upstream EVM.Call (Osaka) | 103.67 ms/call (Erigon) | 12.30 ms/call | 8.43× |
| [Erigon](erigon/README.md) | loop3-100M | warm upstream EVM.Call (Osaka) | 102.90 ms/call (Erigon) | 12.18 ms/call | 8.45× |
| [ZEVM](zevm/README.md) | fib_1000 | ZEVM upstream archive p50 | 35.04 µs/call (Guillotine Mini) | 14.23 µs/call | 2.46× |
| [ZEVM](zevm/README.md) | keccak_loop_128 | ZEVM upstream archive p50 | 59.44 µs/call (Guillotine Mini) | 28.88 µs/call | 2.06× |
| [ZEVM](zevm/README.md) | sload_sstore_64 | ZEVM upstream archive p50 | 53.31 µs/call (Guillotine Mini) | 8.76 µs/call | 6.09× |
| [ZEVM](zevm/README.md) | erc20_transfer | ZEVM upstream archive p50 | 6.87 ms/call (Guillotine Mini) | 4.90 ms/call | 1.40× |
| [ZEVM](zevm/README.md) | snailtracer | ZEVM upstream archive p50 | 31.40 ms/call (Guillotine Mini) | 22.83 ms/call | 1.38× |

Compare timings within each row.

## Stateful ethrex transactions

Stock LEVM and guillotine-ethrex ran the same synthetic transactions on ethrex v34.0.0 on an Apple M3 Max. Each sample covers 10,000 transactions. These timings exclude node I/O and consensus. [Method and samples](ethrex/stateful/results/m3-20261215/README.md)

Times are medians in ns/transaction. Speedup is the median of the twelve paired ratios.

| Workload | Stock LEVM | guillotine-ethrex | Speedup | Pairs won |
| --- | ---: | ---: | ---: | ---: |
| caught | 3,811.7 | 1,442.5 | 2.64× | 12/12 |
| deep | 8,626.2 | 2,788.6 | 3.09× | 12/12 |
| large | 1,192.8 | 781.8 | 1.54× | 12/12 |
| nested | 5,058.1 | 1,569.7 | 3.23× | 12/12 |
| return | 1,238.2 | 762.8 | 1.63× | 12/12 |
| revert | 1,494.4 | 444.6 | 3.36× | 12/12 |
| write | 1,678.4 | 514.0 | 3.27× | 12/12 |
| compute_storage_jit | 10,638.3 | 980.9 | 10.84× | 12/12 |
| dex_swap | 8,065.5 | 2,426.3 | 3.33× | 12/12 |
| erc20_transfer | 2,949.1 | 1,174.3 | 2.48× | 12/12 |
| multicall_8 | 8,820.5 | 2,683.5 | 3.30× | 12/12 |
| nested8_4slots | 11,196.7 | 3,094.2 | 3.63× | 12/12 |
| nested8_each_rw | 18,331.9 | 3,530.6 | 5.20× | 12/12 |
| precompile_and_state | 2,308.8 | 1,070.5 | 2.16× | 12/12 |

## Stateful Geth and Erigon calls

Each Apple M5 sample timed 10,000 in-memory calls. Times are medians in ns/call. Speedup is the median of eight paired stock-to-Guillotine ratios. [Method, build hashes and samples](go-stateful/results/m5-20261215/README.md)

| Client | Workload | Stock | Guillotine | Speedup | Pairs won |
| --- | --- | ---: | ---: | ---: | ---: |
| Geth | ERC20Transfer | 5,454.5 | 2,270.0 | 2.420× | 8/8 |
| Geth | Repeated16KiB | 4,905.5 | 1,696.5 | 2.865× | 8/8 |
| Geth | NestedStorageD2 | 5,332.0 | 3,108.0 | 1.715× | 8/8 |
| Geth | NestedStorageD4 | 6,268.0 | 4,325.5 | 1.437× | 8/8 |
| Geth | NestedStorageD8 | 9,718.5 | 7,809.5 | 1.230× | 8/8 |
| Geth | Nested16KiBD4 | 6,388.5 | 6,211.5 | 1.021× | 5/8 |
| Geth | MultiInitcodeCreate | 6,331.5 | 4,144.5 | 1.519× | 8/8 |
| Erigon | ERC20Transfer | 1,546.0 | 990.2 | 1.553× | 8/8 |
| Erigon | Repeated16KiB | 446.2 | 515.5 | 0.866× | 0/8 |
| Erigon | NestedStorageD2 | 1,565.0 | 1,446.5 | 1.093× | 8/8 |
| Erigon | NestedStorageD4 | 2,629.0 | 2,369.5 | 1.102× | 8/8 |
| Erigon | NestedStorageD8 | 5,342.5 | 4,188.0 | 1.286× | 8/8 |
| Erigon | Nested16KiBD4 | 2,621.5 | 2,483.5 | 1.055× | 8/8 |
| Erigon | MultiInitcodeCreate | 2,761.0 | 2,573.5 | 1.061× | 7/8 |

[Geth fork](https://github.com/roninjin10/go-ethereum-guillotine/tree/dda80f11f66d0ad3437454bd90863ab6aca6e829) · [Foundry fork](https://github.com/roninjin10/foundry/tree/555d17060b27f905e6c07a512be86889c6696f23) · [Erigon fork](https://github.com/evmts/erigon/tree/2c36b4da4254ea52d47878e9a9edad7e98abf5dd) · [ethrex fork](https://github.com/evmts/ethrex/tree/d2773095a552db559c447dea387f3b7611cbdb41)
