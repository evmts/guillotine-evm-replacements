#ifndef GUILLOTINE_TIER2_H
#define GUILLOTINE_TIER2_H
#include <stdbool.h>
#include <stdint.h>
#ifdef __cplusplus
extern "C" {
#endif
struct evmc_vm;
struct guillotine_evmc_stats {
    uint64_t jit_supported, jit_enabled, keccak_cache, call_threshold;
    uint64_t native_frames, compiled, interpreted_frames, compile_failures;
    uint64_t unhashed_frames, contention_frames;
};
/* NULL vm gives process totals across all instances, including destroyed workers.
 * jit_enabled is UINT64_MAX for process totals. Read config from a real vm. */
bool guillotine_evmc_get_stats(struct evmc_vm *vm, struct guillotine_evmc_stats *out);
int guillotine_evmc_keccak_cache_state(void);
#ifdef __cplusplus
}
#endif
#endif
