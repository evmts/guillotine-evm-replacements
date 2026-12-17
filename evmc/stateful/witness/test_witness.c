#include "witness_code.h"
#include <assert.h>
#include <pthread.h>
#include <string.h>

static void *one_block(void *arg) {
    int mode = *(int *)arg;
    uint64_t counts[5];
    uint8_t out[32];
    static const uint8_t empty[] = {
        0xc5,0xd2,0x46,0x01,0x86,0xf7,0x23,0x3c,0x92,0x7e,0x7d,0xb2,0xdc,0xc7,0x03,0xc0,
        0xe5,0x00,0xb6,0x53,0xca,0x82,0x27,0x3b,0x7b,0xfa,0xd8,0x04,0x5d,0x85,0xa4,0x70
    };
    assert(!witness_code_end(counts));
    assert(!witness_code_hash(NULL, 0, out));
    assert(witness_code_begin() == mode);
    if (mode < 0) return NULL;
    assert(witness_code_begin() == -1);
    if (mode) {
        assert(witness_code_hash(NULL, 1, out) == -1);
        assert(witness_code_hash(NULL, 0, NULL) == -1);
    }
    assert(witness_code_hash(NULL, 0, out) == mode);
    if (mode) assert(!memcmp(out, empty, 32));
    assert(witness_code_end(counts));
    assert(counts[0] == (mode != 0));
    for (int i = 1; i < 5; ++i) assert(!counts[i]);
    assert(!witness_code_end(counts));
    return NULL;
}

int main(int argc, char **argv) {
    assert(argc == 2);
    int mode = *argv[1] == '-' ? -1 : *argv[1] - '0';
    assert(witness_code_begin() == mode);
    pthread_t thread;
    assert(!pthread_create(&thread, NULL, one_block, &mode));
    assert(!pthread_join(thread, NULL));
    uint64_t counts[5];
    if (mode >= 0) {
        assert(witness_code_end(counts));
        assert(counts[0] == 0);
    }
    one_block(&mode);
}
