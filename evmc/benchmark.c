#define _POSIX_C_SOURCE 200809L
#include <dlfcn.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include "evmc_guillotine.h"

struct workload {
    const char *name;
    const uint8_t *code;
    size_t code_size;
    int64_t gas_used;
    uint8_t output[32];
};

#include "fixtures.inc"

struct engine {
    const char *label;
    void *library;
    struct evmc_vm *vm;
};

enum { ENGINE_COUNT = 3, ROUNDS = 12, WARMUP = 2000, CALLS_PER_SAMPLE = 3000 };

static void option(struct engine engine, const char *name, const char *value) {
    if (!engine.vm->set_option || engine.vm->set_option(engine.vm, name, value) != EVMC_SET_OPTION_SUCCESS) {
        fprintf(stderr, "%s rejected %s=%s\n", engine.label, name, value);
        exit(EXIT_FAILURE);
    }
}

static struct engine load(const char *path, const char *symbol, const char *label) {
    void *library = dlopen(path, RTLD_NOW | RTLD_LOCAL);
    if (!library) {
        fprintf(stderr, "%s\n", dlerror());
        exit(EXIT_FAILURE);
    }
    struct evmc_vm *(*create)(void) = (struct evmc_vm *(*)(void))dlsym(library, symbol);
    if (!create) {
        fprintf(stderr, "%s\n", dlerror());
        exit(EXIT_FAILURE);
    }
    struct evmc_vm *vm = create();
    if (!vm || vm->abi_version != EVMC_ABI_VERSION || !vm->execute || !vm->destroy ||
        !vm->get_capabilities || !(vm->get_capabilities(vm) & EVMC_CAPABILITY_EVM1)) {
        fprintf(stderr, "%s is not a compatible EVM1 plugin for EVMC ABI %d\n", label, EVMC_ABI_VERSION);
        exit(EXIT_FAILURE);
    }
    fprintf(stderr, "%s: %s %s (ABI %d)\n", label, vm->name, vm->version, vm->abi_version);
    return (struct engine){label, library, vm};
}

static void run(struct engine engine, const struct workload *workload, int calls) {
    const struct evmc_message msg = {
        .kind = EVMC_CALL,
        .gas = gas_limit,
        .recipient.bytes = {[18] = 0x10, [19] = 0x10},
        .sender.bytes = {[19] = 0xa0},
        .input_data = calldata,
        .input_size = sizeof(calldata),
        .code_address.bytes = {[18] = 0x10, [19] = 0x10},
    };
    for (int call = 0; call < calls; call++) {
        struct evmc_result result =
            engine.vm->execute(engine.vm, NULL, NULL, EVMC_OSAKA, &msg, workload->code, workload->code_size);
        bool valid = result.status_code == EVMC_SUCCESS && result.gas_left == gas_limit - workload->gas_used &&
                     result.gas_refund == 0 && result.output_data && result.output_size == sizeof(workload->output) &&
                     memcmp(result.output_data, workload->output, sizeof(workload->output)) == 0;
        if (result.release) result.release(&result);
        if (!valid) {
            fprintf(stderr, "%s failed %s: status=%d, gas_left=%lld, output_size=%zu\n",
                    engine.label, workload->name, result.status_code, (long long)result.gas_left, result.output_size);
            exit(EXIT_FAILURE);
        }
    }
}

static double elapsed(struct timespec start) {
    struct timespec end;
    if (clock_gettime(CLOCK_MONOTONIC, &end) != 0) {
        perror("clock_gettime");
        exit(EXIT_FAILURE);
    }
    return (double)(end.tv_sec - start.tv_sec) * 1e9 + (double)(end.tv_nsec - start.tv_nsec);
}

int main(int argc, char **argv) {
    if (argc != 3) {
        fprintf(stderr, "Usage: %s /path/to/libevmone.so /path/to/libguillotine_evmc.so\n", argv[0]);
        return EXIT_FAILURE;
    }
    struct engine engines[ENGINE_COUNT] = {
        load(argv[1], "evmc_create_evmone", "evmone-baseline"),
        load(argv[1], "evmc_create_evmone", "evmone-advanced"),
        load(argv[2], "evmc_create_guillotine", "guillotine"),
    };
    option(engines[1], "advanced", "true");
    option(engines[2], "fusion", "true");
    option(engines[2], "cold_tier0", "true");
    option(engines[2], "jit", "false");

    printf("workload,engine,round,calls,ns_per_call\n");
    for (size_t index = 0; index < sizeof(workloads) / sizeof(workloads[0]); index++) {
        const struct workload *workload = &workloads[index];
        for (int engine = 0; engine < ENGINE_COUNT; engine++) run(engines[engine], workload, WARMUP);
        for (int round = 0; round < ROUNDS; round++) {
            for (int offset = 0; offset < ENGINE_COUNT; offset++) {
                struct engine engine = engines[(round + offset) % ENGINE_COUNT];
                struct timespec start;
                if (clock_gettime(CLOCK_MONOTONIC, &start) != 0) {
                    perror("clock_gettime");
                    return EXIT_FAILURE;
                }
                run(engine, workload, CALLS_PER_SAMPLE);
                printf("%s,%s,%d,%d,%.3f\n", workload->name, engine.label, round + 1,
                       CALLS_PER_SAMPLE, elapsed(start) / CALLS_PER_SAMPLE);
            }
        }
    }
    for (int index = 0; index < ENGINE_COUNT; index++) {
        engines[index].vm->destroy(engines[index].vm);
        if (dlclose(engines[index].library) != 0) {
            fprintf(stderr, "%s\n", dlerror());
            return EXIT_FAILURE;
        }
    }
    return EXIT_SUCCESS;
}
