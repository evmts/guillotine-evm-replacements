#include "guillotine.h"
#include <string.h>

static const uint8_t contract[20] = {[18] = 0x10, [19] = 0x10};

EvmHandle *example_create(const uint8_t *code, size_t len, bool jit) {
    const BlockInfoFFI block = {.chain_id = 1, .gas_limit = 30000000};
    GuillotineExecutionOptions options;
    guillotine_execution_options_default(&options);
    options.enable_cold_tier0 = false;
    options.enable_fusion = true;
    options.enable_jit = jit;
    options.jit_hot_threshold = 2;

    if (jit && !guillotine_jit_supported()) return NULL;
    EvmHandle *vm = guillotine_evm_create_with_options(&block, &options);
    if (!vm) return NULL;
    if (guillotine_set_code(vm, contract, code, len)) return vm;
    guillotine_evm_destroy(vm);
    return NULL;
}

void example_destroy(EvmHandle *vm) {
    guillotine_evm_destroy(vm);
}

bool example_execute(
    EvmHandle *vm, const uint8_t *input, size_t input_len, uint64_t gas,
    uint8_t output[32], uint64_t *gas_left
) {
    const CallParams call = {
        .caller = {[19] = 0xa0},
        .to = {[18] = 0x10, [19] = 0x10},
        .input = input,
        .input_len = input_len,
        .gas = gas,
    };
    EvmResult *result = guillotine_call(vm, &call);
    if (!result) return false;
    const bool valid = result->success && result->output && result->output_len == 32 &&
        result->logs_len == 0 && result->selfdestructs_len == 0;
    if (valid) {
        memcpy(output, result->output, 32);
        *gas_left = result->gas_left;
    }
    guillotine_free_result(result);
    return valid;
}

bool example_verify_jit(EvmHandle *vm) {
    GuillotineJitStats stats = {0};
    return guillotine_get_jit_stats(vm, &stats) && stats.native_frames > 0 &&
        stats.compile_failures == 0;
}
