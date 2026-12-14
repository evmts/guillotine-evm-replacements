# Geth Stateful Guillotine Integration (v1.17.11)

Reproducible, full-node stateful integration of Guillotine (`evmts/guillotine` pinned at `d2462d8c634f966bce325cf2b49dcff12a3a80f7`) into upstream `ethereum/go-ethereum` v1.17.11 (`8f1cb1550562e2066276b9b815af025758e03926`) via EVMC v12 + batched write-back (`writeback_v1`), preserving Cold Tier 0, fused Tier 1, adaptive non-LLVM Tier 2 JIT, `131,072`-entry Keccak TLS cache, full `StateDB` journaling, rollback, EIP-7702 delegation, and strict consensus parity (zero stock fallback).

## Layout

- `pins.json`: Upstream Geth v1.17.11 and Guillotine commit pins, toolchain versions, and disjoint EXPB block windows (`26,607,930..26,608,029` prior-only vs `26,608,030..26,609,029` scored).
- `geth.patch`: Minimal unified diff against pristine `go-ethereum@8f1cb1550562e2066276b9b815af025758e03926` (`core/vm/evm.go`, `core/vm/interpreter.go`, `core/blockchain.go`).
- `stateful.go`: `(*EVM).Run` replacement, EVMC host callbacks (`Query`, `Call`), and batched write-back (`ReadSlot`, `Publish`).
- `guillotine_host.go`: `StateDB.GuillotineStore` and `StateDB.GuillotineWarmSlot` hooks preserving Geth's LGPL-3.0 license and journal invariants.
- `host.go` & `receipt_linux.go`: Go CGO bridge, pooled 128 MiB deep-call workers, frame coverage tracking, and Linux `SIGUSR2` `RTLD_NOLOAD` stats receipt. Shared C/ABI headers and `host.c` live in [`../../go-stateful/`](../../go-stateful/README.md).
- `prepare.sh`: Exports a clean patched Geth tree from an upstream checkout or tarball without mutating the source tree.
- `verify.sh` & `tests/`: Standalone CGO `-race` tests (`bridge_test.go`, `isolation_test.go`) and full `core/vm/runtime` differential parity & benchmark suites (`guillotine_host_test.go`, `deep_runtime_test.go`, `parity_test.go`).

## Build & Verify

Build the shared EVMC library (`control`, `reuse`, or `workspace`) using [`../../evmc/stateful/prepare.sh`](../../evmc/stateful/README.md), then prepare and verify Geth:

```bash
out=$(mktemp -d)
geth/stateful/prepare.sh /path/to/go-ethereum "$out/geth" --with-tests
geth/stateful/verify.sh "$out/geth" /path/to/libguillotine_evmc.so

# Build the full geth node binary:
(cd "$out/geth" && CGO_ENABLED=1 go build -p 2 -mod=readonly -trimpath -o "$out/geth.bin" ./cmd/geth)
```

Runtime environment variables are documented in [`../../go-stateful/README.md`](../../go-stateful/README.md). Set `GUILLOTINE_OSAKA_ONLY=1` for strict Osaka-only mainnet replay.
