// Run once per fresh process. Include the implementation to measure the
// client's actual loader and cold worker checks without exporting test hooks.
#define STATE_TIMED 1
#include "../host.c"
#include <time.h>

static uint64_t now_ns(void) {
    struct timespec t;
    REQUIRE(clock_gettime(CLOCK_MONOTONIC, &t) == 0);
    return (uint64_t)t.tv_sec * UINT64_C(1000000000) + (uint64_t)t.tv_nsec;
}

int main(void) {
    REQUIRE(state_mode());
    uint64_t start = now_ns();
    struct evmc_vm *vm = checkout_vm();
    uint64_t end = now_ns();
    REQUIRE(vm && end > start && cache_state() == 0);
    checkin_vm(vm);
    destroy_vm_pool();
    printf("first_checkout_ns=%" PRIu64 "\n", end - start);
    return 0;
}
