#include <stddef.h>
#include <stdint.h>
#include <string.h>

#include "evmc_guillotine.h"
#ifdef PURE_HOSTED
#include "pure_host.h"
#endif

/* One VM per benchmark worker. The caller must release it after all calls. */
struct evmc_vm *pure_evm_new(void)
{
    struct evmc_vm *vm = evmc_create_guillotine();
    if (vm == NULL)
        return NULL;
    if (vm->abi_version != 12 ||
        vm->set_option(vm, "fusion", "1") != EVMC_SET_OPTION_SUCCESS ||
        vm->set_option(vm, "cold_tier0", "1") != EVMC_SET_OPTION_SUCCESS ||
#ifdef PURE_HOSTED
        vm->set_option(vm, "host_journal", "1") != EVMC_SET_OPTION_SUCCESS ||
        vm->set_option(vm, "jit", "1") != EVMC_SET_OPTION_SUCCESS) {
#else
        vm->set_option(vm, "jit", "0") != EVMC_SET_OPTION_SUCCESS) {
#endif
        vm->destroy(vm);
        return NULL;
    }
    return vm;
}

void pure_evm_free(struct evmc_vm *vm)
{
    if (vm == NULL)
        return;
#ifdef PURE_HOSTED
    struct guillotine_evmc_stats t;
    if (!guillotine_evmc_get_stats(vm, &t) || !t.jit_enabled || t.compile_failures ||
        t.unhashed_frames || t.contention_frames)
        abort();
    fprintf(stderr, "Hosted frames native=%" PRIu64 " interpreted=%" PRIu64 " compiled=%" PRIu64 "\n",
            t.native_frames, t.interpreted_frames, t.compiled);
#endif
    vm->destroy(vm);
}

/* Only the two harnesses' prevalidated Osaka fixture reaches this function.
 * The output is caller-owned and must have room for one 32-byte word. */
int64_t pure_evm_run(struct evmc_vm *vm, const uint8_t *code, size_t code_size,
                     const uint8_t *input, size_t input_size, int64_t gas,
                     uint8_t *output)
{
    struct evmc_message message = {
        .kind = EVMC_CALL,
        .gas = gas,
        .input_data = input,
        .input_size = input_size,
    };
#ifdef PURE_HOSTED
    struct evmc_result result = guillotine_evmc_execute_into_v1(
        vm, &guard, NULL, EVMC_OSAKA, &message, code, code_size, output, 32);
#else
    struct evmc_result result = vm->execute(vm, NULL, NULL, EVMC_OSAKA, &message,
                                           code, code_size);
#endif
    int64_t left = -1;
    if (result.status_code == EVMC_SUCCESS && result.gas_left >= 0 &&
        result.gas_left <= gas && result.gas_refund == 0 &&
        result.output_size == 32 && result.output_data != NULL) {
        if (result.output_data != output)
            memcpy(output, result.output_data, 32);
        left = result.gas_left;
    }
    if (result.release != NULL)
        result.release(&result);
    return left;
}
