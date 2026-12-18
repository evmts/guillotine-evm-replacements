# Shared point evaluation for Geth and ethrex witnesses

This opt-in benchmark separates EIP-4844 point verification from the choice of EVM. An unmodified client proof path pays for general-purpose setup on its first invocation. The [standalone library](point.zig) uses the existing Voltaire `initPointEval` and `verifyKZGProofThreadSafe` functions bundled with [Guillotine bca6022b](https://github.com/evmts/guillotine/commit/bca6022b68430c50177df346286a5ad6cf8e9655). It exports no EVM. Geth’s existing check that the replacement engine stays unmapped in a stock run remains in force.

The client precompile keeps fork selection, gas, length checks, the versioned hash and return data. Only the call that checks the proof changes. The four fixed-size byte arrays are borrowed for one synchronous call. The normal blob proof generation path remains unchanged. The [Geth tests](point_test.go) generate additional proofs through that path.

## Select a verifier

| GUILLOTINE_POINT_MODE | Behavior |
|---|---|
| client (default) | Call the ordinary client verifier and account for the decision. |
| point | Load the standalone library lazily on the first proof. Accept only its decision. |
| both | Run both verifiers. Any difference in acceptance terminates the run. Use only for correctness checks. |

Set `GUILLOTINE_POINT_LIB` to the absolute path of the standalone library in the last two modes. Each process emits one `POINT` record with mode, requests, provider calls, accepted proofs and rejected proofs. A missing provider, unexpected return code or accounting mismatch terminates the run. A rejected proof goes back to the client as a verification error. The experiment checks acceptance and the observable precompile outcome. Internal error strings can differ.

## Build and check on Apple silicon

Use Zig 0.17.1, Go with cgo, Cargo and a C compiler. Supply a Guillotine repository containing both revisions described in the [engine exporter](../current/README.md), Geth v1.17.11 and ethrex v34.0.0. Use clean upstream Git checkouts or the versioned client archives extracted into directories. The exported clients are for the benchmark drivers only. Run these commands from the benchmark repository root with an empty absolute `OUT` directory.

```sh
set -eu
here="$PWD/evmc/stateful/witness/point"
bash "$here/prepare.sh" engine "$VM" "$OUT/engine"
bash "$here/prepare.sh" geth "$GETH" "$OUT/geth"
bash "$here/prepare.sh" stock "$ETHREX" "$OUT/stock"
bash "$here/prepare.sh" ethrex "$ETHREX" "$OUT/ethrex"
(
  cd "$OUT"
  bash "$here/build.sh"
  bash "$here/check.sh"
)
```

Set `ZIG_CARGO_HOME` if Zig’s locked Rust dependencies use a separate Cargo cache. The scripts build the [previously measured VM](../current/README.md) without embedding the point provider. The two separate dynamic libraries let the stock and replacement EVMs pay the same verification costs. The proof checks include concurrent first access, changed scalars, changed proof bytes, malformed lengths and independent generated proofs.

## Replay

See the [measurements and audit procedure](../../../../results/point-evaluation-20261217/README.md). For a new series, start with the exact original witness directory required by [the previous experiment](../../../../results/m3-witness-20261217/README.md). Provide its eleven block input sets, original driver binaries, engines, genesis and `inputs.json`. Keep the prior training streams outside this directory. Use a fresh output path.

```sh
set -eu
repo=$PWD
cp "$OUT"/{driver241,native,guest,clean.dylib,point.dylib} "$RUN/"
cd "$RUN"
python3 - <<'PY'
import hashlib, json, pathlib
files = ("driver241", "native", "guest", "clean.dylib", "point.dylib")
with open("point-builds.json", "x") as f:
    json.dump({p: hashlib.sha256(pathlib.Path(p).read_bytes()).hexdigest() for p in files}, f)
PY
python3 "$repo/scripts/point_replay.py" rows.jsonl
```

Pin new build hashes in a separate manifest. Paths and local toolchains can change executable hashes. The historical manifest and its raw rows refer to the exact measured builds.
