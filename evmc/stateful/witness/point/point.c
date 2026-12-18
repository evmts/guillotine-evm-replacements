#include "point.h"
#include <dlfcn.h>
#include <pthread.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef int (*point_fn)(const unsigned char *, const unsigned char *,
                        const unsigned char *, const unsigned char *);
static pthread_once_t configure = PTHREAD_ONCE_INIT;
static pthread_once_t load = PTHREAD_ONCE_INIT;
static enum { CLIENT, POINT, BOTH } mode;
static point_fn verify;
static _Atomic unsigned requested, checked, accepted, rejected;

static void fail(const char *message) {
    fprintf(stderr, "point verifier: %s\n", message);
    abort();
}

static void configure_mode(void) {
    const char *name = getenv("GUILLOTINE_POINT_MODE");
    if (!name || !strcmp(name, "client")) mode = CLIENT;
    else if (!strcmp(name, "point")) mode = POINT;
    else if (!strcmp(name, "both")) mode = BOTH;
    else fail("unknown verification mode");
}

static void load_provider(void) {
    const char *path = getenv("GUILLOTINE_POINT_LIB");
    if (!path || path[0] != '/') fail("absolute library path required");
    void *handle = dlopen(path, RTLD_NOW | RTLD_LOCAL);
    if (!handle) fail("could not load provider");
    verify = (point_fn)dlsym(handle, "guillotine_verify_point_v1");
    if (!verify) fail("missing point verification export");
    // Same lifetime as the witness driver. Keep the handle for all threads.
}

int witness_point_query(const unsigned char *commitment, const unsigned char *z,
                        const unsigned char *y, const unsigned char *proof) {
    if (pthread_once(&configure, configure_mode)) fail("could not configure");
    atomic_fetch_add(&requested, 1);
    if (mode == CLIENT) return -1;
    if (pthread_once(&load, load_provider)) fail("could not initialize");
    int result = verify(commitment, z, y, proof);
    if (result != 0 && result != 1) fail("provider failure");
    atomic_fetch_add(&checked, 1);
    return mode == BOTH ? 2 + result : result;
}

void witness_point_record(int request, int valid) {
    if (valid != 0 && valid != 1) fail("invalid client result");
    int expected = mode == CLIENT ? -1 : mode == POINT ? valid : 2 + valid;
    if (request != expected) fail("proof verification disagreed");
    if (valid) atomic_fetch_add(&accepted, 1);
    else atomic_fetch_add(&rejected, 1);
}

void witness_point_report(void) {
    if (pthread_once(&configure, configure_mode)) fail("could not configure");
    unsigned total = atomic_load(&requested), proofs = atomic_load(&checked);
    unsigned ok = atomic_load(&accepted), bad = atomic_load(&rejected);
    if (total != ok + bad || proofs != (mode == CLIENT ? 0 : total))
        fail("incomplete proof accounting");
    fprintf(stderr, "POINT %s %u %u %u %u\n",
            mode == CLIENT ? "client" : mode == POINT ? "point" : "both",
            total, proofs, ok, bad);
}
