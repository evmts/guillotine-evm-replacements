#!/usr/bin/env bash
# Run from any directory. Only write to a newly created output directory.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
if [[ $# -ne 3 ]]; then
    echo "usage: $0 reth-2.12.1.tar.gz evm2-1.0.0.crate new-directory" >&2
    exit 2
fi
python3 - "$1" "$2" <<'PY'
import hashlib
import sys
from pathlib import Path

pins = [
    "b761026be9a840b7ea14d979322157ab03087f5dcbdbfae05fe0ad8e6b4e6d45",
    "98278115ebae2ab2e5c169e55fdb5698f23ec1aef3438e62b94e24171a9cf646",
]
for filename, expected in zip(sys.argv[1:], pins):
    if hashlib.sha256(Path(filename).read_bytes()).hexdigest() != expected:
        raise SystemExit(f"unexpected archive digest for {filename}")
PY
mkdir -- "$3"
out=$(cd "$3" && pwd)
tar -xzf "$1" -C "$out"
tar -xzf "$2" -C "$out"
cd "$out"
git apply --no-index --whitespace=error "$here/strict.patch"
{
    cat "$here/host.rs"
    printf '\n}\n'
} >>reth-2.12.1/crates/ethereum/evm/src/factory.rs
cc -O3 -Wall -Werror -I"$here/../../evmc/stateful" -I"$here/../../go-stateful" \
   -c "$here/bridge.c" -o frame.o
ar rcs libframe.a frame.o
export FRAME_LIB_DIR="$out"
cd reth-2.12.1
export CARGO_TARGET_DIR="${CARGO_TARGET_DIR:-$out/target}"
# Stable Rust release dispatch on arm64 and x86_64. Never inherit a benchmark override.
export EVM2_DISPATCH_BACKEND=match
rustc -Vv > "$out/rustc.txt"
export CARGO_PROFILE_RELEASE_LTO=false
export CARGO_PROFILE_RELEASE_DEBUG=false
cargo build --locked --release -p reth --bin reth --no-default-features \
    --features asm-keccak,keccak-cache-global,portable,min-trace-logs,jemalloc
cp "$CARGO_TARGET_DIR/release/reth" "$out/reth-stateful"
