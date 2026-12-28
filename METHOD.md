# Benchmark method

Each pair uses a common client revision, execution boundary, workload, fork rules,
inputs, state, warm-up policy, and machine. The client README identifies the
timed boundary and the parity checks. Reported speedup is baseline duration
divided by Guillotine duration. A value below 1× means Guillotine took longer.

Use the upstream benchmark suite where the integration can exercise the same
workload on both engines. The shared [Osaka fixtures](fixtures/osaka.json)
provide an additional stateless call comparison. Each fixture reads a 32-byte
calldata word, adds a fixed value, and returns a 32-byte word. Its gas figures
cover execution only. Transaction, test-suite, message-call, and EVMC ABI timings
include different host work, so compare numbers within each row.

Build both variants in release mode with gas checks enabled. Reset state the
same way across variants and document how caches are warmed. Measure cold and warmed cases
independently when both are available. Where the interface permits tier
selection, retain raw results for the fused interpreter and native JIT and
require native-frame counters before labeling a run JIT. The pinned EVMC plug-in
keeps the cold tier enabled and the JIT disabled. The benchmark adapters can
check those settings through EVMC and enable fusion.

To reproduce the native build used by the shared examples, use Zig 0.17.1, a
stable Rust toolchain and a C compiler. The source pin is
[`50df26d6f4bb2dac581a9971fbc1f05ba9726287`](https://github.com/evmts/guillotine/tree/50df26d6f4bb2dac581a9971fbc1f05ba9726287).
Use a repository checkout to include the SDK headers needed by the EVMC adapters.

```sh
jj git clone --branch main https://github.com/evmts/guillotine.git guillotine-src
jj -R guillotine-src new 50df26d6f4bb2dac581a9971fbc1f05ba9726287
# From the root of guillotine-src
zig build evmc shared napi -Doptimize=ReleaseFast -Dstrip=true
```

Run the commands in each example directory to verify and measure it. Each
`upstream-summary.json` feeds the root table. Keep the raw samples and parity
checks linked from the corresponding client README. Rebuild the index from the
repository root.

```sh
python3 scripts/render-readme.py > README.md
```

The forks and commit IDs are recorded in [forks.json](forks.json). To populate
their `upstream/` paths with Jujutsu, run `python3 scripts/checkout-forks.py`.
Pass a client name to fetch just that fork.

The six actively maintained L1 execution clients listed by Ethereum.org define
the L1 comparison set. The repository also includes EthereumJS, Foundry,
Py-EVM, and a standalone EVMC host. [Ethereum execution clients](https://ethereum.org/developers/docs/nodes-and-clients/#execution-clients)

## Frozen Osaka mainnet replay

Use Python 3.9 or later. Run this once on the replay machine before launching
the clients, then repeat with each completed result directory appended.

```sh
python3 scripts/check_expb.py chronology-v2/prior-26607930-26608029 \
  expb-26608029-1000 ref/1000 stock-run guillotine-run
```

The input directories contain the unmodified `payloads.jsonl` and `fcus.jsonl`
from the mainnet replay using NethermindEth/execution-payloads-benchmarks
revision `880f4dc7523224b011a8d5526b0cc77d259bde94`. The reference and each
result directory contain `canonical.jsonl` and `receipts.jsonl` in the Reth
and ZEVM export format. Each receipt row contains block height, transaction
count and the SHA-256 digest of the normalized RPC receipts for that block.

The checker pins the files for training blocks 26,607,930–26,608,029 and
scoring blocks 26,608,030–26,609,029 plus the reference records. It checks
chain continuity across both ranges, signed transaction disjointness, and
every scored header and receipt record. A partial run fails. A passing
record comparison still requires separate evidence of client dispatch,
absence of fallback, profile provenance, matched cold starts and timing.

### Linux host diagnostics

Wrap the replay driver with the same sampler on both arms. Use a new report
path for each run and keep the official timing boundaries inside the driver.

```sh
python3 scripts/replay_pressure.py stock-01.json ./run-stock.sh
python3 scripts/replay_pressure.py guillotine-01.json ./run-guillotine.sh
```

The report contains host-wide Linux counters sampled at the start, roughly
once a second, and at exit. The last line of stdout summarizes that interval.
Inspect individual CPU busy percentages alongside I/O wait and steal, the
physical NVMe devices’ throughput and mean operation latency, available
memory, swap activity, and Linux pressure stall percentages where available.
Do not add partition or RAID counters to physical drive totals. Other jobs
also contribute to these counters. Repeat on an idle host before attributing
a slowdown to a client. A failed driver still produces a diagnostic report
and exits nonzero. Never use sampler wall time as the payload score.

## Checking the tables

The [index test](scripts/test_render_readme.py) runs the renderer and compares its output byte for byte with the root README. The [Go](scripts/test_go_results.py) and [Ethrex](scripts/test_ethrex_results.py) tests reject missing rows and nonfinite times. The [sequence tests](scripts/test_witness_results.py) check both prelude costs. These checks use recorded samples. To measure performance again, run the individual client workloads.

```sh
python3 -B -m unittest scripts.test_go_results scripts.test_ethrex_results scripts.test_witness_results scripts.test_render_readme
```

Update the affected pages in the same change as a [linked test](.smithers/doc-tests.json). [Smithers dependency checks](https://github.com/smithersai/action/blob/201f5da6e2334d60b13ad220f33c391a5403cbab/docs/impact.md)
