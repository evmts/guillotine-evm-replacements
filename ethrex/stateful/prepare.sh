#!/usr/bin/env bash
# Export a clean patched ethrex v34.0.0 tree without mutating the upstream checkout.
# Builds bridge.o from ../../c-stateful/{clean.c,host.c} at the root of the output tree.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
BRIDGE_DIR="$(cd "$HERE/../../c-stateful" && pwd)"
SRC="${1:?usage: prepare.sh ethrex-repo-or-dir new-output-dir [timed|audit]}"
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

if [[ -d "$SRC/.git" ]]; then
    git -C "$SRC" archive HEAD | tar -x -C "$OUT"
elif [[ -f "$SRC" ]]; then
    tar -xf "$SRC" --strip-components=1 -C "$OUT"
else
    cp -a "$SRC/." "$OUT/"
    rm -rf "$OUT/.git" "$OUT/target"
fi

cp "$HERE/stateful.rs" "$OUT/crates/vm/levm/src/stateful.rs"
(
    cd "$OUT"
    git apply --no-index --whitespace=error "$HERE/ethrex.patch"
)
"$CC" -O2 -Wall -Wextra -Werror -pthread -I"$BRIDGE_DIR" -c "$BRIDGE_SRC" -o "$OUT/bridge.o"
echo "Prepared ethrex stateful tree ($MODE) at $OUT with $OUT/bridge.o"
