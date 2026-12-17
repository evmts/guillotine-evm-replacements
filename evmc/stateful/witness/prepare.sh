#!/usr/bin/env bash
# Standalone opt-in target. Always export a fresh benchmark tree.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../../.." && pwd)"
target=${1:?usage: prepare.sh engine|geth|ethrex upstream-source new-output-directory}
src=${2:?provide the upstream source}
out=${3:?provide a new output directory}
case "$target" in
    engine)
        bash "$here/../prepare.sh" "$src" "$out" frame
        cp "$here/evmc_code_scope.zig" "$here/evmc_owned_scope.zig" "$out/src/"
        (cd "$out" && git apply --no-index --whitespace=error "$here/engine.patch")
        ;;
    geth)
        bash "$repo/geth/stateful/prepare.sh" "$src" "$out"
        cmd="$out/cmd/guillotine-witness"
        mkdir "$cmd"
        cp "$repo/geth/stateful/witness/main.go" "$here/witness_code.c" "$here/witness_code.h" "$cmd/"
        (
            cd "$out"
            # The two Go diffs have zero context. Pin both files before applying.
            shasum -a 256 -c "$here/geth.sha256"
            git apply --no-index --unidiff-zero --whitespace=error "$here/geth.patch"
            cp core/vm/stateful/receipt_{linux,darwin}.go
        )
        ;;
    ethrex)
        bash "$repo/ethrex/stateful/prepare.sh" "$src" "$out" timed
        mkdir -p "$out/crates/guest-program/examples"
        cp "$here/witness.rs" "$out/crates/guest-program/examples/"
        (cd "$out" && git apply --no-index --whitespace=error "$here/ethrex.patch")
        "${CC:-cc}" -std=c11 -O2 -Wall -Wextra -Werror -pthread -c "$here/witness_code.c" -o "$out/witness_code.o"
        ;;
    *) echo 'Expected engine, geth or ethrex' >&2; exit 2 ;;
esac
