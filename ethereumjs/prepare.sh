#!/bin/sh
set -eu

: "${GUILLOTINE_SRC_DIR:?Set GUILLOTINE_SRC_DIR to the pinned Guillotine checkout}"
sdk="$GUILLOTINE_SRC_DIR/sdks/typescript"
output="$(pwd)/build/guillotine.mjs"
mkdir -p build
(
    cd "$sdk"
    bun install --ignore-scripts --frozen-lockfile --production
    bun build src/index.ts --target=bun --outfile "$output"
)
