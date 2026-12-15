// Release adapter. No per-frame audit, trace, file I/O or additional VM executions.
#define STATE_TIMED 1
#include "host.c"

// Counters already maintained by the shared library. Read once on normal
// teardown, after the Engine API run. Missing receipts invalidate the arm.
static void __attribute__((destructor)) aggregate_stats(void) {
    if (!lib) return;
    struct guillotine_evmc_stats tier = {0};
    struct guillotine_wb_stats_v1 wb = {0};
    REQUIRE(read_stats && read_stats(NULL, &tier));
    REQUIRE(wb_read && wb_read(NULL, &wb) == 1);
    fprintf(stderr,
            "GUILLOTINE_RUN {\"native\":%" PRIu64 ",\"compiled\":%" PRIu64
            ",\"interpreted\":%" PRIu64 ",\"compile_failures\":%" PRIu64
            ",\"unhashed\":%" PRIu64 ",\"contention\":%" PRIu64
            ",\"frames\":%" PRIu64 ",\"published\":%" PRIu64
            ",\"discarded\":%" PRIu64 ",\"failures\":%" PRIu64 "}\n",
            tier.native_frames, tier.compiled, tier.interpreted_frames, tier.compile_failures,
            tier.unhashed_frames, tier.contention_frames, wb.frames, wb.published,
            wb.discarded, wb.failures);
    destroy_vm_pool();
}
