# Compute ethrex witness jump destinations on first use

This optional benchmark changes when ethrex builds its jump destination bitmap for witness code. The default [witness build](../README.md) is unchanged. [Linux results and controls](../../../../results/epyc-deferred-20261217/README.md) include stock LEVM and Guillotine with both schedules.

The host normally scans every witness code before execution. Guillotine validates jumps independently. Each witness now carries a shared initialization cell. Reading a jump destination, accessing the raw bitmap, hashing the Rust object or comparing its contents can initialize the cell. The first reader scans the unpadded code with the existing ethrex implementation. Other readers and clones see the same immutable result. The size estimate reserves room for the whole map up front.

The Ethereum code hash still covers only the logical bytes. Storage, deserialization, initcode, empty placeholders and ordinary constructors retain their existing bitmap construction. Recycling a witness into an initcode buffer discards its bitmap. The wire encoding omits the derived map as before.

## Reproduce the comparison

Run the following in this directory with the upstream ethrex Git checkout in `ETHREX` and a fresh absolute directory in `OUT`. Use the compiler, CPU settings, VM library and runner configuration from the [Linux reference](../../../../results/epyc-witness-20261217/README.md). Keep each Cargo target directory separate. The four packages have the same names and versions.

```sh
set -euo pipefail
here="$PWD"
pin=9fc282ff3fd8296444a29bca8dac2c5226485a0b
mkdir -p "$OUT"
for variant in original deferred; do
    stock="$OUT/stock-$variant"
    adapter="$OUT/adapter-$variant"
    mkdir "$stock"
    git -C "$ETHREX" archive "$pin" | tar -xf - -C "$stock"
    mkdir -p "$stock/crates/guest-program/examples"
    cp ../../../../results/witness-code-20261216/source/standard.rs "$stock/crates/guest-program/examples/witness.rs"
    bash ../prepare.sh ethrex "$ETHREX" "$adapter"
    if [[ "$variant" == deferred ]]; then
        (cd "$stock" && git apply --no-index --whitespace=error "$here/account.patch" "$here/stock.patch")
        (cd "$adapter" && git apply --no-index --whitespace=error "$here/account.patch" "$here/adapter.patch")
        (cd "$stock" && cargo test --release --locked -p ethrex-common --features c-kzg,ethrex-crypto/blst --lib)
    fi
    opts=(--release --locked --features ethrex-vm/c-kzg,ethrex-crypto/blst -p ethrex-guest-program --example witness)
    export CARGO_PROFILE_RELEASE_DEBUG=0
    (cd "$stock" && cargo rustc "${opts[@]}" --target-dir "$stock/target")
    (cd "$adapter" && cargo rustc "${opts[@]}" --target-dir "$adapter/target" -- \
        -C "link-arg=$adapter/bridge.o" -C "link-arg=$adapter/witness_code.o")
done
```

The executables are under each export at `target/release/examples/witness`. Run stock with the default EVM and adapter with the unchanged witness engine. Follow the [driver qualification procedure](../README.md#qualify-before-measuring). Use the `audit` mode to independently recheck digests before timing `retain`. The adapter relies on the benchmark C objects. Run the Rust unit tests in the stock export so the harness links without foreign symbols.
