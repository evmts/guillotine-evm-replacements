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

[Geth fork](https://github.com/roninjin10/go-ethereum-guillotine/tree/dda80f11f66d0ad3437454bd90863ab6aca6e829) · [Foundry fork](https://github.com/roninjin10/foundry/tree/555d17060b27f905e6c07a512be86889c6696f23) · [Erigon fork](https://github.com/evmts/erigon/tree/2c36b4da4254ea52d47878e9a9edad7e98abf5dd) · [ethrex fork](https://github.com/evmts/ethrex/tree/d2773095a552db559c447dea387f3b7611cbdb41)
