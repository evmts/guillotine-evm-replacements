#!/usr/bin/env bash
# Build the identical example in pristine and patched v34.0.0 trees.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd -P)"
src="$(cd "${1:?provide an unmodified ethrex v34.0.0 source directory}" && pwd -P)"
dest="${2:?provide a new output directory outside the source tree}"
parent="$(cd "$(dirname -- "$dest")" && pwd -P)"
case "$parent/" in "$src/"*) echo "Output must be outside the source directory" >&2; exit 1;; esac
mkdir -- "$dest"
out="$(cd "$dest" && pwd -P)"
export CARGO_BUILD_JOBS="${CARGO_BUILD_JOBS:-2}"
"$here/../prepare.sh" "$src" "$out/adapter" timed || {
    status=$?
    rmdir "$out"
    exit "$status"
}
mkdir "$out/stock"
if [[ -e "$src/.git" ]]; then
    pin=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["ethrex"]["commit"])' "$here/../pins.json")
    git -C "$src" archive "$pin" | tar -xf - -C "$out/stock"
else
    cp -R "$src/." "$out/stock/"
fi
for mode in stock adapter; do
    (
        cd "$out/$mode"
        mkdir -p crates/vm/levm/examples
        cp "$here/adapter_workloads.rs" crates/vm/levm/examples/
        export CARGO_TARGET_DIR="$out/target-$mode"
        flags=(--release --locked -p ethrex-levm --example adapter_workloads)
        if [[ "$mode" == stock ]]; then
            cargo build "${flags[@]}"
        else
            cargo rustc "${flags[@]}" -- -C "link-arg=$PWD/bridge.o"
        fi
        cp "$CARGO_TARGET_DIR/release/examples/adapter_workloads" "$out/$mode-bench"
    )
done
