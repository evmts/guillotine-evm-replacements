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

if [[ -e "$OUT" || -L "$OUT" ]]; then
    echo "Refusing to overwrite existing output directory: $OUT" >&2
    exit 2
fi
# Resolve directory aliases before creating anything inside the source.
python3 - "$SRC" "$OUT" <<'PYTHON'
from pathlib import Path
import sys
source, dest = (Path(p).resolve() for p in sys.argv[1:])
if source.is_dir() and source in dest.parents:
    raise SystemExit("Output must be outside the source directory")
PYTHON

mkdir -p -- "$(dirname -- "$OUT")"
# Acquire the leaf exclusively. Only clean up a directory this run created.
mkdir -- "$OUT"
trap 'rm -rf -- "$OUT"' EXIT

if [[ -e "$SRC/.git" ]]; then
    pin=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["ethrex"]["commit"])' "$HERE/pins.json")
    git -C "$SRC" archive "$pin" | tar -x -C "$OUT"
elif [[ -f "$SRC" ]]; then
    tar -xf "$SRC" --strip-components=1 -C "$OUT"
else
    cp -a "$SRC/." "$OUT/"
    rm -rf "$OUT/.git" "$OUT/target"
fi

# Directory and tar inputs do not carry a commit ID. Check the same
# release manifests and patch inputs for all three forms before applying.
python3 - "$HERE/pins.json" "$OUT" <<'PYTHON'
import hashlib, json, pathlib, sys
pin = json.loads(pathlib.Path(sys.argv[1]).read_text())["ethrex"]
for path, expected in pin["blobs"].items():
    data = (pathlib.Path(sys.argv[2]) / path).read_bytes()
    actual = hashlib.sha1(f"blob {len(data)}\0".encode() + data).hexdigest()
    if actual != expected:
        raise SystemExit(f"Expected ethrex {pin['version']} blob {expected} for {path}, got {actual}")
PYTHON

cp "$HERE/stateful.rs" "$OUT/crates/vm/levm/src/stateful.rs"
(
    cd "$OUT"
    # A parent worktree makes git apply skip paths outside this subdirectory.
    unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
    GIT_CEILING_DIRECTORIES="$(cd .. && pwd -P)" \
        git apply --no-index --whitespace=error "$HERE/ethrex.patch"
)
# A successful apply can still skip a target. Require both integration hooks.
grep -Fq 'include!("stateful.rs");' "$OUT/crates/vm/levm/src/vm.rs" || {
    echo 'Missing patch in crates/vm/levm/src/vm.rs' >&2; exit 1
}
grep -Fq 'bridge.display()' "$OUT/cmd/ethrex/build.rs" || {
    echo 'Missing patch in cmd/ethrex/build.rs' >&2; exit 1
}
"$CC" -O2 -Wall -Wextra -Werror -pthread -I"$BRIDGE_DIR" -c "$BRIDGE_SRC" -o "$OUT/bridge.o"
trap - EXIT
echo "Prepared ethrex stateful tree ($MODE) at $OUT with $OUT/bridge.o"
