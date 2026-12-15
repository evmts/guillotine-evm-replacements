#!/usr/bin/env bash
# Export a clean patched Besu 26.11.3 tree without mutating the upstream checkout,
# inject Guillotine stateful EVM hooks, copy Java sources, and build libbesu_guillotine.{so,dylib}
# when JDK headers ($JAVA_HOME/include) are available.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
HDR_DIR="$(cd "$HERE/../../c-stateful" && pwd)"
SRC="${1:?usage: prepare.sh besu-repo-or-dir new-output-dir}"
OUT="${2:?provide a new output directory}"
CC="${CC:-cc}"

if [[ -e "$OUT" ]]; then
    echo "Refusing to overwrite existing output directory: $OUT" >&2
    exit 2
fi
mkdir -p "$OUT"

if [[ -e "$SRC/.git" ]]; then
    pin=$(python3 -E -c 'import json, sys; print(json.load(open(sys.argv[1]))["besu"]["commit"])' "$HERE/pins.json")
    git -C "$SRC" archive "$pin" | tar -x -C "$OUT"
elif [[ -f "$SRC" ]]; then
    tar -xf "$SRC" --strip-components=1 -C "$OUT"
else
    cp -a "$SRC/." "$OUT/"
    rm -rf "$OUT/.git"
fi

python3 -E - "$HERE/pins.json" "$OUT" <<'PY'
import json, subprocess, sys
from pathlib import Path
blobs = json.load(open(sys.argv[1]))["besu"]["blobs"]
out = Path(sys.argv[2])
for rel, want in blobs.items():
    got = subprocess.check_output(["git", "hash-object", "--no-filters", str(out / rel)], text=True).strip()
    if got != want:
        raise SystemExit(f"Unexpected Besu 26.11.3 blob for {rel}: {got} != {want}")
PY

EVM_PKG="$OUT/evm/src/main/java/org/hyperledger/besu/evm"
PROC_PKG="$EVM_PKG/processor"
TMP_INJ="$(mktemp -d)"
trap 'rm -rf "$TMP_INJ"' EXIT

cp "$EVM_PKG/EVM.java" "$TMP_INJ/EVM.java"
cp "$PROC_PKG/MessageCallProcessor.java" "$TMP_INJ/MessageCallProcessor.java"
cp "$PROC_PKG/ContractCreationProcessor.java" "$TMP_INJ/ContractCreationProcessor.java"
python3 -E "$HERE/inject.py" "$TMP_INJ"
cp "$TMP_INJ/EVM.java" "$EVM_PKG/EVM.java"
cp "$TMP_INJ/MessageCallProcessor.java" "$PROC_PKG/MessageCallProcessor.java"
cp "$TMP_INJ/ContractCreationProcessor.java" "$PROC_PKG/ContractCreationProcessor.java"

cp "$HERE/FullHost.java" "$HERE/Coverage.java" "$HERE/Totals.java" "$EVM_PKG/"

SUFFIX=so
SHARED_FLAG=-shared
JNI_OS=linux
if [[ "$(uname)" == Darwin ]]; then
    SUFFIX=dylib
    SHARED_FLAG=-dynamiclib
    JNI_OS=darwin
fi

if [[ -n "${JAVA_HOME:-}" && -f "$JAVA_HOME/include/jni.h" ]]; then
    "$CC" -O2 -Wall -Wextra -Werror -pthread -fPIC $SHARED_FLAG \
        -I"$JAVA_HOME/include" -I"$JAVA_HOME/include/$JNI_OS" -I"$HDR_DIR" \
        "$HERE/host.c" -ldl -o "$OUT/libbesu_guillotine.$SUFFIX"
    echo "Prepared Besu stateful tree and built $OUT/libbesu_guillotine.$SUFFIX"
else
    echo "Prepared Besu stateful Java tree at $OUT (set JAVA_HOME to also build libbesu_guillotine.$SUFFIX)"
fi
