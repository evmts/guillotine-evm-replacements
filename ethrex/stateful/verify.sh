#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
BRIDGE_DIR="$(cd "$HERE/../../c-stateful" && pwd)"
DSO="${1:?usage: verify.sh /path/to/libguillotine_evmc.so [ethrex-repo]}"
CC="${CC:-cc}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

echo "==> [1/3] Checking ethrex.patch and stateful.rs structural invariants"
python3 -E - "$HERE" "$BRIDGE_DIR" <<'PY'
from pathlib import Path
import sys

here = Path(sys.argv[1])
bridge = Path(sys.argv[2])

patch_txt = (here / "ethrex.patch").read_text()
assert "cmd/ethrex/build.rs" in patch_txt
assert "crates/vm/levm/src/vm.rs" in patch_txt
assert "if state_mode_fast()" in patch_txt
assert 'include!("stateful.rs");' in patch_txt
assert "Fork::BPO2" in patch_txt

rs = (here / "stateful.rs").read_text()
assert "size_of::<StateMsg>() == 184" in rs
assert "size_of::<StateRet>() == 72" in rs
assert "size_of::<StateTx>() == 256" in rs
assert "size_of::<StateVtable>() == 18 * size_of::<usize>()" in rs
assert "fn state_run_v2(" in rs
assert "STATE_MODE_CACHE" in rs
assert "EVMC client database error" in rs
assert (bridge / "state_host.h").is_file()
print("  OK patch and FFI layout invariants")
PY

echo "==> [2/3] Compiling c-stateful TIMED bridge.o and running offline Rust FFI harness against real DSO"
"$CC" -O2 -Wall -Wextra -Werror -pthread -I"$BRIDGE_DIR" -c "$BRIDGE_DIR/clean.c" -o "$TMP/bridge.o"
CARGO_BUILD_JOBS=1 \
CARGO_TARGET_DIR="$TMP/target" \
STATEFUL_BRIDGE_OBJ="$TMP/bridge.o" \
    cargo build --offline --release --manifest-path "$HERE/tests/ffi-harness/Cargo.toml"

if ! BENCH_MODE=guillotine GUILLOTINE_EVMC="$DSO" \
    "$TMP/target/release/ethrex-stateful-ffi-harness" 2>"$TMP/rust.stderr"; then
    cat "$TMP/rust.stderr" >&2
    exit 1
fi
grep -q '^GUILLOTINE_RUN ' "$TMP/rust.stderr" || { echo "Missing GUILLOTINE_RUN receipt"; cat "$TMP/rust.stderr"; exit 1; }
python3 -E - "$TMP/rust.stderr" <<'PY'
import json, sys
for line in open(sys.argv[1]):
    if line.startswith("GUILLOTINE_RUN "):
        rec = json.loads(line[len("GUILLOTINE_RUN "):])
        assert rec["failures"] == 0, rec
        assert rec["compile_failures"] == 0, rec
        assert rec["compiled"] == 1, f"Expected 1 compile across sequential threads via LIFO pool, got {rec}"
        assert rec["native"] >= 7, f"Expected >=7 native frames (3+4 across threads), got {rec}"
        assert rec["contention"] == 0, rec
        print("  receipt:", line.strip())
        sys.exit(0)
raise SystemExit("GUILLOTINE_RUN not found")
PY

echo "==> [3/3] Checking AUDIT bridge.o link & COVERAGE JSONL with Rust FFI harness"
"$CC" -O2 -Wall -Wextra -Werror -pthread -I"$BRIDGE_DIR" -c "$BRIDGE_DIR/host.c" -o "$TMP/bridge_audit.o"
CARGO_BUILD_JOBS=1 \
CARGO_TARGET_DIR="$TMP/target-audit" \
STATEFUL_BRIDGE_OBJ="$TMP/bridge_audit.o" \
    cargo build --offline --release --manifest-path "$HERE/tests/ffi-harness/Cargo.toml"

if ! BENCH_MODE=guillotine GUILLOTINE_EVMC="$DSO" COVERAGE="$TMP/cov.jsonl" \
    "$TMP/target-audit/release/ethrex-stateful-ffi-harness" 2>"$TMP/rust_audit.stderr"; then
    cat "$TMP/rust_audit.stderr" >&2
    exit 1
fi
python3 -E - "$TMP/cov.jsonl" <<'PY'
import json, sys
rows = [json.loads(line) for line in open(sys.argv[1]) if line.strip()]
assert len(rows) >= 14, len(rows)
for r in rows:
    assert r["engine"] == "guillotine"
    assert r["wb"]["failures"] == 0
    assert len(r["callbacks"]) == 16
print(f"  audit JSONL validated ({len(rows)} records)")
PY

if [[ -n "${2:-}" ]]; then
    echo "==> Checking the patch against the pinned ethrex release"
    for mode in timed audit; do
        "$HERE/prepare.sh" "$2" "$TMP/$mode" "$mode"
        test -s "$TMP/$mode/bridge.o"
        cmp "$HERE/stateful.rs" "$TMP/$mode/crates/vm/levm/src/stateful.rs"
    done
    for path in cmd/ethrex/build.rs crates/vm/levm/src/vm.rs; do
        cmp "$TMP/timed/$path" "$TMP/audit/$path"
    done
fi

echo "==> ethrex/stateful verification PASSED"
