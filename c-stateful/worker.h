/* Include after the client's EVMC ABI definitions. Pass the actual dlopen
 * handle and a newly configured, batch-bound VM before its first execution.
 * Option return values use EVMC_SET_OPTION_SUCCESS == 0. No bytecode runs. */
#pragma once
#include <dlfcn.h>
#include <stdlib.h>
#include <string.h>
#include "profile.h"
#include "writeback.h"
static inline int check_guillotine_worker(void *lib, struct evmc_vm *vm) {
    if (!lib || !vm || vm->abi_version != 12 || !vm->set_option || getenv("GUILLOTINE_NO_KECCAK_CACHE")) return 0;
    typedef int (*flag_fn)(void);
    typedef uint64_t (*limit_fn)(void);
    typedef int (*profile_fn)(struct evmc_vm *, struct guillotine_profile_v1 *);
    typedef int (*wb_fn)(struct evmc_vm *, struct guillotine_wb_stats_v1 *);
    flag_fn nonllvm = (flag_fn)dlsym(lib, "guillotine_evmc_nonllvm_v1");
    flag_fn cold = (flag_fn)dlsym(lib, "guillotine_evmc_keccak_cache_state");
    limit_fn limit = (limit_fn)dlsym(lib, "guillotine_evmc_memory_limit_v1");
    profile_fn profile = (profile_fn)dlsym(lib, "guillotine_evmc_profile_v1");
    wb_fn wb = (wb_fn)dlsym(lib, "guillotine_evmc_writeback_stats_v1");
    const struct guillotine_profile_v1 wanted = {131072, 128, 87, 1, 1, 0, 2, 256, 2048, 500000, 512, 512, 1, 1, 0, 0};
    struct guillotine_profile_v1 got;
    struct guillotine_wb_stats_v1 stats;
    return nonllvm && cold && limit && profile && wb && nonllvm() == 1 && cold() == 0 &&
           limit() == 104857600 && vm->set_option(vm, "keccak_cache_entries", "131072") == 0 &&
           vm->set_option(vm, "writeback_empty", "0") == 0 && profile(vm, &got) == 1 &&
           !memcmp(&got, &wanted, sizeof got) && wb(vm, &stats) == 1 && stats.enabled == 1 &&
           stats.batched == 1 && !stats.frames && !stats.failures && cold() == 0;
}
