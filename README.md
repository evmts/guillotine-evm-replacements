# Guillotine EVM replacements

Runnable examples and paired measurements. Read the [benchmark method](METHOD.md).

| Client | Workload | Mode | Baseline | Guillotine | Speedup |
| --- | --- | --- | ---: | ---: | ---: |
| [Reth](reth/README.md) | Osaka ALU loop | warm frame, Tier 2 JIT | 13.63 µs/frame (evm2 TCO) | 1.95 µs/frame | 6.97× |
| [Reth](reth/README.md) | Osaka ALU loop | warm frame, fused Tier 1 | 13.67 µs/frame (evm2 TCO) | 7.49 µs/frame | 1.83× |
| [Geth](geth/README.md) | add-one | warm Osaka frame | 264.30 ns/call (Geth) | 1,794.00 ns/call | 0.15× |
| [Geth](geth/README.md) | add-loop-1024 | warm Osaka frame | 59.51 µs/call (Geth) | 9.53 µs/call | 6.24× |
| [Nethermind](nethermind/README.md) | add-loop-1024 | warm VM transaction frame | 22.82 µs/call (Nethermind) | 9.02 µs/call | 2.53× |
| [EthereumJS](ethereumjs/README.md) | add-chain-64 | warm, Guillotine Tier 2 | 248.26 µs/call (EthereumJS) | 190.29 µs/call | 1.30× |
| [EthereumJS](ethereumjs/README.md) | add-loop-1024 | warm, Guillotine Tier 2 | 3,678.21 µs/call (EthereumJS) | 263.18 µs/call | 13.98× |
| [Foundry](foundry/README.md) | forge test, 4,096 Osaka ALU calls | whole Forge invocation, Tier 2 JIT | 78.10 ms/invocation (evm2 TCO) | 29.69 ms/invocation | 2.63× |
| [Besu](besu/README.md) | add-loop-1024 | warm message call | 54.34 µs/call (Besu EVM v2) | 10.08 µs/call | 5.39× |
| [Erigon](erigon/README.md) | add-one | warm Osaka frame | 137.00 ns/call (Erigon) | 1,814.00 ns/call | 0.08× |
| [Erigon](erigon/README.md) | add-loop-1024 | warm Osaka frame | 33.14 µs/call (Erigon) | 10.18 µs/call | 3.25× |
| [Erigon](erigon/README.md) | loop3-100M | warm Osaka frame | 96.60 ms/call (Erigon) | 13.95 ms/call | 6.92× |
| [ethrex](ethrex/README.md) | add-chain-64 | warm, Guillotine Tier 1 | 2.23 µs/tx (LEVM) | 3.10 µs/tx | 0.72× |
| [ethrex](ethrex/README.md) | add-loop-1024 | warm, Guillotine Tier 2 | 41.30 µs/tx (LEVM) | 3.90 µs/tx | 10.59× |
| [evmone / EVMC](evmc/README.md) | add-one | warm, Guillotine EVMC | 84.17 ns/call (evmone Baseline) | 1,553.31 ns/call | 0.05× |
| [evmone / EVMC](evmc/README.md) | add-chain-64 | warm, Guillotine EVMC | 386.27 ns/call (evmone Baseline) | 1,740.24 ns/call | 0.22× |
| [evmone / EVMC](evmc/README.md) | add-loop-1024 | warm, Guillotine EVMC | 27.31 µs/call (evmone Baseline) | 8.12 µs/call | 3.36× |
| [Py-EVM](py-evm/README.md) | add-one | warm Prague bytecode | 38.14 µs/call (Py-EVM) | 17.12 µs/call | 2.23× |
| [Py-EVM](py-evm/README.md) | add-loop-1024 | warm Prague bytecode | 11,775.52 µs/call (Py-EVM) | 25.83 µs/call | 455.80× |

Compare timings within each row.

[Geth fork](https://github.com/roninjin10/go-ethereum-guillotine/tree/dda80f11f66d0ad3437454bd90863ab6aca6e829) · [Foundry fork](https://github.com/roninjin10/foundry/tree/555d17060b27f905e6c07a512be86889c6696f23) · [Erigon fork](https://github.com/evmts/erigon/tree/2c36b4da4254ea52d47878e9a9edad7e98abf5dd) · [ethrex fork](https://github.com/evmts/ethrex/tree/d2773095a552db559c447dea387f3b7611cbdb41)
