#if defined(__linux__) && !defined(_GNU_SOURCE)
#define _GNU_SOURCE
#endif
#include "profile.h"
// EVMC v12 shared host bridge for ethrex and Nimbus.
// Supports both legacy monolithic dispatch (state_run / state_run_rev) and
// direct typed callbacks (state_run_v2) over the same LIFO VM pool and guards.
#include "state_host.h"
#include "tier2.h"
#include <dlfcn.h>
#include <inttypes.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define REQUIRE(x) do { if (__builtin_expect(!(x), 0)) { fprintf(stderr, "stateful: failed %s\n", #x); abort(); } } while (0)
#define STATE_INLINE_OUT 512
#define VM_POOL_MAX 256

typedef evmc_address A;
typedef evmc_bytes32 W;
typedef struct evmc_result R;
typedef struct evmc_message M;
typedef StateTx Tx;

typedef struct evmc_host_context {
    void *user;
    state_dispatch_fn send;
    const StateVtable *vt;
    uint8_t call_out[STATE_INLINE_OUT];
} H;

#ifdef STATE_TIMED
#define AUDIT(x) ((void)0)
#else
#define AUDIT(x) (x)
#endif

#include "bridge.h"
#include "worker.h"

static _Thread_local uintptr_t stack_bottom;
static _Thread_local uintptr_t stack_top;
static _Thread_local size_t stack_bytes;
static _Thread_local Tx cached_tx;
static _Thread_local int cached_tx_valid;
static _Thread_local R *active_call_res;
static _Thread_local uint8_t *active_call_out;
static _Thread_local struct evmc_vm *active_vm;
static _Thread_local struct {
    uint64_t frames, stock, precompiles, reverts, errors, creates, operations[16];
    int depth, max_depth;
    uintptr_t outer, span, stack_size;
    uint64_t delegated;
} counters;

static void init_thread_stack(void) {
#ifdef __APPLE__
    pthread_t self = pthread_self();
    size_t bytes = pthread_get_stacksize_np(self);
    uintptr_t top = (uintptr_t)pthread_get_stackaddr_np(self);
    REQUIRE(bytes > 262144 && top > bytes);
    stack_bottom = top - bytes;
    stack_top = top;
    stack_bytes = bytes;
#else
    pthread_attr_t attr;
    void *addr = NULL;
    size_t bytes = 0;
    size_t guard = 0;
    REQUIRE(!pthread_getattr_np(pthread_self(), &attr));
    REQUIRE(!pthread_attr_getstack(&attr, &addr, &bytes));
    int grc = pthread_attr_getguardsize(&attr, &guard);
    REQUIRE(!pthread_attr_destroy(&attr));
    REQUIRE(addr != NULL && bytes > 262144);
    uintptr_t lo = (uintptr_t)addr;
    uintptr_t hi = lo + bytes;
    if (grc == 0 && guard < bytes && (bytes - guard) > 262144) {
        lo += guard;
        bytes -= guard;
    }
    stack_bottom = lo;
    stack_top = hi;
    stack_bytes = bytes;
#endif
}

static void release_heap_output(const R *r) { free((void *)r->output_data); }

void state_output(R *r, const uint8_t *buf, size_t len) {
    if (!len) return;
    if (r == active_call_res && active_call_out && len <= STATE_INLINE_OUT) {
        if (buf != active_call_out) memcpy(active_call_out, buf, len);
        r->output_data = active_call_out;
        r->output_size = len;
        r->release = NULL;
        return;
    }
    uint8_t *p = malloc(len);
    REQUIRE(p);
    memcpy(p, buf, len);
    r->output_data = p;
    r->output_size = len;
    r->release = release_heap_output;
}

void state_free(R *r) {
    if (r->release) r->release(r);
}

/* ---- Legacy monolithic dispatch callbacks ---- */
static int64_t op(H *h, int id, const void *a, const void *b, void *out, size_t x, size_t y) {
    AUDIT(counters.operations[id]++);
    return h->send(h->user, id, a, b, out, x, y);
}
static bool leg_exists(H *h, const A *a) { return op(h, 0, a, NULL, NULL, 0, 0) != 0; }
static W leg_get(H *h, const A *a, const W *k) { REQUIRE(wb_control); W w = {0}; op(h, 1, a, k, &w, 0, 0); return w; }
static int leg_set(H *h, const A *a, const W *k, const W *v) { REQUIRE(wb_control); return (int)op(h, 2, a, k, (void *)v, 0, 0); }
static W leg_balance(H *h, const A *a) { W w = {0}; op(h, 3, a, NULL, &w, 0, 0); return w; }
static size_t leg_size(H *h, const A *a) { return (size_t)op(h, 4, a, NULL, NULL, 0, 0); }
static W leg_hash(H *h, const A *a) { W w = {0}; op(h, 5, a, NULL, &w, 0, 0); return w; }
static size_t leg_copy(H *h, const A *a, size_t offset, uint8_t *buf, size_t n) { return (size_t)op(h, 6, a, NULL, buf, offset, n); }
static bool leg_destruct(H *h, const A *a, const A *b) { return op(h, 7, a, b, NULL, 0, 0) != 0; }

static R finalize_child_result(const M *m, R r) {
    // A creator with exhausted nonce fails before child execution and keeps
    // the forwarded gas. EVMC only permits retained gas on SUCCESS/REVERT.
    if (m->kind >= EVMC_CREATE && r.status_code == EVMC_FAILURE && r.gas_left > 0) {
        REQUIRE(r.gas_left == m->gas && !r.output_size && !r.gas_refund);
        r.status_code = EVMC_REVERT;
    }
    REQUIRE(r.status_code >= 0 && r.gas_left >= 0 && r.gas_left <= m->gas);
    return r;
}

static R leg_call(H *h, const M *m) {
    R r = {.status_code = EVMC_INTERNAL_ERROR};
    REQUIRE(m->kind <= EVMC_CREATE2);
    if (m->flags & EVMC_DELEGATED) AUDIT(counters.delegated++);
    REQUIRE(m->depth <= 1024);
    R *prev_res = active_call_res;
    uint8_t *prev_out = active_call_out;
    active_call_res = &r;
    active_call_out = h->call_out;
    op(h, 8, m, NULL, &r, 0, 0);
    active_call_res = prev_res;
    active_call_out = prev_out;
    return finalize_child_result(m, r);
}

static Tx leg_tx(H *h) {
    AUDIT(counters.operations[9]++);
    if (__builtin_expect(cached_tx_valid, 1)) return cached_tx;
    Tx t = {0};
    h->send(h->user, 9, NULL, NULL, &t, 0, 0);
    cached_tx = t;
    cached_tx_valid = 1;
    return t;
}

static W leg_block(H *h, int64_t i) { W w = {0}; if (i >= 0) op(h, 10, NULL, NULL, &w, (size_t)i, 0); return w; }
static void leg_emit(H *h, const A *a, const uint8_t *b, size_t n, const W *t, size_t count) { op(h, 11, a, b, (void *)t, n, count); }
static int leg_access_a(H *h, const A *a) { return (int)op(h, 12, a, NULL, NULL, 0, 0); }
static int leg_access_s(H *h, const A *a, const W *k) { REQUIRE(wb_control); return (int)op(h, 13, a, k, NULL, 0, 0); }
static W leg_tget(H *h, const A *a, const W *k) { W w = {0}; op(h, 14, a, k, &w, 0, 0); return w; }
static void leg_tset(H *h, const A *a, const W *k, const W *v) { op(h, 15, a, k, (void *)v, 0, 0); }

/* ---- Direct typed vtable callbacks (state_run_v2) ---- */
static bool v2_exists(H *h, const A *a) {
    AUDIT(counters.operations[0]++);
    return h->vt->account_exists(h->user, a->bytes) != 0;
}
static W v2_get(H *h, const A *a, const W *k) {
    REQUIRE(wb_control);
    AUDIT(counters.operations[1]++);
    W w = {0};
    REQUIRE(h->vt->get_storage != NULL);
    h->vt->get_storage(h->user, a->bytes, k->bytes, w.bytes);
    return w;
}
static int v2_set(H *h, const A *a, const W *k, const W *v) {
    REQUIRE(wb_control);
    AUDIT(counters.operations[2]++);
    REQUIRE(h->vt->set_storage != NULL);
    return h->vt->set_storage(h->user, a->bytes, k->bytes, v->bytes);
}
static W v2_balance(H *h, const A *a) {
    AUDIT(counters.operations[3]++);
    W w = {0};
    h->vt->get_balance(h->user, a->bytes, w.bytes);
    return w;
}
static size_t v2_size(H *h, const A *a) {
    AUDIT(counters.operations[4]++);
    return h->vt->get_code_size(h->user, a->bytes);
}
static W v2_hash(H *h, const A *a) {
    AUDIT(counters.operations[5]++);
    W w = {0};
    h->vt->get_code_hash(h->user, a->bytes, w.bytes);
    return w;
}
static size_t v2_copy(H *h, const A *a, size_t offset, uint8_t *buf, size_t n) {
    AUDIT(counters.operations[6]++);
    return h->vt->copy_code(h->user, a->bytes, offset, buf, n);
}
static bool v2_destruct(H *h, const A *a, const A *b) {
    AUDIT(counters.operations[7]++);
    return h->vt->selfdestruct(h->user, a->bytes, b->bytes) != 0;
}
static R v2_call(H *h, const M *m) {
    R r = {.status_code = EVMC_INTERNAL_ERROR};
    REQUIRE(m->kind <= EVMC_CREATE2);
    if (m->flags & EVMC_DELEGATED) AUDIT(counters.delegated++);
    REQUIRE(m->depth <= 1024);
    AUDIT(counters.operations[8]++);
    R *prev_res = active_call_res;
    uint8_t *prev_out = active_call_out;
    active_call_res = &r;
    active_call_out = h->call_out;
    h->vt->call(h->user, m, &r);
    active_call_res = prev_res;
    active_call_out = prev_out;
    return finalize_child_result(m, r);
}
static Tx v2_tx(H *h) {
    AUDIT(counters.operations[9]++);
    if (__builtin_expect(cached_tx_valid, 1)) return cached_tx;
    Tx t = {0};
    h->vt->tx_context(h->user, &t);
    cached_tx = t;
    cached_tx_valid = 1;
    return t;
}
static W v2_block(H *h, int64_t i) {
    W w = {0};
    if (i >= 0) {
        AUDIT(counters.operations[10]++);
        h->vt->get_block_hash(h->user, i, w.bytes);
    }
    return w;
}
static void v2_emit(H *h, const A *a, const uint8_t *b, size_t n, const W *t, size_t count) {
    AUDIT(counters.operations[11]++);
    h->vt->emit_log(h->user, a->bytes, b, n, count ? t[0].bytes : NULL, count);
}
static int v2_access_a(H *h, const A *a) {
    AUDIT(counters.operations[12]++);
    return h->vt->access_account(h->user, a->bytes);
}
static int v2_access_s(H *h, const A *a, const W *k) {
    REQUIRE(wb_control);
    AUDIT(counters.operations[13]++);
    REQUIRE(h->vt->access_storage != NULL);
    return h->vt->access_storage(h->user, a->bytes, k->bytes);
}
static W v2_tget(H *h, const A *a, const W *k) {
    AUDIT(counters.operations[14]++);
    W w = {0};
    h->vt->get_transient(h->user, a->bytes, k->bytes, w.bytes);
    return w;
}
static void v2_tset(H *h, const A *a, const W *k, const W *v) {
    AUDIT(counters.operations[15]++);
    h->vt->set_transient(h->user, a->bytes, k->bytes, v->bytes);
}

#define CB(f) __typeof__(&f) f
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

static const struct evmc_host_interface api_legacy = {
    leg_exists, leg_get, leg_set, leg_balance, leg_size, leg_hash, leg_copy, leg_destruct,
    leg_call, leg_tx, leg_block, leg_emit, leg_access_a, leg_access_s, leg_tget, leg_tset
};

static const struct evmc_host_interface api_v2 = {
    v2_exists, v2_get, v2_set, v2_balance, v2_size, v2_hash, v2_copy, v2_destruct,
    v2_call, v2_tx, v2_block, v2_emit, v2_access_a, v2_access_s, v2_tget, v2_tset
};

/* ---- Cached BENCH_MODE with atomic fast path ---- */
static pthread_once_t mode_once = PTHREAD_ONCE_INIT;
static int cached_bench_mode = -1;

static void init_mode(void) {
    const char *m = getenv("BENCH_MODE");
    REQUIRE(m && (!strcmp(m, "stock") || !strcmp(m, "guillotine")));
    __atomic_store_n(&cached_bench_mode, !strcmp(m, "guillotine"), __ATOMIC_RELEASE);
}

int state_mode(void) {
    int m = __atomic_load_n(&cached_bench_mode, __ATOMIC_ACQUIRE);
    if (__builtin_expect(m >= 0, 1)) return m;
    REQUIRE(!pthread_once(&mode_once, init_mode));
    return __atomic_load_n(&cached_bench_mode, __ATOMIC_ACQUIRE);
}

void state_native(int precompile) {
    if (precompile) {
        AUDIT(counters.precompiles++);
    } else {
        REQUIRE(!state_mode());
        AUDIT(counters.stock++);
    }
}

/* ---- Engine initialization and LIFO EVMC VM pool ---- */
static void *lib;
static struct evmc_vm *(*create)(void);
static const char *fusion, *jit;
static int osaka_only;
static int engine_ready;
static __typeof__(&guillotine_evmc_get_stats) read_stats;
static __typeof__(&guillotine_evmc_keccak_cache_state) cache_state;
static __typeof__(&guillotine_evmc_profile_v1) profile_query;
static pthread_once_t once = PTHREAD_ONCE_INIT;
static pthread_mutex_t vm_pool_mu = PTHREAD_MUTEX_INITIALIZER;
static struct evmc_vm *vm_pool[VM_POOL_MAX];
static size_t vm_pool_len = 0;

static void initialize_engine(void) {
    if (!state_mode()) return;
    fusion = getenv("FUSION");
    if (!fusion) fusion = "1";
    const char *strict = getenv("GUILLOTINE_OSAKA_ONLY");
    if (strict && !strcmp(strict, "1")) osaka_only = 1;
    const char *path = getenv("GUILLOTINE_EVMC");
    if (!path || !*path) path = getenv("GUILLOTINE_EVMC_LIB");
    REQUIRE(path && *path);
    lib = dlopen(path, RTLD_NOW | RTLD_LOCAL);
    if (!lib) fprintf(stderr, "%s\n", dlerror());
    REQUIRE(lib);
    wb_init(lib);
    REQUIRE(!wb_control);
    __typeof__(&guillotine_evmc_nonllvm_v1) safe = dlsym(lib, "guillotine_evmc_nonllvm_v1");
    REQUIRE(safe && safe() == 1);
    create = dlsym(lib, "evmc_create_guillotine");
    REQUIRE(create && !getenv("GUILLOTINE_NO_KECCAK_CACHE"));
    jit = getenv("JIT");
    if (!jit) jit = "1";
    REQUIRE(!strcmp(jit, "1") || !strcmp(jit, "0"));
    cache_state = dlsym(lib, "guillotine_evmc_keccak_cache_state");
    read_stats = dlsym(lib, "guillotine_evmc_get_stats");
    profile_query = dlsym(lib, "guillotine_evmc_profile_v1");
    REQUIRE(cache_state && profile_query && (read_stats || !strcmp(jit, "0")));
    __atomic_store_n(&engine_ready, 1, __ATOMIC_RELEASE);
}

static struct evmc_vm *create_verified_vm(void) {
    REQUIRE(cache_state() == 0);
    struct evmc_vm *vm = create();
    REQUIRE(vm && vm->abi_version == EVMC_ABI_VERSION && vm->execute && vm->set_option);
    REQUIRE(vm->set_option(vm, "keccak_cache", "1") == EVMC_SET_OPTION_SUCCESS);
    REQUIRE(vm->set_option(vm, "jit", jit) == EVMC_SET_OPTION_SUCCESS);
    REQUIRE(vm->set_option(vm, "cold_tier0", "1") == EVMC_SET_OPTION_SUCCESS);
    REQUIRE(vm->set_option(vm, "fusion", fusion) == EVMC_SET_OPTION_SUCCESS);
    REQUIRE(vm->set_option(vm, "host_journal", "1") == EVMC_SET_OPTION_SUCCESS);
    REQUIRE(cache_state() == 0);
    wb_configure(vm);
    REQUIRE(check_guillotine_worker(lib, vm));
    REQUIRE(vm->set_option(vm, "jit_eager", "0") == EVMC_SET_OPTION_SUCCESS);
    REQUIRE(vm->set_option(vm, "keccak_cache_entries", "131072") == EVMC_SET_OPTION_SUCCESS);
    struct guillotine_profile_v1 p = {0};
    REQUIRE(profile_query(vm, &p) == 1);
    REQUIRE(p.kc_entries == 131072 && p.kc_entry_bytes == 128 && p.kc_input_limit == 87 && p.kc_enabled == 1);
    REQUIRE(p.jit_enabled == 1 && !p.call_count && p.threshold == 2 && p.min_code_bytes == 256 && p.capacity == 2048);
    REQUIRE(p.gas_min == 500000 && p.gas_per_byte == 512 && p.compile_floor_bytes == 512);
    REQUIRE(p.fusion == 1 && p.cold_tier0 == 1 && !p.bg_workers && !p.llvm_threshold);
    REQUIRE(cache_state() == 0);
    struct guillotine_evmc_stats config = {0};
    REQUIRE(read_stats);
    REQUIRE(read_stats(vm, &config));
    REQUIRE(config.jit_enabled == (uint64_t)(jit[0] - '0'));
    REQUIRE(config.keccak_cache && (config.jit_supported || !config.jit_enabled));
#ifndef STATE_TIMED
    fprintf(stderr, "stateful: %s %s fusion=%s jit=%s cold=1 journal=1 keccak=1\n",
            vm->name, vm->version, fusion, jit);
    fprintf(stderr, "keccak-cache: 0\n");
    fprintf(stderr, "jit: enabled=%" PRIu64 " supported=%" PRIu64 " threshold=%" PRIu64 "\n",
            config.jit_enabled, config.jit_supported, config.call_threshold);
#endif
    return vm;
}

static void *cold_vm_thread(void *arg) {
    (void)arg;
    return create_verified_vm();
}

static struct evmc_vm *checkout_vm(void) {
    if (__builtin_expect(!__atomic_load_n(&engine_ready, __ATOMIC_ACQUIRE), 0)) {
        REQUIRE(!pthread_once(&once, initialize_engine));
    }
    struct evmc_vm *vm = NULL;
    REQUIRE(!pthread_mutex_lock(&vm_pool_mu));
    if (vm_pool_len > 0) vm = vm_pool[--vm_pool_len];
    REQUIRE(!pthread_mutex_unlock(&vm_pool_mu));
    if (__builtin_expect(vm != NULL, 1)) return vm;
    int cs = cache_state();
    REQUIRE(cs >= 0);
    if (cs == 0) return create_verified_vm();
    // This thread already warmed its TLS Keccak cache while using a pooled VM.
    // Spawn a one-shot cold helper thread so check_guillotine_worker() still
    // verifies cold()==0 without weakening startup guards.
    pthread_t helper;
    void *created = NULL;
    REQUIRE(!pthread_create(&helper, NULL, cold_vm_thread, NULL));
    REQUIRE(!pthread_join(helper, &created));
    REQUIRE(created != NULL);
    return (struct evmc_vm *)created;
}

static void checkin_vm(struct evmc_vm *vm) {
    if (!vm) return;
    REQUIRE(!pthread_mutex_lock(&vm_pool_mu));
    if (vm_pool_len < VM_POOL_MAX) {
        vm_pool[vm_pool_len++] = vm;
        vm = NULL;
    }
    REQUIRE(!pthread_mutex_unlock(&vm_pool_mu));
    if (vm) vm->destroy(vm);
}

static void destroy_vm_pool(void) {
    REQUIRE(!pthread_mutex_lock(&vm_pool_mu));
    size_t n = vm_pool_len;
    struct evmc_vm *local[VM_POOL_MAX];
    for (size_t i = 0; i < n; i++) local[i] = vm_pool[i];
    vm_pool_len = 0;
    REQUIRE(!pthread_mutex_unlock(&vm_pool_mu));
    for (size_t i = 0; i < n; i++) local[i]->destroy(local[i]);
}

#ifndef STATE_TIMED
static void __attribute__((destructor)) release_vm_pool(void) {
    if (lib) destroy_vm_pool();
}
#endif

static void state_run_impl(void *user, state_dispatch_fn send, const StateVtable *vt,
                           int rev, M *m, R *r) {
    REQUIRE(state_mode() && m->depth >= 0 && m->depth <= 1024 && m->gas >= 0);
    REQUIRE(m->depth == counters.depth);
    H h;
    h.user = user;
    h.send = send;
    h.vt = vt;
    uintptr_t sp = (uintptr_t)&h;
    if (!m->depth) {
        counters.outer = sp;
        if (__builtin_expect(!stack_bytes, 0)) init_thread_stack();
        counters.stack_size = stack_bytes;
        REQUIRE(sp > stack_bottom && sp < stack_top);
        cached_tx_valid = 0;
        REQUIRE(!active_vm);
        active_vm = checkout_vm();
    } else {
        REQUIRE(active_vm != NULL);
    }
    REQUIRE(osaka_only ? (rev == EVMC_OSAKA) : (rev >= EVMC_CANCUN && rev <= EVMC_OSAKA));
    if (m->depth > counters.max_depth) {
        counters.max_depth = m->depth;
        counters.span = counters.outer - sp;
        // Native stack exhaustion is a fatal integration error, never an EVM halt.
        REQUIRE(sp > stack_bottom + 262144);
    }
    AUDIT(counters.frames++);
    if (m->kind == EVMC_CREATE || m->kind == EVMC_CREATE2) {
        // Already initialized by the client. Its creation finalizer owns
        // code validation and deposit gas. Initcode sees empty calldata.
        AUDIT(counters.creates++);
        m->kind = EVMC_CALL;
        m->input_data = NULL;
        m->input_size = 0;
    }
    counters.depth++;
    struct evmc_vm *vm = active_vm;
    const struct evmc_host_interface *iface = vt ? &api_v2 : &api_legacy;
    *r = vm->execute(vm, iface, &h, (enum evmc_revision)rev, m, m->code, m->code_size);
    counters.depth--;
    REQUIRE(r->status_code >= 0 && r->status_code <= EVMC_INSUFFICIENT_BALANCE);
    REQUIRE(r->gas_left >= 0 && r->gas_left <= m->gas);
    if (r->status_code == EVMC_REVERT) {
        AUDIT(counters.reverts++);
    } else if (r->status_code != EVMC_SUCCESS) {
        AUDIT(counters.errors++);
        REQUIRE(!r->gas_left && !r->output_size);
    }
    if (!counters.depth) {
        cached_tx_valid = 0;
#ifndef STATE_TIMED
        const char *cov = getenv("COVERAGE");
        if (cov) {
            int cache = cache_state();
            REQUIRE(cache >= 0 && cache <= 2);
            static _Thread_local int last_cache;
            if (cache != last_cache) fprintf(stderr, "keccak-cache: %d\n", cache);
            last_cache = cache;
            FILE *f = fopen(cov, "a");
            REQUIRE(f);
            fprintf(f, "{\"keccak\":%d,", cache);
            wb_report(vm, f);
            if (read_stats) {
                struct guillotine_evmc_stats st = {0};
                REQUIRE(read_stats(NULL, &st));
                fprintf(f,
                        "\"stats\":{\"native\":%" PRIu64 ",\"compiled\":%" PRIu64
                        ",\"interpreted\":%" PRIu64 ",\"failures\":%" PRIu64
                        ",\"unhashed\":%" PRIu64 ",\"contention\":%" PRIu64 "},",
                        st.native_frames, st.compiled, st.interpreted_frames, st.compile_failures,
                        st.unhashed_frames, st.contention_frames);
            }
            fprintf(f,
                    "\"max_depth\":%d,\"stack_size\":%zu,\"stack_span\":%zu,\"delegated\":%" PRIu64 ",",
                    counters.max_depth, counters.stack_size, counters.span, counters.delegated);
            fprintf(f,
                    "\"engine\":\"guillotine\",\"gas\":%" PRId64 ",\"left\":%" PRId64
                    ",\"status\":%d,\"refund\":%" PRId64 ",\"output_len\":%zu,\"frames\":%" PRIu64
                    ",\"stock\":%" PRIu64 ",\"precompiles\":%" PRIu64 ",\"creates\":%" PRIu64
                    ",\"reverts\":%" PRIu64 ",\"errors\":%" PRIu64 ",\"callbacks\":[",
                    m->gas, r->gas_left, r->status_code, r->gas_refund, r->output_size,
                    counters.frames, counters.stock, counters.precompiles, counters.creates,
                    counters.reverts, counters.errors);
            for (int i = 0; i < 16; i++) fprintf(f, "%s%" PRIu64 "", i ? "," : "", counters.operations[i]);
            REQUIRE(fputs("]}\n", f) >= 0 && !fclose(f));
            memset(&counters, 0, sizeof counters);
        } else {
            counters.max_depth = 0;
        }
#else
        counters.max_depth = 0;
#endif
        struct evmc_vm *done_vm = active_vm;
        active_vm = NULL;
        checkin_vm(done_vm);
    }
}

void state_run(void *user, state_dispatch_fn send, M *m, R *r) {
    REQUIRE(send != NULL);
    state_run_impl(user, send, NULL, EVMC_OSAKA, m, r);
}

void state_run_rev(void *user, state_dispatch_fn send, int rev, M *m, R *r) {
    REQUIRE(send != NULL);
    state_run_impl(user, send, NULL, rev, m, r);
}

void state_run_v2(void *user, const StateVtable *vt, int rev, M *m, R *r) {
    REQUIRE(vt != NULL && vt->wb_load && vt->wb_apply && vt->call && vt->tx_context);
    state_run_impl(user, NULL, vt, rev, m, r);
}
