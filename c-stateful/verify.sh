#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
DSO="${1:?usage: verify.sh /path/to/libguillotine_evmc.so}"
CC="${CC:-cc}"
CFLAGS="-O2 -Wall -Wextra -Werror -pthread ${EXTRA_CFLAGS:-}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

echo "==> [1/2] Compiling & running c-stateful TIMED build (clean.c) against real DSO"
"$CC" $CFLAGS -I"$HERE" -c "$HERE/clean.c" -o "$TMP/bridge_clean.o"
"$CC" $CFLAGS -I"$HERE" "$HERE/tests/test_real_evmc.c" "$TMP/bridge_clean.o" -ldl -o "$TMP/test_clean"
if ! "$TMP/test_clean" "$DSO" 2>"$TMP/clean.stderr"; then
    cat "$TMP/clean.stderr" >&2
    exit 1
fi
grep -q '^GUILLOTINE_RUN ' "$TMP/clean.stderr" || { echo "Missing GUILLOTINE_RUN receipt"; cat "$TMP/clean.stderr"; exit 1; }
echo "  receipt: $(grep '^GUILLOTINE_RUN ' "$TMP/clean.stderr")"

echo "==> [2/2] Compiling & running c-stateful AUDIT build (host.c + COVERAGE JSONL) against real DSO"
"$CC" $CFLAGS -I"$HERE" -c "$HERE/host.c" -o "$TMP/bridge_audit.o"
"$CC" $CFLAGS -I"$HERE" "$HERE/tests/test_real_evmc.c" "$TMP/bridge_audit.o" -ldl -o "$TMP/test_audit"
if ! COVERAGE="$TMP/coverage.jsonl" "$TMP/test_audit" "$DSO" 2>"$TMP/audit.stderr"; then
    cat "$TMP/audit.stderr" >&2
    exit 1
fi
python3 -c '
import json, sys
lines = [json.loads(line) for line in open(sys.argv[1]) if line.strip()]
if len(lines) < 20:
    raise SystemExit(f"Expected >=20 coverage JSONL lines, got {len(lines)}")
for n, rec in enumerate(lines, 1):
    if rec["engine"] != "guillotine" or rec["wb"]["failures"] != 0 or len(rec["callbacks"]) != 16:
        raise SystemExit(f"Invalid engine, writeback or callbacks in coverage record {n}")
print(f"  audit JSONL validated ({len(lines)} records)")
' "$TMP/coverage.jsonl"

echo "==> c-stateful verification PASSED"
