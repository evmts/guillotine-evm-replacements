# Sharing verified contract code during witness replay

**Both prototypes beat their host’s default EVM on the scored blocks.**
The ethrex result changes if the clock includes the first warmup block.
With one warmup and the three-block sequence, ethrex with the prototype
took 1.84% longer overall than stock. Neither experiment establishes full
node performance. Both are opt-in research builds. The standard integrations
and the [earlier benchmark](../mainnet-sequence-20261216/README.md) remain unchanged.

## Matched comparisons

The Apple M3 Max had 16 logical CPUs and 64 GB of memory. The machine was
shared. All processes ran serially, with one fresh process per arm per round.
Each table row reports the median paired percentage change in elapsed time
for the same scored blocks. Lower is better. The 95% intervals describe
run-to-run timing variation on these inputs. They do not describe uncertainty
over different blocks, hardware or client revisions.

| Client | Scored heights | Warmup blocks | Compared with stock | Compared with the existing adapter | Stock comparison including warmup |
| --- | --- | ---: | ---: | ---: | ---: |
| Geth | 26,608,787–789 | 1 | −3.70% [−4.55, −2.55] | −3.58% [−4.61, −1.33] | −2.01% |
| Geth | 26,600,107 | 1 | −7.46% [−8.39, −6.35] | −1.48% [−1.84, −0.36] | −4.56% |
| Geth | 26,608,787–789 | 8 | −6.41% [−7.09, −5.10] | −1.98% [−2.73, −0.73] | −0.66% |
| ethrex | 26,608,787–789 | 1 | −2.08% [−2.65, −1.77] | −8.16% [−8.70, −7.50] | +1.84% |
| ethrex | 26,600,107 | 1 | −18.77% [−19.13, −18.13] | −11.37% [−11.78, −10.80] | −11.85% |
| ethrex | 26,608,787–789 | 8 | −2.88% [−3.73, −2.18] | −7.33% [−7.85, −5.38] | −0.54% |

Only compare builds within a row. The Geth clock includes constructing
the witness database, processing, validation, database close and releasing
the code cache. All three Geth arms use the same Keccak implementation
for witness code, including stock Geth. Stock loads only a standalone
hash provider, with no EVMC execution. The original Geth timer started
after database construction. Comparing the new totals to those earlier
numbers would charge only one side for preparation. This driver also
keeps the calling goroutine on its OS thread in every arm.

The ethrex clock includes stateless validation and the prototype’s setup
and cleanup. It starts after decoding the input block and converting the
RPC witness. Constructing guest state and hashing the code happen inside
validation. Its standard and prototype builds use the original host hash
function. Neither client includes process startup or reading the files.
The inclusive column sums validation clocks across the warmup and score.

## Ownership and validation

**Geth.** While constructing the in-memory witness database, the shared
library computes each code hash and saves a copy of the bytes with its
digest. A digest lookup on the same thread can reuse the result after a
full byte comparison. Misses still compute Keccak. The table is released
at the end of the block. In qualification Geth independently checked
each witness digest. The engine separately rehashed each table hit.

**ethrex.** Guest state already constructs an immutable Code object and
computes the code hash. The prototype retains up to 1,024 of the byte
buffers for that validation on that thread. An exact base address and
logical length identify an allocation kept alive by an owning Bytes
reference. A different buffer, different length, empty code, oversized
code or absent entry uses the normal engine digest path. An address by
itself could be recycled and would be insufficient. The host releases
the index after disconnecting the callback. No transfer of gas, storage
warmth, execution results or mutable account state is involved.

The ethrex identity callback is specific to this trusted, in-process
witness constructor and immutable owners. It would be unsafe to accept
hashes from arbitrary hosts through that callback. The research sources
are separate from normal builds. A production integration must define a
typed lifetime, guarantee cleanup on all error paths and test concurrent
workers and reorgs. These short, single-process-per-arm experiments do
not exercise those conditions.

In the three-block qualification after one warmup, ethrex independently
rehashed 1,791 matches in 1,797 frames. The other six used ordinary
digest resolution. Both ethrex replacement builds ran all scored frames
through Guillotine’s interpreter on this sequence. On the heavy block
they recorded 416 native frames and one compilation over the whole run.
No stock fallback, missing frame hash, compiler failure or contention
was recorded. Each host verified the block commitments including the
state and receipt roots, gas used, block hash and transaction count.

## Data and checks

- [Samples](samples.csv) contain all 588 timed processes. The two
  one-block-warmup ethrex tests include two extra controls. The host
  control loads the experimental build with the index disabled. The
  separate control builds the index without using it. The latter isolates
  reuse and reduced time by 8.00% when enabled on the three-block sequence.
- [Build digests and qualification counters](builds.json) record independent
  untimed checks. Each five-element array records the number of witness codes
  (Geth) or raw code lookups (ethrex), hits, misses, requests and bytes
  reused. The two methods count different requests. Geth first consults the
  original VM-local digest cache, while ethrex checks the host identity
  before entering the original digest path. Geth records aggregate reuse
  for timed processes. The ethrex timing driver emits no per-block reuse
  counters. Both report aggregate native and interpreted frames including
  warmup. A zero in a stock row refers only to Guillotine frames.
- [Input hashes, headers and reference frames](../mainnet-sequence-20261216/inputs.json)
  are shared with the earlier study. The three scored blocks contain
  460 transactions. The heavy block contains 53. One-block warmup uses
  26,599,538. The eight-block warmup uses the first eight heights in
  ascending order. No signed transaction repeats between a warmup and
  its score. Development ran on 26,599,538, 26,607,954 and 26,608,018.
  The evaluation blocks had appeared in prior studies and are not an
  unseen random sample of mainnet. Most notably, the three-block stretch
  was selected for low gas use before the original experiment.
- [Source changes and build notes](source/README.md) describe the
  experimental code, controls and limitations. Large payload, witness
  and executable files are identified by digest and stored separately.

Every short comparison has 30 pairs. The eight-block warmup has 18.
Each order occurs equally often for any two arms. Confidence intervals
use 10,000 bootstrap resamples of whole pairs, separately within each
order, taking sorted positions 250 and 9,750 with one-based indexing.
Each sample first sums the relevant per-height nanoseconds within each
process. Ratios of displayed medians may differ from the paired estimate.

Run the checks from the repository root.

```sh
python3 -m unittest discover -s scripts -p 'test_witness*.py'
python3 scripts/witness_code.py --intervals
python3 scripts/render-readme.py | diff - README.md
```
