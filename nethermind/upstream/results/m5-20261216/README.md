# Nethermind hosted opcode chains on Apple M5

Measured December 16, 2026 on macOS 26.6 arm64, .NET 11.0.1, SDK 11.0.101,
BenchmarkDotNet 0.15.8, tiered PGO enabled. The upstream fixture is pinned at
8b187c8ce01590ea60cfae0aa6cc0665bb70c74e. The existing release assembly's
CodeView ID matched its portable PDB. Source checksums matched the regenerated
opcode fixture, Program.cs and GuillotineRunner.cs.

The frame build used d2462d8c634f966bce325cf2b49dcff12a3a80f7 with the
suite's frame patches, Zig 0.17.1, ReleaseFast and -Dllvm-jit=false.
The hosted native JIT was active. The wrapper was rebuilt for this library.
The linker warned that the library targeted macOS 26.6 and the wrapper
targeted 26.0. The host ran 26.6. Input hashes appear in [pins.json](pins.json).

Follow the [paired run instructions](../../../README.md#paired-hosted-measurements).
The first attempt passed. Before starting, 15 successive two-second samples
of CPU use excluding dotnet were below 65% of one core. During the run the
[one-second samples](other-cpu.json) peaked at 74.2% across 74 samples.
Acceptance required at least 30 samples, a peak below 200% and at most 5%
at or above 100%. Both engines ran at ordinary priority after the harness
could not raise priority. Logs have trailing whitespace removed.

Each pair compares median raw time per opcode over eight iterations in each
process. The order reverses for pair two. The audit checks receipt parity,
sample counts and selected frame coverage including cold setup. These pure
chains let the compiler specialize repeated code. They exclude database I/O,
state transitions across transactions and full-node synchronization.

Recheck the archived reports and logs from the repository root.

```sh
python3 nethermind/upstream/hosted_pairs.py --recheck nethermind/upstream/results/m5-20261216
```
