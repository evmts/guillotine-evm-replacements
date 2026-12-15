#!/usr/bin/env bash
# Export a clean patched nimbus-eth1 v0.4.5 tree without mutating the upstream checkout.
# Builds bridge.o from ../../c-stateful/{clean.c,host.c} at the root of the output tree.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
BRIDGE_DIR="$(cd "$HERE/../../c-stateful" && pwd)"
SRC="${1:?usage: prepare.sh nimbus-repo-or-dir new-output-dir [timed|audit]}"
OUT="${2:?provide a new output directory}"
MODE="${3:-timed}"
CC="${CC:-cc}"

case "$MODE" in
    timed) BRIDGE_SRC="$BRIDGE_DIR/clean.c" ;;
    audit) BRIDGE_SRC="$BRIDGE_DIR/host.c" ;;
    *) echo "Expected mode timed or audit, got: $MODE" >&2; exit 2 ;;
esac

if [[ -e "$OUT" ]]; then
    echo "Refusing to overwrite existing output directory: $OUT" >&2
    exit 2
fi
mkdir -p "$OUT"

if [[ -e "$SRC/.git" ]]; then
    # The release Makefile bootstraps vendor/ using the index's gitlinks.
    # A source archive alone cannot initialize those submodules.
    pin=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["nimbus"]["commit"])' "$HERE/pins.json")
    git clone -q --no-checkout --no-hardlinks -- "$SRC" "$OUT"
    git -C "$OUT" checkout -q --detach "$pin"
elif [[ -f "$SRC" ]]; then
    tar -xf "$SRC" --strip-components=1 -C "$OUT"
else
    cp -a "$SRC/." "$OUT/"
    rm -rf "$OUT/.git"
fi

dispatch="$OUT/execution_chain/evm/interpreter_dispatch.nim"
expected=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["nimbus"]["dispatch_blob"])' "$HERE/pins.json")
if [[ $(git hash-object --no-filters "$dispatch") != "$expected" ]]; then
    echo "Expected the Nimbus v0.4.5 interpreter dispatch source" >&2
    exit 1
fi

cp "$HERE/stateful.nim" "$OUT/execution_chain/evm/stateful.nim"
(
    cd "$OUT"
    git apply --no-index --whitespace=error "$HERE/nimbus.patch"
)
"$CC" -O2 -Wall -Wextra -Werror -pthread -I"$BRIDGE_DIR" -c "$BRIDGE_SRC" -o "$OUT/bridge.o"
echo "Prepared Nimbus stateful tree ($MODE) at $OUT with $OUT/bridge.o"
