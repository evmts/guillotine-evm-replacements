#!/usr/bin/env bash
# Overlay only the pinned benchmark adapter files on a fresh Guillotine export.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
src=${1:?usage: prepare.sh guillotine-repo new-output-directory}
out=${2:?provide a new output directory}
pin=bca6022b68430c50177df346286a5ad6cf8e9655
git -C "$src" cat-file -e "$pin^{commit}"
mkdir -- "$out"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Reuse the reviewed frame, writeback and witness patches without changing
# their historical export. Only the files in the manifest may cross over.
bash "$here/../prepare.sh" engine "$src" "$tmp/seed"
git -C "$src" archive "$pin" | tar -x -C "$out"
mkdir -p "$out/test/jit"
git -C "$src" archive "$pin:test/jit" | tar -x -C "$out/test/jit"
git -C "$src" show "$pin:test/evmc_test.zig" >"$out/test/evmc_test.zig"
while read -r digest file; do
    case "$file" in
        src/witness_api.zig) source_file=src/evmc_c_api.zig ;;
        src/witness_host_db.zig) source_file=src/evmc_host_db.zig ;;
        *) source_file="$file" ;;
    esac
    cp "$tmp/seed/$source_file" "$out/$file"
done <"$here/seed.sha256"
(
    cd "$out"
    # Zero-context diff. Check every input and output, including unchanged helpers.
    shasum -a 256 -c "$here/seed.sha256"
    git apply --no-index --unidiff-zero --whitespace=error "$here/port.patch"
    shasum -a 256 -c "$here/engine.sha256"
)
echo "Prepared witness adapter for $pin"
