# Besu with Guillotine

[Besu 26.11.3](https://github.com/besu-eth/besu/tree/88978bb4849f97fc0413636d243bbbe0b90c47f1) accepts an EVM instance in its embeddable `MessageCallProcessor`. [GuillotineEvm.java](GuillotineEvm.java) subclasses `EVM` and overrides `runToHalt` for the shared Osaka arithmetic loop. Java's Foreign Function and Memory API invokes the Guillotine EVMC library in-process. Besu still creates the frame, manages gas and world state, and completes the call. The example uses the embeddable processor with an in-memory world and provides no node command-line or plugin integration. [Besu plugin services](https://docs.besu-eth.org/plugins/services)

The demonstration admits an untraced, top-level call from PC 0 with the shared loop bytecode, one calldata word and sufficient gas. Other frame shapes run on Besu. The adapter supplies no EVMC state callbacks. [Besu MessageCallProcessor](https://github.com/besu-eth/besu/blob/88978bb4849f97fc0413636d243bbbe0b90c47f1/evm/src/main/java/org/hyperledger/besu/evm/processor/MessageCallProcessor.java)

## Run

Use Linux x86-64, JDK 25, a C compiler and the pinned Guillotine EVMC release build. From the standalone repository root:

```sh
export GUILLOTINE_SOURCE=/absolute/path/to/guillotine
export GUILLOTINE_EVMC_LIB=/absolute/path/to/libguillotine_evmc.so
besu/run.sh --verify
besu/run.sh
```

The script checks the official Besu distribution checksum. Set `BESU_HOME` to reuse an installed copy of that release.

## Historical synthetic benchmark

Both variants use a warmed message processor and create a fresh frame for each call. The stock baseline enables Besu's optimized opcodes and EVM v2. Guillotine uses ReleaseFast EVMC with fusion and one retained dispatch cache. This EVMC build has a fixed Tier 0 policy and native JIT is off. The benchmark checks that every replacement sample actually used Guillotine, and verifies output word 1065, 38,935 execution gas, unchanged account state and zero logs or refund in both variants. The harness alternates engine order over 15 paired batches of 2,000 calls after 20 warmup batches per engine.

Linux x86-64, AMD EPYC 7443P, CPU 38, Java 25.0.5.1. Median of batch
times divided by the number of calls in each batch.

| Workload | Besu v2 | Guillotine | Speedup |
| --- | ---: | ---: | ---: |
| Osaka add loop × 1,024 | 54.34 µs/call | 10.08 µs/call | 5.39× |

[Raw samples and build identity](results.log)
