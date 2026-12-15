// Real-DSO parity, rollback, nested call, Tier 2 lifecycle, multi-threaded LIFO pool,
// and fail-closed regression suite for c-stateful/{host.c,clean.c,bridge.h}.
// Runs real EVM bytecode against libguillotine_evmc.{so,dylib}.
// The fixture uses assertions to execute calls as well as check their results.
// Keep them active even when the compiler defines NDEBUG at -O2.
#ifdef NDEBUG
#undef NDEBUG
#endif
#include <assert.h>
#include <dlfcn.h>
#include <inttypes.h>
#include <pthread.h>
#include <signal.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/wait.h>
#include <unistd.h>

#include "state_host.h"
#include "tier2.h"
#include "writeback.h"

#define MAX_SLOTS 128
#define MAX_ACCOUNTS 8
#define MAX_LOGS 16
#define MAX_SNAPSHOTS 32

typedef struct {
    uint8_t addr[20];
    uint8_t balance[32];
    uint8_t code_hash[32];
    const uint8_t *code;
    size_t code_len;
    int exists;
    uint64_t nonce;
} Account;

typedef struct {
    uint8_t addr[20];
    uint8_t key[32];
    uint8_t orig[32];
    uint8_t cur[32];
    int warm;
} Slot;

typedef struct {
    uint8_t addr[20];
    uint8_t key[32];
    uint8_t val[32];
} TSlot;

typedef struct {
    uint8_t addr[20];
    size_t topics_count;
    uint8_t topics[4][32];
    size_t data_len;
    uint8_t first_byte;
    uint8_t last_byte;
} LogRec;

typedef struct {
    Slot slots[MAX_SLOTS];
    size_t n_slots;
    TSlot tslots[32];
    size_t n_tslots;
    LogRec logs[MAX_LOGS];
    size_t n_logs;
    int selfdestructs;
} WorldState;

typedef struct {
    int use_v2;
    int rev;
    int64_t block_number;
    uint8_t recipient[20];
    evmc_bytes32 blob_hash;
    Account accounts[MAX_ACCOUNTS];
    size_t n_accounts;
    WorldState world;
    WorldState snaps[MAX_SNAPSHOTS];
    size_t n_snaps;
    int force_exhaust_nonce;

    // Telemetry counters
    int tx_calls;
    int wb_loads;
    int wb_applies;
    size_t wb_records;
    int child_calls;
    int inline_outs;
    int heap_outs;
    int delegated_seen;
} TestHost;

static Account *find_account(TestHost *h, const uint8_t addr[20]) {
    for (size_t i = 0; i < h->n_accounts; i++) {
        if (!memcmp(h->accounts[i].addr, addr, 20)) return &h->accounts[i];
    }
    return NULL;
}

static Account *add_account(TestHost *h, uint8_t id_byte, const uint8_t *code, size_t code_len) {
    assert(h->n_accounts < MAX_ACCOUNTS);
    Account *a = &h->accounts[h->n_accounts++];
    memset(a, 0, sizeof *a);
    a->addr[19] = id_byte;
    a->exists = 1;
    a->balance[31] = id_byte;
    a->code_hash[31] = (uint8_t)(id_byte ^ 0xA5);
    a->code = code;
    a->code_len = code_len;
    a->nonce = 1;
    return a;
}

static Slot *find_or_create_slot(TestHost *h, const uint8_t addr[20], const uint8_t key[32]) {
    for (size_t i = 0; i < h->world.n_slots; i++) {
        if (!memcmp(h->world.slots[i].addr, addr, 20) &&
            !memcmp(h->world.slots[i].key, key, 32)) {
            return &h->world.slots[i];
        }
    }
    assert(h->world.n_slots < MAX_SLOTS);
    Slot *s = &h->world.slots[h->world.n_slots++];
    memset(s, 0, sizeof *s);
    memcpy(s->addr, addr, 20);
    memcpy(s->key, key, 32);
    return s;
}

static void push_snap(TestHost *h) {
    assert(h->n_snaps < MAX_SNAPSHOTS);
    h->snaps[h->n_snaps++] = h->world;
}
static void pop_commit(TestHost *h) {
    assert(h->n_snaps > 0);
    h->n_snaps--;
}
static void pop_revert(TestHost *h) {
    assert(h->n_snaps > 0);
    // Preserve warm flags across rollback? Wait: in EVM EIP-2929, warm access lists
    // ARE reverted on subcall revert! Full snapshot rollback is exact EIP-2929 semantics.
    h->world = h->snaps[--h->n_snaps];
}

static const StateVtable g_vtable;
static int64_t legacy_dispatch(void *user, int id, const void *a, const void *b, void *d, size_t x, size_t y);

static void run_frame(TestHost *h, struct evmc_message *m, struct evmc_result *r) {
    uint8_t prev_rec[20];
    memcpy(prev_rec, h->recipient, 20);
    memcpy(h->recipient, m->recipient.bytes, 20);
    push_snap(h);
    memset(r, 0, sizeof *r);
    if (h->use_v2) {
        state_run_v2(h, &g_vtable, h->rev, m, r);
    } else if (h->rev == EVMC_OSAKA) {
        state_run(h, legacy_dispatch, m, r);
    } else {
        state_run_rev(h, legacy_dispatch, h->rev, m, r);
    }
    if (r->status_code == EVMC_SUCCESS) {
        pop_commit(h);
    } else {
        pop_revert(h);
    }
    memcpy(h->recipient, prev_rec, 20);
}

/* ---- Direct vtable callbacks ---- */
static int cb_wb_load(void *user, const uint8_t addr[20], const uint8_t key[32],
                      uint8_t orig[32], uint8_t cur[32]) {
    TestHost *h = user;
    if (memcmp(addr, h->recipient, 20) != 0) return -1;
    Slot *s = find_or_create_slot(h, addr, key);
    int warm = s->warm;
    s->warm = 1;
    memcpy(orig, s->orig, 32);
    memcpy(cur, s->cur, 32);
    h->wb_loads++;
    return warm;
}

static int cb_wb_apply(void *user, const uint8_t addr[20], const uint8_t *records, size_t count) {
    TestHost *h = user;
    if (memcmp(addr, h->recipient, 20) != 0 || count == 0 || count > 64) return 0;
    for (size_t i = 0; i < count; i++) {
        const uint8_t *rec = records + i * 96;
        Slot *s = find_or_create_slot(h, addr, rec);
        if (memcmp(s->cur, rec + 32, 32) != 0) return 0;
        memcpy(s->cur, rec + 64, 32);
    }
    h->wb_applies++;
    h->wb_records += count;
    return 1;
}

static void cb_call(void *user, const struct evmc_message *cm, struct evmc_result *cr) {
    TestHost *h = user;
    h->child_calls++;
    if (cm->flags & EVMC_DELEGATED) h->delegated_seen++;

    if (cm->kind == EVMC_CREATE || cm->kind == EVMC_CREATE2) {
        if (h->force_exhaust_nonce) {
            cr->status_code = EVMC_FAILURE;
            cr->gas_left = cm->gas;
            cr->gas_refund = 0;
            cr->output_data = NULL;
            cr->output_size = 0;
            cr->release = NULL;
            return;
        }
        struct evmc_message child = *cm;
        child.recipient.bytes[19] = (uint8_t)(0xC0 + cm->depth);
        child.code_address = child.recipient;
        child.code = cm->input_data;
        child.code_size = cm->input_size;
        struct evmc_result inner = {0};
        run_frame(h, &child, &inner);
        cr->status_code = inner.status_code;
        cr->gas_left = inner.gas_left;
        cr->gas_refund = inner.gas_refund;
        if (inner.status_code == EVMC_SUCCESS) {
            cr->create_address = child.recipient;
        } else if (inner.output_size > 0) {
            state_output(cr, inner.output_data, inner.output_size);
        }
        state_free(&inner);
        return;
    }

    Account *target = find_account(h, cm->code_address.bytes);
    struct evmc_message child = *cm;
    child.code = target ? target->code : NULL;
    child.code_size = target ? target->code_len : 0;
    struct evmc_result inner = {0};
    run_frame(h, &child, &inner);
    cr->status_code = inner.status_code;
    cr->gas_left = inner.gas_left;
    cr->gas_refund = inner.gas_refund;
    if (inner.output_size > 0) {
        state_output(cr, inner.output_data, inner.output_size);
        if (cr->release == NULL) h->inline_outs++;
        else h->heap_outs++;
    }
    state_free(&inner);
}

static void cb_tx(void *user, StateTx *t) {
    TestHost *h = user;
    h->tx_calls++;
    memset(t, 0, sizeof *t);
    t->price.bytes[31] = 10;
    t->origin.bytes[19] = 0x11;
    t->coinbase.bytes[19] = 0x22;
    t->number = h->block_number;
    t->timestamp = 1700000000;
    t->limit = 30000000;
    t->randao.bytes[31] = 0x33;
    t->chain.bytes[31] = 1;
    t->base.bytes[31] = 7;
    t->blob.bytes[31] = 3;
    t->hashes = &h->blob_hash;
    t->count = 1;
}

static int cb_access_account(void *user, const uint8_t addr[20]) {
    (void)user; (void)addr;
    return 1;
}

static int cb_exists(void *user, const uint8_t addr[20]) {
    TestHost *h = user;
    Account *a = find_account(h, addr);
    return a && a->exists;
}

static void cb_balance(void *user, const uint8_t addr[20], uint8_t out[32]) {
    TestHost *h = user;
    Account *a = find_account(h, addr);
    if (a) memcpy(out, a->balance, 32);
    else memset(out, 0, 32);
}

static size_t cb_code_size(void *user, const uint8_t addr[20]) {
    TestHost *h = user;
    Account *a = find_account(h, addr);
    return a ? a->code_len : 0;
}

static void cb_code_hash(void *user, const uint8_t addr[20], uint8_t out[32]) {
    TestHost *h = user;
    Account *a = find_account(h, addr);
    if (a && a->exists) memcpy(out, a->code_hash, 32);
    else memset(out, 0, 32);
}

static size_t cb_copy_code(void *user, const uint8_t addr[20], size_t offset, uint8_t *buf, size_t size) {
    TestHost *h = user;
    Account *a = find_account(h, addr);
    if (!a || offset >= a->code_len) return 0;
    size_t n = a->code_len - offset;
    if (n > size) n = size;
    if (n > 0) memcpy(buf, a->code + offset, n);
    return n;
}

static int cb_selfdestruct(void *user, const uint8_t addr[20], const uint8_t beneficiary[20]) {
    TestHost *h = user;
    (void)addr; (void)beneficiary;
    h->world.selfdestructs++;
    return 1;
}

static void cb_block_hash(void *user, int64_t num, uint8_t out[32]) {
    TestHost *h = user;
    memset(out, 0, 32);
    if (num >= 0 && num < h->block_number && h->block_number - num <= 256) {
        out[31] = (uint8_t)(num & 0xff);
        out[30] = 0xB4;
    }
}

static void cb_emit_log(void *user, const uint8_t addr[20], const uint8_t *data, size_t data_size,
                        const uint8_t *topics, size_t topics_count) {
    TestHost *h = user;
    assert(h->world.n_logs < MAX_LOGS && topics_count <= 4);
    LogRec *lr = &h->world.logs[h->world.n_logs++];
    memset(lr, 0, sizeof *lr);
    memcpy(lr->addr, addr, 20);
    lr->topics_count = topics_count;
    for (size_t i = 0; i < topics_count; i++) memcpy(lr->topics[i], topics + i * 32, 32);
    lr->data_len = data_size;
    if (data_size > 0) {
        lr->first_byte = data[0];
        lr->last_byte = data[data_size - 1];
    }
}

static void cb_tget(void *user, const uint8_t addr[20], const uint8_t key[32], uint8_t out[32]) {
    TestHost *h = user;
    memset(out, 0, 32);
    for (size_t i = 0; i < h->world.n_tslots; i++) {
        if (!memcmp(h->world.tslots[i].addr, addr, 20) &&
            !memcmp(h->world.tslots[i].key, key, 32)) {
            memcpy(out, h->world.tslots[i].val, 32);
            return;
        }
    }
}

static void cb_tset(void *user, const uint8_t addr[20], const uint8_t key[32], const uint8_t val[32]) {
    TestHost *h = user;
    for (size_t i = 0; i < h->world.n_tslots; i++) {
        if (!memcmp(h->world.tslots[i].addr, addr, 20) &&
            !memcmp(h->world.tslots[i].key, key, 32)) {
            memcpy(h->world.tslots[i].val, val, 32);
            return;
        }
    }
    assert(h->world.n_tslots < 32);
    TSlot *ts = &h->world.tslots[h->world.n_tslots++];
    memcpy(ts->addr, addr, 20);
    memcpy(ts->key, key, 32);
    memcpy(ts->val, val, 32);
}

static const StateVtable g_vtable = {
    .wb_load = cb_wb_load,
    .wb_apply = cb_wb_apply,
    .call = cb_call,
    .tx_context = cb_tx,
    .access_account = cb_access_account,
    .account_exists = cb_exists,
    .get_balance = cb_balance,
    .get_code_size = cb_code_size,
    .get_code_hash = cb_code_hash,
    .copy_code = cb_copy_code,
    .selfdestruct = cb_selfdestruct,
    .get_block_hash = cb_block_hash,
    .emit_log = cb_emit_log,
    .get_transient = cb_tget,
    .set_transient = cb_tset,
};

static int64_t legacy_dispatch(void *user, int id, const void *a, const void *b, void *d, size_t x, size_t y) {
    switch (id) {
        case 0: return cb_exists(user, a);
        case 3: cb_balance(user, a, d); return 0;
        case 4: return (int64_t)cb_code_size(user, a);
        case 5: cb_code_hash(user, a, d); return 0;
        case 6: return (int64_t)cb_copy_code(user, a, x, d, y);
        case 7: return cb_selfdestruct(user, a, b);
        case 8: cb_call(user, a, d); return 0;
        case 9: cb_tx(user, d); return 0;
        case 10: cb_block_hash(user, (int64_t)x, d); return 0;
        case 11: cb_emit_log(user, a, b, x, d, y); return 0;
        case 12: return cb_access_account(user, a);
        case 14: cb_tget(user, a, b, d); return 0;
        case 15: cb_tset(user, a, b, d); return 0;
        case 16: {
            uint8_t *pair = d;
            return cb_wb_load(user, a, b, pair, pair + 32);
        }
        case 17: return cb_wb_apply(user, a, b, x);
        default: abort();
    }
}

/* ---- Bytecode assembler helpers ---- */
typedef struct { uint8_t buf[4096]; size_t len; } CodeBuf;
static void emit1(CodeBuf *c, uint8_t op) { assert(c->len < sizeof c->buf); c->buf[c->len++] = op; }
static void emit_push1(CodeBuf *c, uint8_t v) { emit1(c, 0x60); emit1(c, v); }
static void emit_push2(CodeBuf *c, uint16_t v) { emit1(c, 0x61); emit1(c, (uint8_t)(v >> 8)); emit1(c, (uint8_t)(v & 0xff)); }

static void init_host(TestHost *h, int use_v2, int rev, int64_t block_num) {
    memset(h, 0, sizeof *h);
    h->use_v2 = use_v2;
    h->rev = rev;
    h->block_number = block_num;
    h->blob_hash.bytes[31] = (uint8_t)(block_num & 0xff);
}

static struct evmc_message make_msg(uint8_t recipient_id, const uint8_t *code, size_t code_len,
                                    const uint8_t *input, size_t input_len, int64_t gas) {
    struct evmc_message m = {0};
    m.kind = EVMC_CALL;
    m.depth = 0;
    m.gas = gas;
    m.recipient.bytes[19] = recipient_id;
    m.code_address = m.recipient;
    m.sender.bytes[19] = 0x11;
    m.input_data = input;
    m.input_size = input_len;
    m.code = code;
    m.code_size = code_len;
    return m;
}

static uint8_t read_slot_byte(const TestHost *h, uint8_t addr_id, uint8_t key_byte) {
    uint8_t a[20] = {0}, k[32] = {0};
    a[19] = addr_id;
    k[31] = key_byte;
    for (size_t i = 0; i < h->world.n_slots; i++) {
        if (!memcmp(h->world.slots[i].addr, a, 20) && !memcmp(h->world.slots[i].key, k, 32)) {
            return h->world.slots[i].cur[31];
        }
    }
    return 0;
}

/* ---- Test 1: Inline 1..4 slots, restore-to-initial clearing, 70-slot multi-batch, REVERT rollback ---- */
static void test_storage_and_rollback(int use_v2) {
    // (a) Write 3 slots: slot[0]=0x11, slot[1]=0x22, slot[2]=0x33; overwrite slot[0]=0x44;
    // restore slot[2]=0x00 (clears dirty bit!). Return SLOAD(0) + SLOAD(1) + SLOAD(2).
    CodeBuf c = {0};
    emit_push1(&c, 0x11); emit_push1(&c, 0); emit1(&c, 0x55); // SSTORE(0, 0x11)
    emit_push1(&c, 0x22); emit_push1(&c, 1); emit1(&c, 0x55); // SSTORE(1, 0x22)
    emit_push1(&c, 0x33); emit_push1(&c, 2); emit1(&c, 0x55); // SSTORE(2, 0x33)
    emit_push1(&c, 0x44); emit_push1(&c, 0); emit1(&c, 0x55); // SSTORE(0, 0x44)
    emit_push1(&c, 0x00); emit_push1(&c, 2); emit1(&c, 0x55); // SSTORE(2, 0x00) -> restored to initial!
    emit_push1(&c, 0); emit1(&c, 0x54); // SLOAD(0) = 0x44
    emit_push1(&c, 1); emit1(&c, 0x54); // SLOAD(1) = 0x22
    emit1(&c, 0x01); // ADD = 0x66
    emit_push1(&c, 2); emit1(&c, 0x54); // SLOAD(2) = 0x00
    emit1(&c, 0x01); // ADD = 0x66
    emit_push1(&c, 0); emit1(&c, 0x52); // MSTORE(0, 0x66)
    emit_push1(&c, 32); emit_push1(&c, 0); emit1(&c, 0xf3); // RETURN(0, 32)

    TestHost h;
    init_host(&h, use_v2, EVMC_OSAKA, 100);
    add_account(&h, 0x55, c.buf, c.len);
    struct evmc_message m = make_msg(0x55, c.buf, c.len, NULL, 0, 500000);
    struct evmc_result r;
    run_frame(&h, &m, &r);
    assert(r.status_code == EVMC_SUCCESS && r.output_size == 32 && r.output_data[31] == 0x66);
    assert(h.wb_loads == 3);
    assert(h.wb_applies == 1 && h.wb_records == 2); // slot 2 restored -> NOT published!
    assert(read_slot_byte(&h, 0x55, 0) == 0x44);
    assert(read_slot_byte(&h, 0x55, 1) == 0x22);
    assert(read_slot_byte(&h, 0x55, 2) == 0x00);
    state_free(&r);

    // (b) 70-slot write-back loop -> forces spill past 4-slot inline + 2 batches (64 + 6)!
    CodeBuf loop = {0};
    // i = 0; while (i < 70) { sstore(i, i + 1); i++; }
    emit_push1(&loop, 0); // [i]
    size_t jdest = loop.len;
    emit1(&loop, 0x5b); // JUMPDEST
    emit1(&loop, 0x80); // DUP1 [i, i]
    emit_push1(&loop, 70); // [i, i, 70]
    emit1(&loop, 0x10); // LT? wait: LT is a < b where a=top, b=second -> 70 < i? No, SWAP1 then LT!
    // Actually: stack is [i, i, 70]. GT checks top > second => 70 > i => i < 70!
    // Let's pop and redo cleanly with GT:
    loop.len -= 1;
    emit1(&loop, 0x11); // GT: 70 > i
    emit1(&loop, 0x15); // ISZERO: !(70 > i) -> i >= 70 -> exit
    size_t patch_exit = loop.len + 1;
    emit_push2(&loop, 0); // PUSH2 exit_pc
    emit1(&loop, 0x57); // JUMPI
    emit1(&loop, 0x80); // DUP1 [i, i]
    emit_push1(&loop, 1); emit1(&loop, 0x01); // [i, i+1]
    emit1(&loop, 0x81); // DUP2 [i, i+1, i]
    emit1(&loop, 0x55); // SSTORE(key=i, val=i+1) -> [i]
    emit_push1(&loop, 1); emit1(&loop, 0x01); // i + 1
    emit_push2(&loop, (uint16_t)jdest); emit1(&loop, 0x56); // JUMP
    size_t exit_pc = loop.len;
    emit1(&loop, 0x5b); // JUMPDEST
    emit1(&loop, 0x50); // POP
    emit1(&loop, 0x00); // STOP
    loop.buf[patch_exit] = (uint8_t)(exit_pc >> 8);
    loop.buf[patch_exit + 1] = (uint8_t)(exit_pc & 0xff);

    init_host(&h, use_v2, EVMC_OSAKA, 101);
    add_account(&h, 0x55, loop.buf, loop.len);
    m = make_msg(0x55, loop.buf, loop.len, NULL, 0, 5000000);
    run_frame(&h, &m, &r);
    assert(r.status_code == EVMC_SUCCESS);
    assert(h.wb_loads == 70 && h.wb_applies == 2 && h.wb_records == 70);
    for (uint8_t i = 0; i < 70; i++) assert(read_slot_byte(&h, 0x55, i) == (uint8_t)(i + 1));
    state_free(&r);

    // (c) REVERT discards dirty slots without calling wb_apply!
    CodeBuf rev = {0};
    emit_push1(&rev, 0x77); emit_push1(&rev, 5); emit1(&rev, 0x55); // SSTORE(5, 0x77)
    emit_push1(&rev, 0x88); emit_push1(&rev, 6); emit1(&rev, 0x55); // SSTORE(6, 0x88)
    emit_push1(&rev, 0xAB); emit_push1(&rev, 0); emit1(&rev, 0x52); // MSTORE(0, 0xAB)
    emit_push1(&rev, 32); emit_push1(&rev, 0); emit1(&rev, 0xfd);  // REVERT(0, 32)

    init_host(&h, use_v2, EVMC_OSAKA, 102);
    add_account(&h, 0x55, rev.buf, rev.len);
    m = make_msg(0x55, rev.buf, rev.len, NULL, 0, 500000);
    run_frame(&h, &m, &r);
    assert(r.status_code == EVMC_REVERT && r.output_size == 32 && r.output_data[31] == 0xAB);
    assert(h.wb_applies == 0);
    assert(read_slot_byte(&h, 0x55, 5) == 0 && read_slot_byte(&h, 0x55, 6) == 0);
    state_free(&r);
}

/* ---- Test 2: Nested CALL write-back barrier + child revert isolation + STATICCALL violation ---- */
static void test_nested_barrier_and_static(int use_v2) {
    // Child 1 (addr 0x55 via self-call with calldata[0]=1):
    //   reads slot[0] (must be 0xAA!), writes slot[0]=0xBB, slot[1]=0xCC, returns slot[0]_before (0xAA) in 32B.
    // Child 2 (addr 0x55 via self-call with calldata[0]=2):
    //   writes slot[0]=0xDD, slot[2]=0xEE, REVERTs with 64B!
    // Child 3 (addr 0x55 via STATICCALL with calldata[0]=3):
    //   attempts SSTORE(9, 1) -> must halt with STATIC_MODE_VIOLATION (CALL returns 0)!
    // Parent (calldata empty):
    //   writes slot[0]=0xAA, CALL(cmd=1), CALL(cmd=2), STATICCALL(cmd=3),
    //   reads slot[0], slot[1], slot[2], writes slot[3]=0xFF, returns 4 words (128B):
    //   word0=child1_saw(0xAA), word1=slot0(0xBB), word2=slot1(0xCC), word3=slot2(0x00) + flags in top bytes!
    CodeBuf c = {0};
    // Dispatch on calldata byte 0 (CALLDATALOAD(0) >> 248, or just CALLDATASIZE == 0 -> parent)
    emit1(&c, 0x36); // CALLDATASIZE
    emit1(&c, 0x15); // ISZERO
    size_t p_parent = c.len + 1; emit_push2(&c, 0); emit1(&c, 0x57); // JUMPI parent

    emit_push1(&c, 0); emit1(&c, 0x35); // CALLDATALOAD(0)
    emit_push1(&c, 248); emit1(&c, 0x1c); // SHR 248 -> first byte
    emit1(&c, 0x80); emit_push1(&c, 1); emit1(&c, 0x14); // EQ 1
    size_t p_c1 = c.len + 1; emit_push2(&c, 0); emit1(&c, 0x57);
    emit1(&c, 0x80); emit_push1(&c, 2); emit1(&c, 0x14); // EQ 2
    size_t p_c2 = c.len + 1; emit_push2(&c, 0); emit1(&c, 0x57);
    // else cmd == 3: attempt SSTORE in STATICCALL!
    emit1(&c, 0x50);
    emit_push1(&c, 1); emit_push1(&c, 9); emit1(&c, 0x55);
    emit1(&c, 0x00);

    // Child 1:
    size_t pc_c1 = c.len; emit1(&c, 0x5b); emit1(&c, 0x50);
    emit_push1(&c, 0); emit1(&c, 0x54); // SLOAD(0) -> should be 0xAA
    emit_push1(&c, 0); emit1(&c, 0x52); // MSTORE(0, prev_slot0)
    emit_push1(&c, 0xBB); emit_push1(&c, 0); emit1(&c, 0x55);
    emit_push1(&c, 0xCC); emit_push1(&c, 1); emit1(&c, 0x55);
    emit_push1(&c, 32); emit_push1(&c, 0); emit1(&c, 0xf3); // RETURN(0, 32)

    // Child 2 (reverting):
    size_t pc_c2 = c.len; emit1(&c, 0x5b); emit1(&c, 0x50);
    emit_push1(&c, 0xDD); emit_push1(&c, 0); emit1(&c, 0x55);
    emit_push1(&c, 0xEE); emit_push1(&c, 2); emit1(&c, 0x55);
    emit_push1(&c, 0x99); emit_push1(&c, 0); emit1(&c, 0x52);
    emit_push1(&c, 64); emit_push1(&c, 0); emit1(&c, 0xfd); // REVERT(0, 64)

    // Parent:
    size_t pc_parent = c.len; emit1(&c, 0x5b);
    emit_push1(&c, 0xAA); emit_push1(&c, 0); emit1(&c, 0x55); // SSTORE(0, 0xAA)
    // Put byte 1 at mem[0], call self(in=0..1, out=0x80..0xA0)
    emit_push1(&c, 1); emit_push1(&c, 0); emit1(&c, 0x53); // MSTORE8(0, 1)
    emit_push1(&c, 32); emit_push1(&c, 0x80); emit_push1(&c, 1); emit_push1(&c, 0);
    emit_push1(&c, 0); emit_push1(&c, 0x55); emit_push2(&c, 0xC000); emit1(&c, 0xf1); // CALL
    emit1(&c, 0x50); // pop ok1
    // Put byte 2 at mem[0], call self(in=0..1, out=0..0) -> reverts!
    emit_push1(&c, 2); emit_push1(&c, 0); emit1(&c, 0x53); // MSTORE8(0, 2)
    emit_push1(&c, 0); emit_push1(&c, 0); emit_push1(&c, 1); emit_push1(&c, 0);
    emit_push1(&c, 0); emit_push1(&c, 0x55); emit_push2(&c, 0xC000); emit1(&c, 0xf1); // CALL
    emit1(&c, 0x15); // ISZERO -> must be 1 (reverted)
    emit_push1(&c, 0xE0); emit1(&c, 0x52); // MSTORE(0xE0, reverted_ok)
    // Put byte 3 at mem[0], STATICCALL self(in=0..1) -> must fail with STATIC_MODE_VIOLATION (returns 0)!
    emit_push1(&c, 3); emit_push1(&c, 0); emit1(&c, 0x53); // MSTORE8(0, 3)
    emit_push1(&c, 0); emit_push1(&c, 0); emit_push1(&c, 1); emit_push1(&c, 0);
    emit_push1(&c, 0x55); emit_push2(&c, 0xC000); emit1(&c, 0xfa); // STATICCALL
    emit1(&c, 0x15); // ISZERO -> must be 1 (failed)
    emit_push1(&c, 0x100 & 0xff); // wait use push2 for 0x100
    c.len -= 2;
    emit_push2(&c, 0x100); emit1(&c, 0x52); // MSTORE(0x100, static_failed_ok)
    // Read slots 0, 1, 2 into 0xA0, 0xC0, 0x120; write slot 3 = 0xFF
    emit_push1(&c, 0); emit1(&c, 0x54); emit_push1(&c, 0xA0); emit1(&c, 0x52);
    emit_push1(&c, 1); emit1(&c, 0x54); emit_push1(&c, 0xC0); emit1(&c, 0x52);
    emit_push1(&c, 2); emit1(&c, 0x54); emit_push2(&c, 0x120); emit1(&c, 0x52);
    emit_push1(&c, 0xFF); emit_push1(&c, 3); emit1(&c, 0x55);
    // RETURN 0x80..0x140 (192 bytes = 6 words)
    emit_push1(&c, 192); emit_push1(&c, 0x80); emit1(&c, 0xf3);

    c.buf[p_parent] = (uint8_t)(pc_parent >> 8); c.buf[p_parent + 1] = (uint8_t)(pc_parent & 0xff);
    c.buf[p_c1] = (uint8_t)(pc_c1 >> 8); c.buf[p_c1 + 1] = (uint8_t)(pc_c1 & 0xff);
    c.buf[p_c2] = (uint8_t)(pc_c2 >> 8); c.buf[p_c2 + 1] = (uint8_t)(pc_c2 & 0xff);

    TestHost h;
    init_host(&h, use_v2, EVMC_OSAKA, 200);
    add_account(&h, 0x55, c.buf, c.len);
    struct evmc_message m = make_msg(0x55, c.buf, c.len, NULL, 0, 2000000);
    struct evmc_result r;
    run_frame(&h, &m, &r);
    assert(r.status_code == EVMC_SUCCESS && r.output_size == 192);
    assert(r.output_data[0 * 32 + 31] == 0xAA); // child1 saw parent's pre-barrier SSTORE!
    assert(r.output_data[1 * 32 + 31] == 0xBB); // slot0 after child1 commit & child2 revert
    assert(r.output_data[2 * 32 + 31] == 0xCC); // slot1 from child1
    assert(r.output_data[3 * 32 + 31] == 0x01); // child2 reverted
    assert(r.output_data[4 * 32 + 31] == 0x01); // child3 static violation
    assert(r.output_data[5 * 32 + 31] == 0x00); // slot2 untouched by reverted child2
    assert(read_slot_byte(&h, 0x55, 0) == 0xBB);
    assert(read_slot_byte(&h, 0x55, 1) == 0xCC);
    assert(read_slot_byte(&h, 0x55, 2) == 0x00);
    assert(read_slot_byte(&h, 0x55, 3) == 0xFF);
    assert(h.child_calls == 3);
    assert(h.inline_outs == 2 && h.heap_outs == 0); // 32B + 64B both inline!
    state_free(&r);
}

/* ---- Test 3: Recursive depth 16 + Tx caching + inline/heap output boundary (0, 32, 512, 513, 1024) ---- */
static void test_recursive_depth_and_outputs(int use_v2) {
    // Contract calldata: [remaining_depth (u8), out_hi (u8), out_lo (u8)]
    // Reads NUMBER (op 9) at every level -> verifies tx_calls == 1 across all 17 frames!
    // If remaining_depth == 0: write NUMBER into mem[0..32] and RETURN(0, out_len).
    // Else: decrement remaining_depth, CALL self, copy RETURNDATA, RETURN(0, out_len).
    CodeBuf c = {0};
    emit1(&c, 0x43); // NUMBER -> triggers tx_context on every frame!
    emit_push1(&c, 0); emit1(&c, 0x52); // MSTORE(0, NUMBER)
    emit_push1(&c, 0); emit1(&c, 0x35); // CALLDATALOAD(0)
    emit_push1(&c, 248); emit1(&c, 0x1c); // remaining_depth = byte 0
    emit1(&c, 0x80); emit1(&c, 0x15); // ISZERO
    size_t p_leaf = c.len + 1; emit_push2(&c, 0); emit1(&c, 0x57);

    // Recursive branch: [rem]
    emit_push1(&c, 1); emit1(&c, 0x90); emit1(&c, 0x03); // rem - 1
    emit_push1(&c, 0); emit1(&c, 0x53); // MSTORE8(0, rem-1)
    // Copy out_hi, out_lo from calldata[1..3] to mem[1..3]
    emit_push1(&c, 2); emit_push1(&c, 1); emit_push1(&c, 1); emit1(&c, 0x37); // CALLDATACOPY(1, 1, 2)
    // CALL(gas=0x300000, addr=0x55, val=0, inOff=0, inSize=3, outOff=0, outSize=0)
    emit_push1(&c, 0); emit_push1(&c, 0); emit_push1(&c, 3); emit_push1(&c, 0);
    emit_push1(&c, 0); emit_push1(&c, 0x55); emit_push2(&c, 0xFFFF); emit1(&c, 0xf1);
    emit1(&c, 0x50); // pop success
    emit1(&c, 0x3d); // RETURNDATASIZE
    emit_push1(&c, 0); emit_push1(&c, 0); emit1(&c, 0x3e); // RETURNDATACOPY(0, 0, size)
    emit1(&c, 0x3d); emit_push1(&c, 0); emit1(&c, 0xf3); // RETURN(0, size)

    // Leaf branch: [0]
    size_t pc_leaf = c.len; emit1(&c, 0x5b); emit1(&c, 0x50);
    // out_len = (calldata[1] << 8) | calldata[2]
    emit_push1(&c, 1); emit1(&c, 0x35); emit_push1(&c, 240); emit1(&c, 0x1c); // out_len
    emit_push1(&c, 0); emit1(&c, 0xf3); // RETURN(0, out_len)

    c.buf[p_leaf] = (uint8_t)(pc_leaf >> 8); c.buf[p_leaf + 1] = (uint8_t)(pc_leaf & 0xff);

    const size_t sizes[] = { 0, 1, 32, 511, 512, 513, 1024 };
    for (size_t i = 0; i < sizeof(sizes) / sizeof(sizes[0]); i++) {
        size_t sz = sizes[i];
        TestHost h;
        init_host(&h, use_v2, EVMC_OSAKA, 300 + (int64_t)i);
        add_account(&h, 0x55, c.buf, c.len);
        uint8_t in[3] = { 10, (uint8_t)(sz >> 8), (uint8_t)(sz & 0xff) };
        struct evmc_message m = make_msg(0x55, c.buf, c.len, in, 3, 10000000);
        struct evmc_result r;
        run_frame(&h, &m, &r);
        assert(r.status_code == EVMC_SUCCESS && r.output_size == sz);
        assert(h.child_calls == 10);
        assert(h.tx_calls == 1); // Tx cached across all 11 levels!
        if (sz == 0) {
            assert(h.inline_outs == 0 && h.heap_outs == 0);
        } else if (sz <= 512) {
            assert(h.inline_outs == 10 && h.heap_outs == 0);
            if (sz >= 32) {
                uint64_t num = ((uint64_t)r.output_data[30] << 8) | r.output_data[31];
                assert(num == (uint64_t)(300 + i));
            }
        } else {
            assert(h.inline_outs == 0 && h.heap_outs == 10);
            uint64_t num = ((uint64_t)r.output_data[30] << 8) | r.output_data[31];
            assert(num == (uint64_t)(300 + i));
        }
        state_free(&r);
    }
}

/* ---- Test 4: Full host callback surface (TLOAD/TSTORE, LOG3, BALANCE, EXTCODE*, BLOCKHASH, BLOBHASH, CREATE) ---- */
static void test_host_surface_and_multifork(int use_v2) {
    static uint8_t target_code[10240];
    for (size_t i = 0; i < sizeof target_code; i++) target_code[i] = (uint8_t)((i * 7 + 3) & 0xff);

    // Bytecode exercises BALANCE(0x66), EXTCODESIZE(0x66), EXTCODEHASH(0x66),
    // EXTCODECOPY(0x66, offset=10000, size=32), BLOCKHASH(block-1), BLOBHASH(0),
    // TSTORE(7, 0xCD) -> TLOAD(7), LOG3(32B data), and returns 6 words.
    CodeBuf c = {0};
    emit_push1(&c, 0x66); emit1(&c, 0x31); emit_push1(&c, 0x00); emit1(&c, 0x52); // word0 = BALANCE(0x66) = 0x66
    emit_push1(&c, 0x66); emit1(&c, 0x3b); emit_push1(&c, 0x20); emit1(&c, 0x52); // word1 = EXTCODESIZE(0x66) = 10240
    emit_push1(&c, 0x66); emit1(&c, 0x3f); emit_push1(&c, 0x40); emit1(&c, 0x52); // word2 = EXTCODEHASH(0x66)
    emit_push1(&c, 32); emit_push2(&c, 10000); emit_push1(&c, 0x60); emit_push1(&c, 0x66); emit1(&c, 0x3c); // EXTCODECOPY -> word3
    emit_push1(&c, 1); emit1(&c, 0x43); emit1(&c, 0x03); emit1(&c, 0x40); // BLOCKHASH(NUMBER - 1)
    emit_push1(&c, 0x80); emit1(&c, 0x52); // word4 = BLOCKHASH
    emit_push1(&c, 0xCD); emit_push1(&c, 7); emit1(&c, 0x5d); // TSTORE(7, 0xCD)
    emit_push1(&c, 7); emit1(&c, 0x5c); emit_push1(&c, 0xA0); emit1(&c, 0x52); // word5 = TLOAD(7) = 0xCD
    emit_push1(&c, 0); emit1(&c, 0x49); emit_push1(&c, 0xC0); emit1(&c, 0x52); // word6 = BLOBHASH(0)
    // LOG3(mem[0..32], topic0=1, topic1=2, topic2=3)
    emit_push1(&c, 3); emit_push1(&c, 2); emit_push1(&c, 1); emit_push1(&c, 32); emit_push1(&c, 0); emit1(&c, 0xa3);
    emit_push1(&c, 224); emit_push1(&c, 0); emit1(&c, 0xf3); // RETURN 7 words

    const int revs[] = { EVMC_CANCUN, EVMC_PRAGUE, EVMC_OSAKA };
    for (size_t ri = 0; ri < 3; ri++) {
        TestHost h;
        init_host(&h, use_v2, revs[ri], 500 + (int64_t)ri);
        add_account(&h, 0x55, c.buf, c.len);
        add_account(&h, 0x66, target_code, sizeof target_code);
        struct evmc_message m = make_msg(0x55, c.buf, c.len, NULL, 0, 2000000);
        struct evmc_result r;
        run_frame(&h, &m, &r);
        assert(r.status_code == EVMC_SUCCESS && r.output_size == 224);
        assert(r.output_data[0 * 32 + 31] == 0x66); // BALANCE
        assert((((size_t)r.output_data[1 * 32 + 30] << 8) | r.output_data[1 * 32 + 31]) == 10240); // EXTCODESIZE
        assert(r.output_data[2 * 32 + 31] == (uint8_t)(0x66 ^ 0xA5)); // EXTCODEHASH
        assert(!memcmp(r.output_data + 3 * 32, target_code + 10000, 32)); // EXTCODECOPY
        assert(r.output_data[4 * 32 + 31] == (uint8_t)((500 + ri - 1) & 0xff)); // BLOCKHASH
        assert(r.output_data[5 * 32 + 31] == 0xCD); // TLOAD
        assert(r.output_data[6 * 32 + 31] == (uint8_t)((500 + ri) & 0xff)); // BLOBHASH(0)
        assert(h.world.n_logs == 1 && h.world.logs[0].topics_count == 3 && h.world.logs[0].data_len == 32);
        state_free(&r);
    }

    // CREATE with exhausted nonce -> EVMC_FAILURE + retained gas normalized to EVMC_REVERT -> returns 0 address!
    CodeBuf cr = {0};
    // PUSH1 0x00 PUSH1 0 MSTORE8; CREATE(val=0, off=0, size=1) -> pushes 0 on failure
    emit_push1(&cr, 1); emit_push1(&cr, 0); emit_push1(&cr, 0); emit1(&cr, 0xf0); // CREATE
    emit_push1(&cr, 0); emit1(&cr, 0x52);
    emit_push1(&cr, 32); emit_push1(&cr, 0); emit1(&cr, 0xf3);
    TestHost h;
    init_host(&h, use_v2, EVMC_OSAKA, 600);
    h.force_exhaust_nonce = 1;
    add_account(&h, 0x55, cr.buf, cr.len);
    struct evmc_message m = make_msg(0x55, cr.buf, cr.len, NULL, 0, 500000);
    struct evmc_result r;
    run_frame(&h, &m, &r);
    assert(r.status_code == EVMC_SUCCESS && r.output_size == 32);
    for (int i = 0; i < 32; i++) assert(r.output_data[i] == 0);
    assert(r.gas_left > 400000); // Gas was retained, NOT burned!
    state_free(&r);
}

/* ---- Test 5: Tier 2 Native JIT Lifecycle + LIFO VM Pool across sequential & concurrent threads ---- */
static CodeBuf make_tier2_contract(void) {
    // >= 520 bytes with a real loop burning > 600,000 gas per call so Tier 2 JIT
    // admission (min_code_bytes=256, compile_floor=512, gas_min=500000, threshold=2) triggers.
    CodeBuf c = {0};
    // Stack: [acc=0, i=30000]
    emit_push1(&c, 0);        // acc = 0
    emit_push2(&c, 30000);    // i = 30000
    size_t loop_pc = c.len;
    emit1(&c, 0x5b);          // JUMPDEST
    // acc += 1; i -= 1; if (i != 0) jump loop_pc
    emit1(&c, 0x90);          // SWAP1 -> [i, acc]
    emit_push1(&c, 1);        // [i, acc, 1]
    emit1(&c, 0x01);          // ADD -> [i, acc+1]
    emit1(&c, 0x90);          // SWAP1 -> [acc+1, i]
    emit_push1(&c, 1);        // [acc+1, i, 1]
    emit1(&c, 0x90);          // SWAP1 -> [acc+1, 1, i]
    emit1(&c, 0x03);          // SUB -> [acc+1, i-1]
    emit1(&c, 0x80);          // DUP1 -> [acc+1, i-1, i-1]
    emit_push2(&c, (uint16_t)loop_pc);
    emit1(&c, 0x57);          // JUMPI
    emit1(&c, 0x50);          // POP i (=0) -> [acc=30000]
    // Unrolled straight-line tail to exceed compile_floor_bytes=512 (adds 180*1 = 180 -> 30180).
    for (int i = 0; i < 180; i++) {
        emit_push1(&c, 1);
        emit1(&c, 0x01);      // ADD
    }
    // Add NUMBER so we also prove Tx refreshes cleanly across threads/txs!
    emit1(&c, 0x43);          // NUMBER
    emit1(&c, 0x01);          // ADD -> 30180 + NUMBER
    emit_push1(&c, 0); emit1(&c, 0x52); // MSTORE(0, acc + NUMBER)
    emit_push1(&c, 32); emit_push1(&c, 0); emit1(&c, 0xf3); // RETURN(0, 32)
    assert(c.len >= 520);
    return c;
}

typedef struct {
    const CodeBuf *code;
    int id;
    int use_v2;
} SeqArg;

static void *seq_worker(void *opaque) {
    SeqArg *a = opaque;
    TestHost *h = calloc(1, sizeof *h);
    assert(h != NULL);
    init_host(h, a->use_v2, EVMC_OSAKA, 1000 + a->id);
    add_account(h, 0x55, a->code->buf, a->code->len);
    struct evmc_message m = make_msg(0x55, a->code->buf, a->code->len, NULL, 0, 2000000);
    struct evmc_result r;
    run_frame(h, &m, &r);
    assert(r.status_code == EVMC_SUCCESS && r.output_size == 32);
    uint64_t expected = 30180 + (uint64_t)(1000 + a->id);
    uint64_t got = ((uint64_t)r.output_data[30] << 8) | r.output_data[31];
    assert(got == expected);
    state_free(&r);
    free(h);
    return NULL;
}

typedef struct {
    pthread_mutex_t mu;
    pthread_cond_t cv;
    int count, target;
} Barrier;
static void bar_init(Barrier *b, int target) {
    pthread_mutex_init(&b->mu, NULL);
    pthread_cond_init(&b->cv, NULL);
    b->count = 0; b->target = target;
}
static void bar_wait(Barrier *b) {
    pthread_mutex_lock(&b->mu);
    if (++b->count == b->target) pthread_cond_broadcast(&b->cv);
    else while (b->count < b->target) pthread_cond_wait(&b->cv, &b->mu);
    pthread_mutex_unlock(&b->mu);
}

typedef struct {
    const CodeBuf *code;
    Barrier *bar;
    int id;
} ConcArg;

static void *conc_worker(void *opaque) {
    ConcArg *ca = opaque;
    TestHost *h = calloc(1, sizeof *h);
    assert(h != NULL);
    // Warm this thread's TLS Keccak cache first, then synchronize behind barrier so all 4
    // threads overlap depth-0 execution simultaneously -> forces cold_vm_thread()!
    for (int phase = 0; phase < 2; phase++) {
        if (phase == 1) bar_wait(ca->bar);
        int iters = (phase == 0) ? 1 : 8;
        for (int k = 0; k < iters; k++) {
            init_host(h, 1, EVMC_OSAKA, 2000 + ca->id * 20 + k);
            add_account(h, 0x55, ca->code->buf, ca->code->len);
            struct evmc_message m = make_msg(0x55, ca->code->buf, ca->code->len, NULL, 0, 2000000);
            struct evmc_result r;
            run_frame(h, &m, &r);
            assert(r.status_code == EVMC_SUCCESS && r.output_size == 32);
            uint64_t expected = 30180 + (uint64_t)(2000 + ca->id * 20 + k);
            uint64_t got = ((uint64_t)r.output_data[30] << 8) | r.output_data[31];
            assert(got == expected);
            state_free(&r);
        }
    }
    free(h);
    return NULL;
}

/* ---- Test 6: Fail-closed aborts in forked children ---- */
static void expect_abort_env(const char *dso, const char *mode, const char *no_kc, const char *osaka_only, int rev) {
    pid_t pid = fork();
    assert(pid >= 0);
    if (pid == 0) {
        if (mode) setenv("BENCH_MODE", mode, 1); else unsetenv("BENCH_MODE");
        if (dso) setenv("GUILLOTINE_EVMC", dso, 1); else unsetenv("GUILLOTINE_EVMC");
        if (no_kc) setenv("GUILLOTINE_NO_KECCAK_CACHE", no_kc, 1); else unsetenv("GUILLOTINE_NO_KECCAK_CACHE");
        if (osaka_only) setenv("GUILLOTINE_OSAKA_ONLY", osaka_only, 1); else unsetenv("GUILLOTINE_OSAKA_ONLY");
        if (!mode || strcmp(mode, "guillotine") != 0) {
            (void)state_mode();
            _exit(0);
        }
        TestHost h;
        init_host(&h, 1, rev, 1);
        uint8_t stop[1] = { 0x00 };
        add_account(&h, 0x55, stop, 1);
        struct evmc_message m = make_msg(0x55, stop, 1, NULL, 0, 100000);
        struct evmc_result r;
        run_frame(&h, &m, &r);
        _exit(0);
    }
    int st = 0;
    assert(waitpid(pid, &st, 0) == pid);
    assert(WIFSIGNALED(st) && WTERMSIG(st) == SIGABRT);
}

int main(int argc, char **argv) {
    assert(argc == 2);
    const char *dso = argv[1];

    // Fail-closed guards BEFORE parent initializes state_mode / engine.
    expect_abort_env(dso, "invalid", NULL, NULL, EVMC_OSAKA);
    expect_abort_env(dso, "guillotine", "1", NULL, EVMC_OSAKA);
    expect_abort_env(dso, "guillotine", NULL, "1", EVMC_PRAGUE);
    expect_abort_env(dso, "guillotine", NULL, NULL, EVMC_SHANGHAI);

    setenv("BENCH_MODE", "guillotine", 1);
    setenv("GUILLOTINE_EVMC", dso, 1);
    unsetenv("GUILLOTINE_NO_KECCAK_CACHE");
    unsetenv("GUILLOTINE_OSAKA_ONLY");

    // Verify state_mode() caches via atomic fast path even after env unset.
    assert(state_mode() == 1);
    unsetenv("BENCH_MODE");
    assert(state_mode() == 1);

    // Run full parity, rollback, nested, and host-surface suites on BOTH legacy and v2 paths!
    for (int use_v2 = 0; use_v2 <= 1; use_v2++) {
        test_storage_and_rollback(use_v2);
        test_nested_barrier_and_static(use_v2);
        test_recursive_depth_and_outputs(use_v2);
        test_host_surface_and_multifork(use_v2);
    }

    // Tier 2 JIT lifecycle + LIFO pool verification against real libguillotine_evmc!
    void *handle = dlopen(dso, RTLD_NOW | RTLD_LOCAL);
    assert(handle != NULL);
    bool (*get_stats)(struct evmc_vm *, struct guillotine_evmc_stats *) = dlsym(handle, "guillotine_evmc_get_stats");
    int (*wb_stats)(struct evmc_vm *, struct guillotine_wb_stats_v1 *) = dlsym(handle, "guillotine_evmc_writeback_stats_v1");
    assert(get_stats && wb_stats);

    CodeBuf t2 = make_tier2_contract();
    for (int i = 0; i < 5; i++) {
        SeqArg sa = { .code = &t2, .id = i, .use_v2 = 1 };
        seq_worker(&sa);
    }
    struct guillotine_evmc_stats st_before = {0};
    assert(get_stats(NULL, &st_before));
    assert(st_before.compiled >= 1 && st_before.native_frames >= 3 && st_before.compile_failures == 0);

    // 4 sequential pthreads MUST reuse the single hot LIFO VM -> 0 new compiles, +4 native frames!
    for (int i = 0; i < 4; i++) {
        pthread_t th;
        SeqArg sa = { .code = &t2, .id = 100 + i, .use_v2 = (i & 1) };
        assert(!pthread_create(&th, NULL, seq_worker, &sa));
        assert(!pthread_join(th, NULL));
    }
    struct guillotine_evmc_stats st_after_seq = {0};
    assert(get_stats(NULL, &st_after_seq));
    assert(st_after_seq.compiled == st_before.compiled);
    assert(st_after_seq.native_frames == st_before.native_frames + 4);

    // 4 concurrent pthreads after TLS Keccak warmup -> exercises cold_vm_thread on real DSO!
    Barrier bar;
    bar_init(&bar, 4);
    pthread_t ths[4];
    ConcArg ca[4];
    for (int i = 0; i < 4; i++) {
        ca[i].code = &t2;
        ca[i].bar = &bar;
        ca[i].id = i;
        assert(!pthread_create(&ths[i], NULL, conc_worker, &ca[i]));
    }
    for (int i = 0; i < 4; i++) assert(!pthread_join(ths[i], NULL));

    struct guillotine_evmc_stats st_final = {0};
    struct guillotine_wb_stats_v1 wb_final = {0};
    assert(get_stats(NULL, &st_final));
    assert(wb_stats(NULL, &wb_final) == 1);
    assert(st_final.compile_failures == 0 && st_final.contention_frames == 0);
    assert(wb_final.failures == 0 && wb_final.frames == st_final.native_frames + st_final.interpreted_frames);

    printf("PASS c-stateful real-DSO suite: native=%" PRIu64 " compiled=%" PRIu64
           " interpreted=%" PRIu64 " wb_frames=%" PRIu64 " published=%" PRIu64
           " discarded=%" PRIu64 " contention=%" PRIu64 "\n",
           st_final.native_frames, st_final.compiled, st_final.interpreted_frames,
           wb_final.frames, wb_final.published, wb_final.discarded, st_final.contention_frames);
    return 0;
}
