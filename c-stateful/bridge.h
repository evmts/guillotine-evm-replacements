#include "writeback.h"
static int wb_control;
static guillotine_bind_v1 wb_bind;
static __typeof__(&guillotine_evmc_writeback_stats_v1) wb_read;
#ifndef STATE_TIMED
static _Thread_local uint64_t wb_loads, wb_applies, wb_records;
#endif

static int wb_load(void *ctx, const uint8_t *a, const uint8_t *k, uint8_t *original, uint8_t *current) {
    H *h = ctx;
    int warm;
    if (__builtin_expect(h->vt != NULL, 1)) {
        warm = h->vt->wb_load(h->user, a, k, original, current);
    } else {
        uint8_t pair[64];
        int64_t w = h->send(h->user, 16, a, k, pair, 0, 0);
        if (w != 0 && w != 1) return -1;
        memcpy(original, pair, 32);
        memcpy(current, pair + 32, 32);
        warm = (int)w;
    }
    if (warm != 0 && warm != 1) return -1;
    AUDIT(wb_loads++);
    return warm;
}

static int wb_apply(void *ctx, const uint8_t *a, const uint8_t *records, size_t count) {
    if (!count || count > 64) return 0;
    H *h = ctx;
    int ok;
    if (__builtin_expect(h->vt != NULL, 1)) {
        ok = h->vt->wb_apply(h->user, a, records, count);
    } else {
        ok = h->send(h->user, 17, a, records, NULL, count, 0) == 1;
    }
    if (ok != 1) return 0;
    AUDIT(wb_applies++);
    AUDIT(wb_records += count);
    return 1;
}

static void wb_init(void *image) {
    const char *profile = getenv("WB_PROFILE");
    REQUIRE(!profile || !strcmp(profile, "writeback") || !strcmp(profile, "control"));
    wb_control = profile && !strcmp(profile, "control");
    wb_bind = dlsym(image, "guillotine_evmc_writeback_v1");
    wb_read = dlsym(image, "guillotine_evmc_writeback_stats_v1");
    REQUIRE(wb_bind && wb_read);
}

static void wb_configure(struct evmc_vm *vm) {
    struct guillotine_wb_stats_v1 s = {0};
    REQUIRE(vm->set_option(vm, "writeback_empty", "0") == EVMC_SET_OPTION_SUCCESS);
    if (wb_control) {
        REQUIRE(vm->set_option(vm, "writeback", "0") == EVMC_SET_OPTION_SUCCESS);
        REQUIRE(wb_read(vm, &s) == 1 && !s.enabled && !s.batched && !s.frames && !s.failures);
        return;
    }
    REQUIRE(wb_bind(vm, wb_load, wb_apply) == 1);
    REQUIRE(vm->set_option(vm, "writeback", "1") == EVMC_SET_OPTION_SUCCESS);
    REQUIRE(vm->set_option(vm, "writeback_batch", "1") == EVMC_SET_OPTION_SUCCESS);
    REQUIRE(wb_read(vm, &s) == 1 && s.enabled == 1 && s.batched == 1 && !s.frames && !s.failures);
}

#ifndef STATE_TIMED
static void wb_report(struct evmc_vm *vm, FILE *f) {
    struct guillotine_wb_stats_v1 s = {0};
    if (wb_control) {
        REQUIRE(wb_read(vm, &s) == 1 && !s.enabled && !s.batched && !s.frames && !s.failures);
        fprintf(f, "\"wb\":null,");
        return;
    }
    REQUIRE(wb_read(vm, &s) == 1 && s.enabled == 1 && s.batched == 1 && !s.failures && s.frames);
    fprintf(f,
            "\"wb\":{\"loads\":%" PRIu64 ",\"applies\":%" PRIu64 ",\"records\":%" PRIu64
            ",\"vm_frames\":%" PRIu64 ",\"misses\":%" PRIu64 ",\"hits\":%" PRIu64
            ",\"stores\":%" PRIu64 ",\"batches\":%" PRIu64 ",\"published\":%" PRIu64
            ",\"barriers\":%" PRIu64 ",\"discarded\":%" PRIu64 ",\"failures\":%" PRIu64
            ",\"peak\":%" PRIu64 "},",
            wb_loads, wb_applies, wb_records, s.frames, s.misses, s.hits, s.stores, s.batches,
            s.published, s.barriers, s.discarded, s.failures, s.peak_slots);
    wb_loads = wb_applies = wb_records = 0;
}
#endif
