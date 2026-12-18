#!/usr/bin/env bash
# Export to a new directory, never to an existing checkout.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../../../.." && pwd)
target=${1:?usage: prepare.sh engine|geth|stock|ethrex upstream-source new-output}
src=${2:?provide a source tree}
out=${3:?provide a new output directory}
if [[ -e "$out" || -L "$out" ]]; then
    echo "Output already exists" >&2
    exit 2
fi
case "$target" in
    engine)
        bash "$here/../current/prepare.sh" "$src" "$out"
        cp "$here/point.zig" "$here/point.build.zig" "$out/lib/voltaire/"
        exit 0
        ;;
    geth|ethrex)
        bash "$here/../prepare.sh" "$target" "$src" "$out"
        ;;
    stock)
        pin=9fc282ff3fd8296444a29bca8dac2c5226485a0b
        mkdir -- "$out"
        if [[ -e "$src/.git" ]]; then
            git -C "$src" archive "$pin" | tar -x -C "$out"
        else
            cp -R "$src/." "$out/"
        fi
        mkdir -p "$out/crates/guest-program/examples"
        cp "$repo/results/witness-code-20261216/source/standard.rs" "$out/crates/guest-program/examples/witness.rs"
        cp "$here/point_check.rs" "$out/crates/guest-program/examples/"
        ;;
    *) echo "Expected engine, geth, stock or ethrex" >&2; exit 2 ;;
esac
cd "$out"
# Every zero-context patch input is pinned, including the benchmark harness.
shasum -a 256 -c "$here/$target.sha256"
git apply --no-index --unidiff-zero --whitespace=error "$here/$target.patch"
if [[ "$target" == geth ]]; then
    cp "$here"/point.{go,c,h} "$here/point_test.go" core/vm/
else
    git apply --no-index --unidiff-zero --whitespace=error "$here/provider.patch"
    "${CC:-cc}" -std=c11 -O2 -Wall -Wextra -Werror -fPIC -pthread -c "$here/point.c" -o point.o
fi
