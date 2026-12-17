#ifndef GUILLOTINE_BENCH_WITNESS_CODE_H
#define GUILLOTINE_BENCH_WITNESS_CODE_H
#include <stddef.h>
#include <stdint.h>

/* One synchronous validation per OS thread. begin/hash return the mode
 * (0 = normal host, 1 = share, 2 = recheck, 3 = hash only,
 * 4 = retain immutable Bytes, 5 = retain and recheck), or -1 on error.
 * Only witness_code_owned may retain a strong reference until end. end returns 1 on success.
 * counts are prepared codes, hits, misses, lookups and reused bytes. */
int witness_code_begin(void);
int witness_code_hash(const uint8_t *data, size_t len, uint8_t digest[32]);
int witness_code_end(uint64_t counts[5]);
/* Only for immutable, strongly owned Rust Bytes. The caller must keep the
 * bytes immutable and live until release. Return 2 transfers one reference
 * to the engine, 1 computes a digest without transfer, 0 is an error. */
typedef void (*witness_release)(void *);
int witness_code_mode(void);
int witness_code_owned(const uint8_t *data, size_t len, uint8_t digest[32],
                       void *owner, witness_release release);
#endif
