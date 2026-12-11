# Besu with Guillotine

## Upstream benchmark

The primary comparison runs the two cases in Besu 26.11.3's `bench-loop.sh`: `divadd` and `divadd_unr100`. It uses the upstream script, Istanbul genesis, calldata, gas limits and repeat counts. The runner loads the matching official Besu distribution and changes one dispatch call in a local classpath overlay. Both engines use Besu's original message processing and report the CLI's gas, return data, state root, fork and final timed iteration. [Upstream fixture script](https://github.com/besu-eth/besu/blob/88978bb4849f97fc0413636d243bbbe0b90c47f1/ethereum/evmtool/src/test/benchmarks/bench-loop.sh)

The [Guillotine adapter](upstream/GuillotineToolFrames.java) admits the two exact, untraced, top-level fixture calls. It uses the EVMC Istanbul revision and checks that all 11 bytecode frames execute natively for each invocation of the upstream script. The paired runner checks success, fork, state root, gas and return bytes. Guillotine uses the ReleaseFast EVMC build with fusion enabled and the EVMC plugin’s fixed tier settings.

Median of three alternating pairs on an AMD Ryzen 5 PRO 3600 running Ubuntu 24.04 and Temurin 25.0.5.1. Both backends had access to the same six physical cores. Each sample is the last timed iteration reported by the upstream CLI. [Raw samples and parity receipts](upstream-results.json)

| Upstream case | Besu | Guillotine | Speedup |
| --- | ---: | ---: | ---: |
| `divadd` | 5,504.34 ms/call | 252.52 ms/call | 21.80× |
| `divadd_unr100` | 2,960.97 ms/call | 211.35 ms/call | 14.01× |

With both backends pinned to logical CPU 2, the same cases measured 19.65× and 12.98×. [Single-core samples](upstream-single-core.json)

## Run

Use Linux x86-64, JDK 25, Python 3, a C compiler and the [pinned Guillotine build](../METHOD.md). From the repository root:

```sh
export GUILLOTINE_SOURCE=/absolute/path/to/guillotine
export GUILLOTINE_EVMC_LIB=/absolute/path/to/libguillotine_evmc.so
besu/upstream/run.sh --verify
taskset -c 0-5 besu/upstream/run.sh
```

The runner alternates the order of the two engines across three pairs. Each arm invokes the original script and uses its last-iteration timing. Set `BESU_HOME` to reuse the pinned distribution. The earlier shared arithmetic benchmark and its raw samples are kept as a [secondary synthetic example](SYNTHETIC.md).
