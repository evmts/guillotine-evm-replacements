# EthereumJS

The example injects an EVM into `createVM({ evm })` using the public VM option
in EthereumJS 10.2.0. It replaces `runInterpreter` for two allowlisted Osaka
bytecode fixtures. EthereumJS keeps the message envelope, state manager, and
journal. Guillotine runs the bytecode on a persistent native handle through
the maintained TypeScript SDK and Bun FFI. [EthereumJS upstream](https://github.com/ethereumjs/ethereumjs-monorepo)

The SDK's C ABI call includes transaction gas. The adapter forwards that extra
gas allowance to Guillotine. For each native call it checks success, the absence
of logs and the gas used by the frame. It returns the output bytes to EthereumJS.
The fixtures spend enough execution gas
to stay above Osaka's calldata floor. The replacement covers these untraced,
zero-value calls with no state opcodes, precompiles, or nested calls.

[The benchmark](benchmark.mjs) compares output and frame gas with the fixture
before warm-up, on the last call of each timed batch and once after all batches.
It also checks that the three engines finish each workload with the same
EthereumJS state root. Warm-up results and intermediate calls in a batch
are not checked for output equality. `bun run check` skips the timed batches.

## Reproduce

Build pinned Guillotine as described in the [benchmark method](../METHOD.md).
From this directory, using Bun 1.4.2, run the following commands.

```sh
export GUILLOTINE_SRC_DIR=/absolute/path/to/guillotine-src
export GUILLOTINE_LIB_PATH="$GUILLOTINE_SRC_DIR/zig-out/lib/libguillotine_ffi.so"
bun install --frozen-lockfile --ignore-scripts
sh prepare.sh
bun run check
bun run bench > samples.json
python3 ../scripts/summarize.py ethereumjs > summary.json
```

## Results

Median of 12 rotated batches of 1,000 `vm.evm.runCall` calls after 1,000
warm-up calls per variant. Single pinned logical CPU 42 on AMD EPYC 7443P,
Ubuntu 24.04.5, Bun 1.4.2, December 11, 2026. Timing includes EthereumJS host
work, Bun FFI and the extra native C ABI call envelope. For the checked calls, all
variants returned the expected word and used the expected frame gas. Each
workload ended at the same state root across variants.
Both Tier 2 runs recorded 13,001 native frames with zero compile failures.

| Osaka workload | EthereumJS | Guillotine fused Tier 1 | Guillotine native Tier 2 | Speedup |
| --- | ---: | ---: | ---: | ---: |
| add-chain-64 | 248.26 µs | 194.22 µs | 190.29 µs | 1.30× |
| add-loop-1024 | 3,678.21 µs | 283.40 µs | 263.18 µs | 13.98× |

The stock loop batches ranged from 2.39 to 4.18 ms per call on this shared
host. [Raw samples and counters](samples.json)

Guillotine library SHA-256 `d50b54f6f333711eca548f367171c2d8b3131a54295f986a708a8f0de23b83e1`.
