#include <stddef.h>
#include <stdint.h>
#include <string.h>

#include "evmc_guillotine.h"

struct evmc_vm *prague_vm_create(void)
{
    struct evmc_vm *vm = evmc_create_guillotine();
    if (vm == NULL)
        return NULL;

    if (vm->abi_version != 12 ||
        vm->set_option(vm, "fusion", "1") != EVMC_SET_OPTION_SUCCESS ||
        vm->set_option(vm, "cold_tier0", "1") != EVMC_SET_OPTION_SUCCESS ||
        vm->set_option(vm, "jit", "0") != EVMC_SET_OPTION_SUCCESS) {
        vm->destroy(vm);
        return NULL;
    }
    return vm;
}

void prague_vm_destroy(struct evmc_vm *vm)
{
    vm->destroy(vm);
}

/* The Python adapter admits two pure frames. The caller owns a 32-byte output. */
int64_t prague_vm_run(struct evmc_vm *vm, const uint8_t *code, size_t code_size,
                      const uint8_t *input, size_t input_size, int64_t gas,
                      uint8_t *output)
{
    struct evmc_message message = {
        .kind = EVMC_CALL,
        .gas = gas,
        .input_data = input,
        .input_size = input_size,
    };
    struct evmc_result result = vm->execute(vm, NULL, NULL, EVMC_PRAGUE, &message,
                                           code, code_size);
    int64_t left = -1;
    if (result.status_code == EVMC_SUCCESS && result.gas_left >= 0 &&
        result.gas_left <= gas && result.gas_refund == 0 &&
        result.output_size == 32 && result.output_data != NULL) {
        memcpy(output, result.output_data, 32);
        left = result.gas_left;
    }
    if (result.release != NULL)
        result.release(&result);
    return left;
}
