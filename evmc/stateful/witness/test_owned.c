#include <assert.h>
#include <string.h>
#include "witness_code.h"

static uint8_t code[128] = {1};
static int released;
static void release(void *owner) {
    assert(owner == code);
    assert(witness_code_mode() == 0);
    uint64_t counts[5];
    assert(witness_code_begin() == -1);
    assert(!witness_code_end(counts));
    ++released;
}

int main(void) {
    uint64_t counts[5];
    uint8_t digest[32];
    assert(!witness_code_owned(code, sizeof code, digest, code, release));
    for (int block = 1; block <= 3; ++block) {
        int mode = witness_code_begin();
        assert(mode == 4 || mode == 5);
        assert(witness_code_mode() == mode);
        assert(witness_code_hash(code, sizeof code, digest) == -1);
        assert(!witness_code_owned(code, sizeof code, digest, code, NULL));
        assert(witness_code_owned(NULL, 0, digest, code, release) == 1);
        assert(witness_code_owned(code, sizeof code, digest, code, release) == 2);
        assert(released == block - 1);
        assert(witness_code_end(counts));
        assert(counts[0] == 2 && counts[3] == 0);
        assert(released == block);
        code[0]++;
    }
}
