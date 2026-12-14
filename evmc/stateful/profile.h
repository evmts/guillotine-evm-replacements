#ifndef GUILLOTINE_PROFILE_V1_H
#define GUILLOTINE_PROFILE_V1_H
#include <stdint.h>
#ifdef __cplusplus
extern "C" {
#endif
struct evmc_vm;
struct guillotine_profile_v1 {
    uint64_t kc_entries,kc_entry_bytes,kc_input_limit,kc_enabled,jit_enabled,
             call_count,threshold,min_code_bytes,capacity,gas_min,gas_per_byte,
             compile_floor_bytes,fusion,cold_tier0,bg_workers,llvm_threshold;
};
int guillotine_evmc_nonllvm_v1(void);
uint64_t guillotine_evmc_tier1_entries_v1(void);
int guillotine_evmc_profile_v1(struct evmc_vm*,struct guillotine_profile_v1*);
#ifdef __cplusplus
}
#endif
#endif
