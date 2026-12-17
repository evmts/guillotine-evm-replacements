#include "witness_code.h"
#include <dlfcn.h>
#include <pthread.h>
#include <stdlib.h>
#include <string.h>

typedef int (*begin_fn)(int);
typedef int (*hash_fn)(const uint8_t *, size_t, uint8_t *);
typedef int (*end_fn)(uint64_t *);

static pthread_once_t once = PTHREAD_ONCE_INIT;
typedef int (*owned_fn)(const uint8_t *, size_t, uint8_t *, void *, witness_release);
static owned_fn own_code;
static begin_fn begin_code;
static hash_fn hash_code;
static end_fn end_code;
static int mode = -1;
static _Thread_local int active;
static _Thread_local uint64_t prepared;

/* The driver loads exactly one provider per process. Keep it alive as long
 * as the normal VM's library handle. Invalid opt-ins fail qualification. */
static void load_provider(void) {
    const char *value = getenv("GUILLOTINE_WITNESS_CODE");
    if (!value || !strcmp(value, "off")) {
        mode = 0;
        return;
    }
    int selected;
    if (!strcmp(value, "share")) selected = 1;
    else if (!strcmp(value, "verify")) selected = 2;
    else if (!strcmp(value, "hash")) selected = 3;
    else if (!strcmp(value, "retain")) selected = 4;
    else if (!strcmp(value, "audit")) selected = 5;
    else return;

    const char *file = getenv("GUILLOTINE_EVMC_LIB");
    const char *evmc = getenv("GUILLOTINE_EVMC");
    if (selected == 3 && getenv("GUILLOTINE_WITNESS_HASH_LIB")) {
        file = getenv("GUILLOTINE_WITNESS_HASH_LIB");
    } else if (!file || !evmc || strcmp(file, evmc)) {
        return;
    }
    if (!file || !*file) return;
    void *handle = dlopen(file, RTLD_LOCAL | RTLD_NOW);
    if (!handle) return;
    begin_code = (begin_fn)dlsym(handle, "guillotine_evmc_witness_begin_v1");
    hash_code = (hash_fn)dlsym(handle, "guillotine_evmc_witness_hash_v1");
    end_code = (end_fn)dlsym(handle, "guillotine_evmc_witness_end_v1");
    if (selected >= 4) {
        own_code = (owned_fn)dlsym(handle, "guillotine_evmc_witness_owned_v1");
        if (!own_code) return;
    }
    if (begin_code && hash_code && end_code) mode = selected;
}

int witness_code_begin(void) {
    if (active || pthread_once(&once, load_provider) || mode < 0) return -1;
    if (mode && !begin_code(mode)) return -1;
    prepared = 0;
    active = 1;
    return mode;
}

int witness_code_hash(const uint8_t *data, size_t len, uint8_t digest[32]) {
    if (!active || !mode) return 0;
    if ((!data && len) || !digest || !hash_code(data, len, digest)) return -1;
    ++prepared;
    return mode;
}

int witness_code_end(uint64_t counts[5]) {
    if (!active || !counts) return 0;
    active = 0;
    memset(counts, 0, 5 * sizeof(*counts));
    if (!mode) return 1;
    if (!end_code(counts)) return 0;
    return counts[0] == prepared && counts[1] + counts[2] == counts[3] &&
           (mode != 3 || !counts[3]);
}


int witness_code_mode(void) {
    return active ? mode : 0;
}

int witness_code_owned(const uint8_t *data, size_t len, uint8_t digest[32],
                       void *owner, witness_release release) {
    if (!active || mode < 4 || (!data && len) || !digest || !owner || !release)
        return 0;
    int result = own_code(data, len, digest, owner, release);
    if (result == 1 || result == 2) ++prepared;
    return result;
}
