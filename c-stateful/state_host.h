#ifndef C_STATEFUL_HOST_H
#define C_STATEFUL_HOST_H

#include <stddef.h>
#include <stdint.h>
#include "evmc_guillotine.h"

#ifdef __cplusplus
extern "C" {
#endif

typedef struct StateTx {
    evmc_bytes32 price;
    evmc_address origin;
    evmc_address coinbase;
    int64_t number;
    int64_t timestamp;
    int64_t limit;
    evmc_bytes32 randao;
    evmc_bytes32 chain;
    evmc_bytes32 base;
    evmc_bytes32 blob;
    const evmc_bytes32 *hashes;
    size_t count;
    const evmc_bytes32 *initcodes;
    size_t initcount;
} StateTx;

#if defined(__STDC_VERSION__) && __STDC_VERSION__ >= 201112L
_Static_assert(sizeof(StateTx) == 256, "StateTx must match EVMC v12 tx_context layout");
#endif

typedef int64_t (*state_dispatch_fn)(
    void *user, int id, const void *a, const void *b, void *out, size_t x, size_t y);

typedef struct StateVtable {
    int (*wb_load)(void *user, const uint8_t addr[20], const uint8_t key[32],
                   uint8_t original[32], uint8_t current[32]);
    int (*wb_apply)(void *user, const uint8_t addr[20], const uint8_t *records, size_t count);
    void (*call)(void *user, const struct evmc_message *msg, struct evmc_result *out);
    void (*tx_context)(void *user, StateTx *out);
    int (*access_account)(void *user, const uint8_t addr[20]);
    int (*account_exists)(void *user, const uint8_t addr[20]);
    void (*get_balance)(void *user, const uint8_t addr[20], uint8_t out[32]);
    size_t (*get_code_size)(void *user, const uint8_t addr[20]);
    void (*get_code_hash)(void *user, const uint8_t addr[20], uint8_t out[32]);
    size_t (*copy_code)(void *user, const uint8_t addr[20], size_t offset, uint8_t *buf, size_t size);
    int (*selfdestruct)(void *user, const uint8_t addr[20], const uint8_t beneficiary[20]);
    void (*get_block_hash)(void *user, int64_t number, uint8_t out[32]);
    void (*emit_log)(void *user, const uint8_t addr[20], const uint8_t *data, size_t data_size,
                     const uint8_t *topics, size_t topics_count);
    void (*get_transient)(void *user, const uint8_t addr[20], const uint8_t key[32], uint8_t out[32]);
    void (*set_transient)(void *user, const uint8_t addr[20], const uint8_t key[32], const uint8_t val[32]);
    /* Direct storage fallback hooks (aborted fail-closed whenever write-back is enabled). */
    void (*get_storage)(void *user, const uint8_t addr[20], const uint8_t key[32], uint8_t out[32]);
    int (*set_storage)(void *user, const uint8_t addr[20], const uint8_t key[32], const uint8_t val[32]);
    int (*access_storage)(void *user, const uint8_t addr[20], const uint8_t key[32]);
} StateVtable;

int state_mode(void);
void state_native(int precompile);
void state_output(struct evmc_result *r, const uint8_t *buf, size_t len);
void state_free(struct evmc_result *r);

/* Legacy monolithic-dispatch ABI (defaults to EVMC_OSAKA). */
void state_run(void *user, state_dispatch_fn send, struct evmc_message *m, struct evmc_result *r);

/* Legacy monolithic-dispatch ABI with explicit EVMC revision (Cancun..Osaka). */
void state_run_rev(void *user, state_dispatch_fn send, int rev,
                   struct evmc_message *m, struct evmc_result *r);

/* Direct-vtable fast path with zero intermediate wb_load copy and explicit revision. */
void state_run_v2(void *user, const StateVtable *vt, int rev,
                  struct evmc_message *m, struct evmc_result *r);

#ifdef __cplusplus
}
#endif
#endif
