#!/usr/bin/env bash
set -euo pipefail
if [ "$BESU_OFFICIAL_ENGINE" = "guillotine" ]; then
    case "${1:-}" in
        --code=0x606060405263*) fixture=divadd ;;
        --code=0x6060604052600035*) fixture=divadd_unr100 ;;
        *) echo "Unknown official Besu workload" >&2; exit 1 ;;
    esac
    export BESU_OFFICIAL_EVMC_LIBRARY="$BESU_OFFICIAL_BUILD/libistanbul_evmc.so"
    export BESU_OFFICIAL_FIXTURE="$BESU_OFFICIAL_BUILD/generated/$fixture.fixture"
else
    unset BESU_OFFICIAL_EVMC_LIBRARY BESU_OFFICIAL_FIXTURE
fi
exec java --enable-native-access=ALL-UNNAMED \
    -cp "$BESU_OFFICIAL_BUILD/classes:$BESU_OFFICIAL_HOME/lib/*" \
    org.hyperledger.besu.evmtool.EvmTool "$@"
