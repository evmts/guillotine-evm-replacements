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
python3 -E "$HERE/tests/check_java_wire.py" "$HERE" "$UPSTREAM_JAVA"

if [[ -n "$UPSTREAM_JAVA" && -f "$UPSTREAM_JAVA/EVM.java" ]]; then
    # Also exercise prepare.sh blob verification + Java injection on a staged Besu directory layout.
    STAGE_SRC="$TMP/besu-stage-src"
    STAGE_OUT="$TMP/besu-stage-out"
    mkdir -p "$STAGE_SRC/evm/src/main/java/org/hyperledger/besu/evm/processor"
    cp "$UPSTREAM_JAVA/EVM.java" "$STAGE_SRC/evm/src/main/java/org/hyperledger/besu/evm/"
    processors="$UPSTREAM_JAVA"
    if [[ ! -f "$processors/MessageCallProcessor.java" ]]; then
        processors="$UPSTREAM_JAVA/processor"
    fi
    cp "$processors/MessageCallProcessor.java" "$processors/ContractCreationProcessor.java" \
        "$STAGE_SRC/evm/src/main/java/org/hyperledger/besu/evm/processor/"
    "$HERE/prepare.sh" "$STAGE_SRC" "$STAGE_OUT"
    cmp "$HERE/FullHost.java" "$STAGE_OUT/evm/src/main/java/org/hyperledger/besu/evm/FullHost.java"
    cmp "$HERE/Coverage.java" "$STAGE_OUT/evm/src/main/java/org/hyperledger/besu/evm/Coverage.java"
    cmp "$HERE/Totals.java" "$STAGE_OUT/evm/src/main/java/org/hyperledger/besu/evm/Totals.java"
fi

echo "==> [2/2] Compiling & running besu/stateful/host.c against real DSO"
mkdir -p "$TMP/inc"
cp "$HERE/tests/mock_jni.h" "$TMP/inc/jni.h"

"$CC" $CFLAGS -I"$TMP/inc" -I"$HDR_DIR" -c "$HERE/host.c" -o "$TMP/besu_host.o"
"$CC" $CFLAGS -I"$TMP/inc" -I"$HDR_DIR" -I"$HERE/tests" \
    "$HERE/tests/test_besu_real_evmc.c" "$TMP/besu_host.o" -ldl -o "$TMP/test_besu"
"$TMP/test_besu" "$DSO"

echo "==> Besu wire and mock JNI checks passed. Run tests/evmtool.py for a real JVM comparison."
