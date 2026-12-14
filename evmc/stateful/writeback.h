#ifndef GUILLOTINE_WRITEBACK_V1_H
#define GUILLOTINE_WRITEBACK_V1_H
#include <stdint.h>
#include <stddef.h>
#ifdef __cplusplus
extern "C" {
#endif
struct evmc_vm;
/* All byte arrays are big-endian, borrowed for the duration of the synchronous call.
   ctx is the current EVMC host context. Access and journal warmth exactly once.
   Write transaction-original and current values. Return 0 cold, 1 warm, -1 failure. */
typedef int (*guillotine_load_v1)(void *ctx, const uint8_t address[20],
    const uint8_t key[32], uint8_t original[32], uint8_t current[32]);
/* count 1..64. Each record is key || expected_current || next, 96 bytes.
   Apply in the host journal, checking current. Return 1 success, 0 fatal.
   Never apply gas/refund adjustments here. Host rolls back on any failure. */
typedef int (*guillotine_apply_v1)(void *ctx, const uint8_t address[20],
    const uint8_t *records, size_t count);
typedef int (*guillotine_bind_v1)(struct evmc_vm *,guillotine_load_v1,guillotine_apply_v1);
/* After host_journal=1, BEFORE first execute, once per handle. load mandatory.
   apply NULL explicitly selects standard EVMC set_storage for net changes.
   Return 1 success, 0 rejected. Benchmark clients require non-null apply. */
int guillotine_evmc_writeback_v1(struct evmc_vm *,guillotine_load_v1,guillotine_apply_v1);
struct guillotine_wb_stats_v1 {
    uint64_t enabled, batched, frames, misses, hits, stores, batches, published,
             barriers, discarded, failures, peak_slots;
};
/* Supply a handle for config and stats. NULL handle aggregates counts only. */
int guillotine_evmc_writeback_stats_v1(struct evmc_vm *,struct guillotine_wb_stats_v1 *);
#ifdef __cplusplus
}
#endif
#endif
