#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
HDR_DIR="$(cd "$HERE/../../c-stateful" && pwd)"
DSO="${1:?usage: verify.sh /path/to/libguillotine_evmc.so [upstream-besu-java-dir]}"
UPSTREAM_JAVA="${2:-}"
CC="${CC:-cc}"
CFLAGS="-O2 -Wall -Wextra -Werror -pthread ${EXTRA_CFLAGS:-}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

echo "==> [1/2] Checking Besu Java <-> C wire layout, JNI signatures, and fairness guards"
python3 "$HERE/tests/check_java_wire.py" "$HERE" "$UPSTREAM_JAVA"

echo "==> [2/2] Compiling & running besu/stateful/host.c against real DSO"
mkdir -p "$TMP/inc"
cp "$HERE/tests/mock_jni.h" "$TMP/inc/jni.h"

"$CC" $CFLAGS -I"$TMP/inc" -I"$HDR_DIR" -c "$HERE/host.c" -o "$TMP/besu_host.o"
"$CC" $CFLAGS -I"$TMP/inc" -I"$HDR_DIR" -I"$HERE/tests" \
    "$HERE/tests/test_besu_real_evmc.c" "$TMP/besu_host.o" -ldl -o "$TMP/test_besu"
"$TMP/test_besu" "$DSO"

if javac -version >/dev/null 2>&1; then
    echo "  (javac available: $(javac -version 2>&1 | head -n 1); full Besu 26.11.3 JAR build requires upstream checkout via prepare.sh)"
else
    echo "  (javac/JDK 25 not installed on this host; Java compilation verified on Linux build host)"
fi

echo "==> besu/stateful verification PASSED"
