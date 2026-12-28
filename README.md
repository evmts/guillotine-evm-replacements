# Guillotine EVM replacements

Runnable integrations and paired upstream benchmark results. [Benchmark method](METHOD.md) · [Check the tables](METHOD.md#checking-the-tables)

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

## Mainnet witness replay

Stateless execution and validation in milliseconds. Each row compares stock with Guillotine on the same host. The five lighter blocks are summed within each round. Speedup is the median of 12 paired ratios. [Samples, block selection and limits](results/mainnet-witness-20261216/README.md)

| Client | Workload | Stock | Guillotine | Speedup | Pairs won |
| --- | --- | ---: | ---: | ---: | ---: |
| Geth (M3 Max) | Five lighter blocks | 14.316 | 14.768 | 0.980× | 4/12 |
| Geth (M3 Max) | Heavy block | 76.857 | 73.073 | 1.059× | 11/12 |
| Geth (M3 Max) | Heavy block with warmup | 100.672 | 100.189 | 1.003× | 9/12 |
| ethrex (M5) | Five lighter blocks | 5.107 | 5.336 | 0.958× | 0/12 |
| ethrex (M5) | Heavy block | 39.943 | 37.786 | 1.055× | 12/12 |
| ethrex (M5) | Heavy block with warmup | 49.575 | 50.482 | 0.977× | 1/12 |

### Three consecutive blocks after different warmups

Blocks 26,608,787–789 on the same Apple M3 Max. The two time columns show median milliseconds for the three blocks. The last column includes warmup in both sides of the speedup ratio. [Timing boundaries, coverage and samples](results/mainnet-sequence-20261216/README.md)

| Client | Warmup blocks | Stock | Guillotine | Speedup | Pairs won | Speedup with warmup |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Geth | 1 | 84.230 | 85.041 | 0.996× | 9/24 | 0.961× |
| Geth | 8 | 80.945 | 80.823 | 1.004× | 14/24 | 0.999× |
| ethrex | 1 | 59.712 | 63.478 | 0.943× | 0/24 | 0.894× |
| ethrex | 8 | 59.028 | 61.597 | 0.964× | 1/24 | 0.998× |

## Shared witness engine on Linux

On the EPYC 7443P, Guillotine lost to ethrex on 815 transactions. Geth was inconclusive. Guillotine beat both defaults on the 513-transaction mix, driven by a single 53-transaction block. Neither client showed a clear win when the other 460 transactions ran separately. Negative changes mean less elapsed time. These replays exclude full-node persistence.

| Reference | Scored transactions | Paired change | 95% interval | Wins | Including warmup |
| --- | ---: | ---: | ---: | ---: | ---: |
| Geth | 815 | +1.70% | -1.25 to +3.59% | 4/12 | +2.17% |
| Geth, same hashing | 815 | +2.57% | -0.83 to +5.74% | 3/12 | +2.87% |
| ethrex | 815 | +1.90% | +1.03 to +2.38% | 0/12 | +2.76% |
| Geth | 513 | -2.26% | -3.27 to -0.08% | 9/12 | -1.73% |
| Geth, same hashing | 513 | -2.00% | -4.71 to +2.84% | 7/12 | -1.35% |
| ethrex | 513 | -6.65% | -7.71 to -5.64% | 12/12 | -5.44% |
| Geth | 460 | -0.97% | -3.91 to +7.62% | 6/12 | +0.17% |
| Geth, same hashing | 460 | +2.53% | -0.64 to +4.96% | 3/12 | +3.34% |
| ethrex | 460 | +1.04% | -0.19 to +1.58% | 4/12 | +3.07% |

[Linux process records, controls and exclusions](results/epyc-witness-20261217/README.md)

[Follow-up with deferred ethrex jump maps and unchanged controls](results/epyc-deferred-20261217/README.md)

[Preparing interpreter blocks later in Geth and ethrex](results/epyc-admission-20261217/README.md)

### Two light blocks on Apple silicon

Each process validates one new mainnet block after the same 33-transaction warmup. These blocks make no point verification calls. Negative means less time for Guillotine.

#### M3 Max

| Height | Client | Control | Base ms | Guillotine ms | Change (95% interval) | Wins | With warmup | Wall |
|---:|---|---|---:|---:|---:|---:|---:|---:|
| 26,608,745 | Geth | Original | 11.975 | 11.613 | -2.50% (-3.99 to -1.26%) | 19/24 | +15.44% | +9.58% |
| 26,608,745 | ethrex | Original | 5.928 | 5.976 | +1.22% (-0.79 to +2.16%) | 9/24 | +35.01% | +12.00% |
| 26,609,014 | Geth | Original | 14.848 | 14.055 | -6.85% (-9.41 to -4.94%) | 22/24 | +8.34% | +3.59% |
| 26,609,014 | ethrex | Original | 7.309 | 7.290 | +0.12% (-0.37 to +1.12%) | 12/24 | +29.17% | +11.72% |

#### M5

| Height | Client | Control | Base ms | Guillotine ms | Change (95% interval) | Wins | With warmup | Wall |
|---:|---|---|---:|---:|---:|---:|---:|---:|
| 26,608,745 | Geth | Original | 9.058 | 8.975 | -1.82% (-3.51 to +3.08%) | 13/24 | +10.03% | +5.50% |
| 26,608,745 | ethrex | Original | 4.666 | 4.163 | -3.05% (-9.68 to +2.67%) | 14/24 | +19.62% | +7.27% |
| 26,609,014 | Geth | Original | 12.776 | 11.266 | -6.49% (-13.60 to -4.02%) | 20/24 | +3.24% | +4.21% |
| 26,609,014 | ethrex | Original | 5.975 | 6.077 | +0.65% (-4.57 to +13.97%) | 12/24 | +24.47% | +13.48% |

[Selection, additional controls and raw launches](results/light-replay-20261217/README.md)

### Geth and ethrex with the same point verifier

Both EVMs use the same standalone Voltaire verifier. These ten-block mainnet witness replays include one cold proof. The change includes Guillotine’s code sharing. Negative values mean less time. Each process has a separate 33-transaction warmup.

| Host | Client | Default VM ms | Guillotine ms | Change (95% interval) | Wins | Process wall |
|---|---|---:|---:|---:|---:|---:|
| Apple M5 | Geth | 328.07 | 299.87 | -8.66% (-9.69 to -8.17%) | 10/10 | -6.49% |
| Apple M5 | ethrex | 175.54 | 165.98 | -5.13% (-7.13 to -4.17%) | 10/10 | -2.29% |
| Apple M3 Max | Geth | 552.38 | 506.12 | -8.47% (-8.99 to -7.78%) | 10/10 | -6.79% |
| Apple M3 Max | ethrex | 311.93 | 292.00 | -6.60% (-7.78 to -5.38%) | 10/10 | -2.59% |

[Original defaults, verifier effects and raw observations](results/point-evaluation-20261217/README.md)

### Current witness adapter and client defaults

Ten mainnet blocks after a separate 33-transaction warmup. Both clients use the same bca6022b adapter. Validation includes first use of KZG. Changes are medians of 12 paired elapsed-time differences. Negative means faster.

| Host | Client | Default ms | Current ms | Change (95% interval) | Wins | Process wall |
|---|---|---:|---:|---:|---:|---:|
| Apple M3 Max | Geth | 2709.15 | 2663.30 | -1.57% (-1.74 to -1.46%) | 12/12 | -1.46% |
| Apple M3 Max | ethrex | 2745.10 | 2719.01 | -0.93% (-1.47 to -0.67%) | 11/12 | -0.68% |
| Apple M5 | Geth | 1514.80 | 1479.96 | -2.16% (-4.39 to -0.44%) | 9/12 | -1.71% |
| Apple M5 | ethrex | 1472.70 | 1477.14 | +0.36% (-0.95 to +1.58%) | 5/12 | +0.77% |

[Previous engine, order effects and raw observations](results/apple-engine-20261217/README.md)

## Common engine on Apple M3 Max with a separate warmup

The ten-block comparison uses each client's own default. The second Geth control changes only witness-code hashing. Negative changes mean less elapsed time. The 33 warmup and 1,579 scored transactions were disjoint from both training sets. Block 26,608,601 consumed over 80% of each default's validation time. The small ethrex advantage disappeared on process wall time. These development blocks have appeared in earlier studies.

| Reference | Transactions | Control ms | Guillotine ms | Change (95% interval) | Wins | Including warmup | Process wall |
|---|---:|---:|---:|---:|---:|---:|---:|
| Geth | 1,579 | 2711.51 | 2661.72 | -1.89% (-2.16 to -1.77%) | 12/12 | -1.77% | -1.71% |
| Geth, same hashing | 1,579 | 2690.31 | 2661.72 | -1.12% (-1.29 to -0.70%) | 12/12 | -1.02% | -0.88% |
| ethrex | 1,579 | 2737.61 | 2723.68 | -0.33% (-0.75 to -0.07%) | 9/12 | -0.22% | +0.12% |

[Workload sensitivity, timing boundaries and raw observations](results/m3-witness-20261217/README.md)

## Shared witness engine on M3 Max

Geth used the default EVM with the same Keccak provider as Guillotine. ethrex used its default implementation. Negative changes mean less time. The 57-transaction warmup overlaps an earlier training window. Scored transactions are separate.

| Host | Scored transactions | Paired change | Wins | Including warmup |
| --- | ---: | ---: | ---: | ---: |
| Geth | 815 | -3.93% | 24/24 | -3.22% |
| ethrex | 815 | -4.12% | 24/24 | -2.14% |
| Geth | 513 | -5.01% | 23/24 | -3.58% |
| ethrex | 513 | -11.68% | 24/24 | -8.63% |

[Replay details and controls](results/owned-code-20261217/README.md) · [Build the opt-in drivers](evmc/stateful/witness/README.md)

### Reusing verified contract code in witness replay

These experimental Geth and ethrex adapters reuse work from witness preparation. The table compares each with its host’s default EVM on the M3 Max. The Geth clock includes database construction with the same Keccak implementation on both sides. The ethrex clock covers stateless validation. [815-transaction follow-up](results/witness-code-20261217/README.md) · [Earlier comparisons](results/witness-code-20261216/README.md)

| Client | Scored blocks | Warmup | Stock ms | Prototype ms | Paired time change | Wins | With warmup |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Geth | 26,608,672–674 | 1 | 267.350 | 257.603 | -3.54% | 23/24 | -2.99% |
| ethrex | 26,608,672–674 | 1 | 148.245 | 143.085 | -3.59% | 24/24 | -1.63% |
| Geth | 26,608,787–789 | 1 | 113.195 | 109.319 | -3.70% | 28/30 | -2.01% |
| Geth | 26,600,107 | 1 | 94.512 | 87.514 | -7.46% | 29/30 | -4.56% |
| Geth | 26,608,787–789 | 8 | 112.557 | 105.836 | -6.41% | 17/18 | -0.66% |
| ethrex | 26,608,787–789 | 1 | 59.262 | 58.086 | -2.08% | 27/30 | +1.84% |
| ethrex | 26,600,107 | 1 | 69.234 | 56.234 | -18.77% | 30/30 | -11.85% |
| ethrex | 26,608,787–789 | 8 | 58.972 | 57.203 | -2.88% | 15/18 | -0.54% |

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

Apple M3 Max, 30,000 timed in-memory calls per sample. Times are medians in ns/call. Speedup uses all 12 paired ratios. Stock alternated between two adapter builds. The last column uses only the six pairs where both engines ran the same binary. [Method and samples](go-stateful/results/m3-max-20261216/README.md) · [Earlier M5 run](go-stateful/results/m5-20261215/README.md)

| Client | Workload | Stock | Guillotine | Speedup | Pairs won | Same binary |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| Geth | ERC20Transfer | 8,872.5 | 3,811.0 | 2.3234× | 12/12 | 2.3063× |
| Geth | Repeated16KiB | 7,042.0 | 2,341.5 | 3.0031× | 12/12 | 2.9869× |
| Geth | NestedStorageD2 | 7,841.5 | 4,998.5 | 1.5682× | 12/12 | 1.5450× |
| Geth | NestedStorageD4 | 9,972.0 | 7,172.5 | 1.3873× | 12/12 | 1.3815× |
| Geth | NestedStorageD8 | 15,620.5 | 12,550.0 | 1.2557× | 12/12 | 1.2557× |
| Geth | Nested16KiBD4 | 9,971.5 | 7,439.5 | 1.3344× | 12/12 | 1.3380× |
| Geth | MultiInitcodeCreate | 9,991.0 | 6,374.0 | 1.5722× | 12/12 | 1.5749× |
| Erigon | ERC20Transfer | 2,781.0 | 1,501.5 | 1.8510× | 12/12 | 1.8494× |
| Erigon | Repeated16KiB | 771.1 | 767.2 | 1.0068× | 8/12 | 1.0068× |
| Erigon | NestedStorageD2 | 2,935.5 | 1,899.0 | 1.5368× | 12/12 | 1.5368× |
| Erigon | NestedStorageD4 | 4,435.5 | 3,264.5 | 1.3517× | 12/12 | 1.3423× |
| Erigon | NestedStorageD8 | 9,517.0 | 5,667.0 | 1.6899× | 12/12 | 1.6986× |
| Erigon | Nested16KiBD4 | 4,500.5 | 3,473.0 | 1.2995× | 12/12 | 1.2881× |
| Erigon | MultiInitcodeCreate | 5,454.0 | 4,759.5 | 1.1471× | 12/12 | 1.1493× |

## Nethermind hosted JIT on Apple M5

Warmed pure opcode chains, December 16, 2026. Each ratio divides stock time per opcode by Guillotine time. The second pair reverses process order. [Raw results and scope](nethermind/upstream/results/m5-20261216)

| Chain | Stock first | Guillotine first |
| --- | ---: | ---: |
| Arithmetic | 21.77× | 21.97× |
| Bitwise | 44.94× | 46.08× |
| Stack | 27.15× | 24.25× |

[Geth fork](https://github.com/roninjin10/go-ethereum-guillotine/tree/dda80f11f66d0ad3437454bd90863ab6aca6e829) · [Foundry fork](https://github.com/roninjin10/foundry/tree/555d17060b27f905e6c07a512be86889c6696f23) · [Erigon fork](https://github.com/evmts/erigon/tree/2c36b4da4254ea52d47878e9a9edad7e98abf5dd) · [ethrex fork](https://github.com/evmts/ethrex/tree/d2773095a552db559c447dea387f3b7611cbdb41)
