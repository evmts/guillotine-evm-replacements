# One Guillotine library for Geth and ethrex

On an M3 Max the [opt-in adapters](../../evmc/stateful/witness/README.md) beat each host’s default EVM on both witness workloads. Including warmup, the smaller gains were 3.22% in Geth and 2.14% in ethrex. Both clients loaded the same library. The ordinary adapters still have their previous behavior.

The [Linux follow-up](../epyc-witness-20261217/README.md) separates Geth’s default hashing from the matched hash control used here. It also replaces the 57-transaction warmup, which overlapped one historical training set. The scored inputs were disjoint from both training sets.

These are stateless witness validations on one machine. The two hosts time different work. Compare engines within a host. A full-node ranking requires a separate test covering state access, import, fork choice and persistence.

## Results

Negative values mean less time for Guillotine. The first two times are medians in milliseconds. Changes are medians of the 24 paired ratios, so they can differ from the ratio of medians.

| Client | Transactions | Default | Shared | Scored change | 95% interval | Wins | With warmup | Process wall |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| Geth | 815 | 265.36 | 254.44 | −3.93% | −4.98 to −3.45% | 24/24 | −3.22% | −2.57% |
| ethrex | 815 | 148.43 | 142.43 | −4.12% | −4.58 to −3.51% | 24/24 | −2.14% | −0.47% |
| Geth | 513 | 206.31 | 194.91 | −5.01% | −6.17 to −3.73% | 23/24 | −3.58% | −2.82% |
| ethrex | 513 | 128.33 | 113.51 | −11.68% | −11.84 to −11.29% | 24/24 | −8.63% | −4.97% |

**The heavy block changes the picture.** In the mixed sample, block 26,600,107 accounts for 53 transactions and 6,375 of the 8,172 scored frames. On this block Geth saved 6.97% and ethrex saved 19.01%. On the 460 subsequent transactions Geth saved 3.38% and ethrex saved 3.06%. The latter transactions ran in the same process after the heavy block.

## What the controls show

The VM computes Keccak at witness construction. Geth uses copied bytes with exact equality checks. Rust hands the VM a strong reference to the immutable final execution allocation. Padding is excluded from the digest. The engine releases the owner at block end. Neither path accepts a caller-provided digest. Each hit is a scope lookup, which can replace a normal VM cache hit as well as a full hash.

| 815 transactions | Ordinary adapter vs stock | Shared vs ordinary adapter | Additional control | Shared vs control |
|---|---:|---:|---|---:|
| Geth | −0.08% | −4.12% | Same engine, no sharing | −3.85% |
| ethrex | +6.41% | −9.88% | Same engine, copy and compare | −2.46% |

Geth used the same Keccak implementation for witness code in every arm. Stock and ordinary Geth used a standalone hash provider. The separate arm used the new VM with sharing disabled. Stock ethrex used its native implementation. The ordinary ethrex arm used the original adapter. The copy and retained arms used the same new driver. The additional ethrex comparison isolates the change in ownership, including the cost of retaining and releasing each reference.

The ordinary adapter on the 513-transaction sample saved 1.09% in Geth and 1.70% in ethrex. With warmup it took 0.67% and 2.17% longer, respectively. The new adapters kept their advantage including warmup.

## Inputs, checks and timing

- Every process first validated 57 transactions at height 26,599,538. The [sequence](sequence.jsonl) scored 26,608,672–674. The [mixed run](mixed.jsonl) scored 26,600,107 and then 26,608,787–789. Each block has its own parent witness. The mixed sample skips heights. The [sequence inputs](../witness-code-20261217/inputs.json) and [mixed inputs](../mainnet-sequence-20261216/inputs.json) include block identities, roots, per-kind frame counts and SHA-256 hashes.
- All 1,328 scored signed transactions were distinct and disjoint from the warmup and development heights 26,607,954 and 26,608,018. No training payloads were loaded. These blocks have appeared in prior experiments. The two workloads test repeatability and sensitivity to block mix.
- Validation checked block identity, state and receipts commitments, gas and transaction counts. Geth ran ValidateState. The ethrex guest checked receipts, logs bloom, gas and final state against the header. The logged roots are header values after validation. The run rejected coverage mismatches, failures, unaccounted frames and unexpected output. Guillotine’s own interpreter is an allowed execution tier. No fallback to the stock engine was accepted.
- The logs include 19 qualification and 336 timed processes. The verification arms independently recomputed the witness hashes and every scope hit. Each timed sharing arm reported per-block preparation and hit counts. Geth's native and interpreted mix and cache hits can vary by run. The checks require complete frame coverage and correct results.
- Geth’s Whole clock includes witness database construction, processing, validation and teardown. The ethrex clock covers stateless validation including the ownership scope, after input decoding. The process wall clock also includes launch, reading files and exit. In particular, the 815-transaction ethrex process wall change was only −0.47% with a 95% interval of −0.91% to −0.23%.
- Each host ran all 24 permutations of its four arms once in the sequence. In the mixed run each permutation of the three arms ran four times. Client and arm orders were shuffled, and processes ran serially. Bootstrap intervals use 10,000 resamples, preserving the two order strata of 12 pairs each. Intervals describe run variability on these fixed inputs.

## Reproduce the audit

Use the [source and build procedure](../../evmc/stateful/witness/README.md) at [1b8eddc](https://github.com/evmts/guillotine-evm-replacements/commit/1b8eddc005909c826eac222b33164d6ade80d8e6). [Build hashes and run manifests](builds.json) identify the binaries and logs. The measured VM reused the [checked Rust archives](../witness-code-20261216/source/static.sha) for the parent build and compiled Voltaire’s dependency offline. The C bridge object used macOS SDK 26.5 with a 26.0 deployment target. The linked ethrex driver used SDK 15.4 and target 15.0. The ordinary engine, stock ethrex and ordinary ethrex executables are unchanged from the earlier sequence.

From the repository root, the audit validates recorded outputs and exact run order and prints changes, wins and confidence intervals. A new live replay also needs the original witness and block files.

```sh
python3 scripts/owned_witness.py
python3 -m unittest discover -s scripts -p 'test_*.py'
python3 scripts/render-readme.py | diff - README.md
```
