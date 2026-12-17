# How much does prior execution help Guillotine?

Geth was close to stock with both warmups. On ethrex, Guillotine took
6.07% longer after one warmup block and 3.76% longer after eight. This
test explains why the heavy-block wins in the [earlier
experiment](../mainnet-witness-20261216/README.md) do not generalize to
this sequence. These are comparisons within each client on Apple M3 Max.
The clients time different work and the results cannot rank full nodes.

## What ran

We selected the lowest-gas three consecutive blocks in the 1,000-block
window starting at 26,608,030 before measuring performance, to limit the
cost of collecting proofs. Blocks 26,608,787–789 contain 460 transactions,
34,547,767 gas, 14 failed transactions and 738 logs. No signed transaction
in the scored input occurred in the two 100-block training windows or in
the earlier eight-block evaluation.

Each process began with block 26,599,538. A second experiment added
26,599,886, 26,600,107, 26,607,954, 26,608,018, 26,608,340, 26,608,601 and
26,608,602 in chronological order before the same three scored blocks.
These are eight distinct earlier inputs. We checked for repeated signed
transactions across each sequence. The additional warmup was chosen after
observing zero native frames in the first experiment. Treat it as a
sensitivity check. The experiments ran at different times on a shared host.

Both arms use the same inputs and lifetime within each client. Each height
loads its own authenticated parent witness. The process can reuse caches.
Geth measures processing plus validation. The ethrex probe times stateless
validation after decoding the block and constructing its witness. Neither
clock includes process launch, network synchronization, full-node disk
writes or RPC. Both adapters used the same frozen ReleaseFast EVMC library
with fusion, the cold interpreter and synchronous JIT enabled. The
[hashes](inputs.json) identify that build, the probes and all payload,
block and witness files. The files themselves remain outside this archive.

## Correctness and coverage

Every process matched block hash, state and receipt roots, gas and
transaction count. Geth counters cover each block. The ethrex timed
counter covers the process and a separate diagnostic checked each call.
No stock fallback, missing code hash or compiler failure was observed.
These checks cover the receipt commitment, with no RPC receipt comparison
inside the Geth or ethrex timings.

- The three scored blocks require 806, 536 and 455 EVM frames.
  With one prior block, all 2,876 frames including warmup ran in
  Guillotine's interpreter. Two diagnostic Geth traces agreed on frame
  counts, lengths, gas and host keys. Even pooling work across threads
  and subtracting only the observed child-frame gas, the highest
  accumulated work before a call reached 96.12% of the JIT threshold.
- With eight prior blocks, each replacement process handled 10,697
  frames. Geth executed a median of 80 scored frames natively, ranging
  from 0 to 256. Each ethrex process reported 1,124 native frames
  including warmup. The separate ethrex diagnostic counted 524 on the
  three scored blocks. That diagnostic count is not a per-block counter
  from the timed ethrex runs.

## Reading the numbers

The [archive](samples.csv) contains 192 processes across two clients,
two warmups, two engines and 24 paired rounds. Position zero ran first.
Each engine went first 12 times for each client and warmup. Frame counts
include all warmup blocks. Stock rows use zero for Guillotine counters.
Blank timing fields mark blocks outside that run. Times are nanoseconds.

| Client | Warmup | Paired change on scored blocks | 95% interval | Stock including warmup | Guillotine including warmup |
| --- | ---: | ---: | ---: | ---: | ---: |
| Geth | 1 | +0.38% | −1.38% to +1.61% | 108.119 ms | 112.780 ms |
| Geth | 8 | −0.35% | −1.90% to +0.65% | 2,420.533 ms | 2,423.863 ms |
| ethrex | 1 | +6.07% | +5.38% to +6.61% | 76.673 ms | 86.188 ms |
| ethrex | 8 | +3.76% | +3.08% to +4.49% | 2,634.844 ms | 2,639.897 ms |

Sum block times within a process before pairing engines by round. The
index uses median stock / Guillotine ratios. This table uses median
percentage changes in Guillotine time relative to stock. Column times
are separate medians. The intervals use 10,000 resamples of the paired
changes, drawing 12 with replacement from each run order in each sample
(Python random seed 950082, sorted ranks 250 and 9,750). They measure
run-to-run variation on these blocks. In the longer warmup, block
26,607,954 alone took over two seconds in both clients and dominates the
inclusive totals.

Recheck the archived schedule, counters, timings and index from the
repository root.

```sh
python3 -m unittest discover -s scripts -p test_witness_results.py
python3 scripts/render-readme.py | diff - README.md
```
