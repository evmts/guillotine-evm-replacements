#!/usr/bin/env bash
# Build after prepare.sh has exported engine, geth, stock and ethrex under $PWD.
set -euo pipefail
root=$PWD
export GOMAXPROCS=2 CGO_ENABLED=1 CARGO_BUILD_JOBS=2 CARGO_PROFILE_RELEASE_DEBUG=0
(
    cd engine
    export CARGO_HOME="${ZIG_CARGO_HOME:-${CARGO_HOME:-$HOME/.cargo}}"
    zig build evmc test-evmc -Dtarget=aarch64-macos -Dcpu=apple_m3 \
        -Doptimize=ReleaseFast -Dllvm-jit=false -Dstrip=true -j1 --summary all
    cp zig-out/lib/libguillotine_evmc.dylib "$root/clean.dylib"
    cd lib/voltaire
    zig build --build-file point.build.zig -Dtarget=aarch64-macos -Dcpu=apple_m3 \
        -Doptimize=ReleaseFast -j2 --prefix "$root/standalone"
    cp "$root/standalone/lib/libpoint.dylib" "$root/point.dylib"
)
(
    cd geth
    go build -mod=readonly -o "$root/driver241" ./cmd/guillotine-witness
    go test -mod=readonly -c -o "$root/gethtest" ./core/vm
)
for tree in stock ethrex; do
    (
        cd "$tree"
        name=native
        links=(-C "link-arg=$PWD/point.o")
        flags=(--features ethrex-vm/c-kzg,ethrex-crypto/blst --release --locked
            --target-dir "$root/target-$tree" -p ethrex-guest-program)
        if [[ "$tree" == ethrex ]]; then
            links+=(-C "link-arg=$PWD/bridge.o" -C "link-arg=$PWD/witness_code.o")
            name=guest
        else
            cargo rustc "${flags[@]}" --example point_check -- "${links[@]}"
            cp "$root/target-stock/release/examples/point_check" "$root/point_check"
        fi
        cargo rustc "${flags[@]}" --example witness -- "${links[@]}"
        cp "$root/target-$tree/release/examples/witness" "$root/$name"
    )
done
