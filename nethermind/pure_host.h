#ifndef NETHERMIND_PURE_HOST_H
#define NETHERMIND_PURE_HOST_H

/* Only prevalidated pure frames are admitted. Any host callback would
 * invalidate this comparison. Fail immediately, even in release builds. */
#include <inttypes.h>
#include <stdio.h>
#include <stdlib.h>
#include "tier2.h"
#include "state_host.h"
typedef evmc_address A;
typedef evmc_bytes32 W;
typedef struct evmc_result R;
typedef struct evmc_message M;
typedef StateTx Tx;
typedef struct evmc_host_context H;
struct evmc_host_interface {
    bool (*exists)(H *, const A *);
    W (*get)(H *, const A *, const W *);
    int (*set)(H *, const A *, const W *, const W *);
    W (*balance)(H *, const A *);
    size_t (*size)(H *, const A *);
    W (*hash)(H *, const A *);
    size_t (*copy)(H *, const A *, size_t, uint8_t *, size_t);
    bool (*destruct)(H *, const A *, const A *);
    R (*call)(H *, const M *);
    Tx (*tx)(H *);
    W (*block)(H *, int64_t);
    void (*emit)(H *, const A *, const uint8_t *, size_t, const W *, size_t);
    int (*access_a)(H *, const A *);
    int (*access_s)(H *, const A *, const W *);
    W (*tget)(H *, const A *, const W *);
    void (*tset)(H *, const A *, const W *, const W *);
};
static bool reject_exists(H *x0, const A *x1)
{
    (void)x0; (void)x1;
    abort();
}

static W reject_get(H *x0, const A *x1, const W *x2)
{
    (void)x0; (void)x1; (void)x2;
    abort();
}

static int reject_set(H *x0, const A *x1, const W *x2, const W *x3)
{
    (void)x0; (void)x1; (void)x2; (void)x3;
    abort();
}

static W reject_balance(H *x0, const A *x1)
{
    (void)x0; (void)x1;
    abort();
}

static size_t reject_size(H *x0, const A *x1)
{
    (void)x0; (void)x1;
    abort();
}

static W reject_hash(H *x0, const A *x1)
{
    (void)x0; (void)x1;
    abort();
}

static size_t reject_copy(H *x0, const A *x1, size_t x2, uint8_t *x3, size_t x4)
{
    (void)x0; (void)x1; (void)x2; (void)x3; (void)x4;
    abort();
}

static bool reject_destruct(H *x0, const A *x1, const A *x2)
{
    (void)x0; (void)x1; (void)x2;
    abort();
}

static R reject_call(H *x0, const M *x1)
{
    (void)x0; (void)x1;
    abort();
}

static Tx reject_tx(H *x0)
{
    (void)x0;
    abort();
}

static W reject_block(H *x0, int64_t x1)
{
    (void)x0; (void)x1;
    abort();
}

static void reject_emit(H *x0, const A *x1, const uint8_t *x2, size_t x3, const W *x4, size_t x5)
{
    (void)x0; (void)x1; (void)x2; (void)x3; (void)x4; (void)x5;
    abort();
}

static int reject_access_a(H *x0, const A *x1)
{
    (void)x0; (void)x1;
    abort();
}

static int reject_access_s(H *x0, const A *x1, const W *x2)
{
    (void)x0; (void)x1; (void)x2;
    abort();
}

static W reject_tget(H *x0, const A *x1, const W *x2)
{
    (void)x0; (void)x1; (void)x2;
    abort();
}

static void reject_tset(H *x0, const A *x1, const W *x2, const W *x3)
{
    (void)x0; (void)x1; (void)x2; (void)x3;
    abort();
}

static const struct evmc_host_interface guard = {
    reject_exists,
    reject_get,
    reject_set,
    reject_balance,
    reject_size,
    reject_hash,
    reject_copy,
    reject_destruct,
    reject_call,
    reject_tx,
    reject_block,
    reject_emit,
    reject_access_a,
    reject_access_s,
    reject_tget,
    reject_tset
};
extern R guillotine_evmc_execute_into_v1(
    struct evmc_vm *, const struct evmc_host_interface *, H *, enum evmc_revision,
    const M *, const uint8_t *, size_t, uint8_t *, size_t);

#endif
