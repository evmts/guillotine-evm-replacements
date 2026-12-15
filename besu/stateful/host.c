// EVMC v12 JNI host for Besu 26.11.3 against the pinned Guillotine build.
// No instruction filter or stock fallback.
// Direct per-thread io/wb/tx ByteBuffers, cached JNI IDs, coalesced write-back
// flushes (piggybacked onto childCall, emit, and execute return), RAM-only WARM
// code-size/EIP-7702 23B hints, inline input (<=4096B) and output (<=512B),
// pooled 24 KiB code slabs (region-copy only, zero JNI array pinning), and LIFO EVMC VM pool.
#include <dlfcn.h>
#include <jni.h>
#include <pthread.h>
#include <stdlib.h>
#include <string.h>

#include "evmc_guillotine.h"
#include "profile.h"
#include "tier2.h"
#include "writeback.h"

static int (*profile)(struct evmc_vm *, struct guillotine_profile_v1 *);
static int (*nonllvm)(void);
static uint64_t (*memory_limit)(void);

#include "worker.h"

#define BESU_IO_MIN_CAP 32768
#define BESU_WB_MIN_CAP 8192
#define BESU_HDR0_CAP 96
#define BESU_CODE0_CAP 24576
#define BESU_ARENA_FIXED (BESU_IO_MIN_CAP + BESU_WB_MIN_CAP + BESU_HDR0_CAP + BESU_CODE0_CAP)
#define BESU_INLINE_INPUT 512
#define BESU_INLINE_EXEC_IN 4096
#define BESU_INLINE_CODE 24576
#define BESU_INLINE_CHILD_IN 4096
#define BESU_INLINE_LOG_DATA 4096
#define BESU_INLINE_OUT 16384
#define BESU_CHILD_INLINE_OUT 512
#define BESU_CODE_SLAB_CAP 24576
#define BESU_CODE_SLAB_DEPTH 16
#define BESU_VM_POOL_MAX 256

#define BESU_FAST_CODE_MASK 0xffffULL
#define BESU_FAST_IN_SHIFT 16
#define BESU_FAST_IN_MASK 0xffffULL
#define BESU_FAST_REV_SHIFT 32
#define BESU_FAST_REV_MASK 0xffULL
#define BESU_FAST_DEPTH_SHIFT 40
#define BESU_FAST_DEPTH_MASK 0xfffULL
#define BESU_FAST_READONLY_BIT (1ULL << 52)

#define BESU_RES_WB_SHIFT 8
#define BESU_RES_REFUND_BIT (1ULL << 16)
#define BESU_RES_LARGE_OUT_BIT (1ULL << 17)
#define BESU_RES_CACHE_ERR_BIT (1ULL << 18)
#define BESU_RES_CACHE_SHIFT 19
#define BESU_RES_OUTLEN_SHIFT 24

typedef evmc_address A;
typedef evmc_bytes32 W;
typedef struct evmc_message M;
typedef struct evmc_result R;
typedef struct guillotine_wb_stats_v1 WB;
typedef struct guillotine_evmc_stats Stats;

typedef struct evmc_host_context {
    JNIEnv *env;
    jobject host;
    jthrowable error;
    uint8_t *io;
    uint8_t *wb;
    unsigned char *context;
    size_t context_len;
    int wb_pending;
    A hint_addr;
    size_t hint_len;
    uint8_t hint_code23[23];
    uint8_t hint_state;
    uint8_t call_out[BESU_CHILD_INLINE_OUT];
} H;

typedef struct {
    W price;
    A origin, coinbase;
    int64_t number, timestamp, gas_limit;
    W randao, chain_id, base_fee, blob_fee;
    W *blobs;
    size_t blob_count;
    W *initcodes;
    size_t initcode_count;
} Tx;
_Static_assert(offsetof(Tx, blobs) == 224 && sizeof(Tx) == 256, "EVMC context layout");

static pthread_mutex_t jni_mu = PTHREAD_MUTEX_INITIALIZER;
static int jni_ready;
static jclass cls_ise;
static jmethodID mid_dispatch_io;
static jmethodID mid_emit_log_large;
static jmethodID mid_child;

static void init_jni_ids(JNIEnv *e, jobject obj) {
    if (__builtin_expect(__atomic_load_n(&jni_ready, __ATOMIC_ACQUIRE), 1)) return;
    if (pthread_mutex_lock(&jni_mu)) abort();
    if (!jni_ready) {
        jclass cls = (*e)->GetObjectClass(e, obj);
        if (!cls) abort();
        mid_dispatch_io = (*e)->GetMethodID(e, cls, "dispatchIO", "(IIJ)J");
        mid_emit_log_large = (*e)->GetMethodID(e, cls, "emitLogLarge", "([BII)V");
        mid_child = (*e)->GetMethodID(e, cls, "childCall", "([BIJI)[B");
        (*e)->DeleteLocalRef(e, cls);
        jclass ise = (*e)->FindClass(e, "java/lang/IllegalStateException");
        if (!ise) abort();
        cls_ise = (*e)->NewGlobalRef(e, ise);
        (*e)->DeleteLocalRef(e, ise);
        if (!mid_dispatch_io || !mid_emit_log_large || !mid_child || !cls_ise) abort();
        __atomic_store_n(&jni_ready, 1, __ATOMIC_RELEASE);
    }
    if (pthread_mutex_unlock(&jni_mu)) abort();
}

static void fail(H *h, const char *message) {
    JNIEnv *e = h->env;
    if (!(*e)->ExceptionCheck(e))
        (*e)->ThrowNew(e, cls_ise, message);
    if (!h->error) h->error = (*e)->ExceptionOccurred(e);
    (*e)->ExceptionClear(e);
}

static jbyteArray array(JNIEnv *e, const void *data, size_t n) {
    if (n > INT32_MAX) return NULL;
    jbyteArray b = (*e)->NewByteArray(e, (jsize)n);
    if (b && n) (*e)->SetByteArrayRegion(e, b, 0, (jsize)n, data);
    return b;
}

static jlong call_io(H *h, int op, jint arg1, jlong arg2) {
    JNIEnv *e = h->env;
    if (h->error) return -1;
    jlong res = (*e)->CallLongMethod(e, h->host, mid_dispatch_io, (jint)op, arg1, arg2);
    if ((*e)->ExceptionCheck(e)) {
        fail(h, "host callback");
        return -1;
    }
    return res;
}

static int flush_wb_c(H *h) {
    if (h->wb_pending <= 0) return 1;
    if (h->error) {
        h->wb_pending = 0;
        return 0;
    }
    int count = h->wb_pending;
    h->wb_pending = 0;
    jlong ok = call_io(h, 17, (jint)count, 0);
    return ok == 1 && !h->error;
}

static int batching;

static bool exists(H *h, const A *a) {
    if (h->error || !flush_wb_c(h)) return false;
    memcpy(h->io, a, 20);
    return call_io(h, 0, 0, 0) == 1;
}
static W load(H *h, const A *a, const W *k) {
    if (batching) abort();
    W b = {0};
    if (h->error || !flush_wb_c(h)) return b;
    memcpy(h->io, a, 20);
    memcpy(h->io + 20, k, 32);
    if (call_io(h, 1, 0, 0) == 0 && !h->error) memcpy(&b, h->io, 32);
    return b;
}
static int store(H *h, const A *a, const W *k, const W *v) {
    if (batching) abort();
    if (h->error || !flush_wb_c(h)) return 0;
    memcpy(h->io, a, 20);
    memcpy(h->io + 20, k, 32);
    memcpy(h->io + 52, v, 32);
    jlong st = call_io(h, 2, 0, 0);
    return (st >= 0 && st <= 8 && !h->error) ? (int)st : 0;
}
static W balance(H *h, const A *a) {
    W b = {0};
    if (h->error || !flush_wb_c(h)) return b;
    memcpy(h->io, a, 20);
    if (call_io(h, 3, 0, 0) == 0 && !h->error) memcpy(&b, h->io, 32);
    return b;
}
static size_t codesize(H *h, const A *a) {
    if (h->error) return 0;
    if (h->hint_state != 0 && memcmp(&h->hint_addr, a, 20) == 0) {
        return h->hint_len;
    }
    if (!flush_wb_c(h)) return 0;
    memcpy(h->io, a, 20);
    jlong n = call_io(h, 4, 0, 0);
    return (n > 0 && !h->error) ? (size_t)n : 0;
}
static W codehash(H *h, const A *a) {
    W b = {0};
    if (h->error || !flush_wb_c(h)) return b;
    memcpy(h->io, a, 20);
    if (call_io(h, 5, 0, 0) == 0 && !h->error) memcpy(&b, h->io, 32);
    return b;
}
static size_t copycode(H *h, const A *a, size_t off, uint8_t *out, size_t n) {
    if (h->error || off > INT32_MAX || !n) return 0;
    if (h->hint_state == 2 && off == 0 && n == 23 && memcmp(&h->hint_addr, a, 20) == 0) {
        memcpy(out, h->hint_code23, 23);
        return 23;
    }
    if (!flush_wb_c(h)) return 0;
    size_t total = 0;
    while (total < n && off <= INT32_MAX) {
        size_t rem = n - total;
        size_t chunk = rem > BESU_IO_MIN_CAP ? BESU_IO_MIN_CAP : rem;
        memcpy(h->io, a, 20);
        jlong copied = call_io(h, 6, (jint)chunk, (jlong)off);
        if (h->error || copied <= 0) break;
        if ((size_t)copied > chunk) {
            fail(h, "copycode overflow");
            break;
        }
        memcpy(out + total, h->io, (size_t)copied);
        total += (size_t)copied;
        off += (size_t)copied;
        if ((size_t)copied < chunk) break;
    }
    return total;
}
static bool destroy(H *h, const A *a, const A *b) {
    h->hint_state = 0;
    if (h->error || !flush_wb_c(h)) return false;
    memcpy(h->io, a, 20);
    memcpy(h->io + 20, b, 20);
    return call_io(h, 7, 0, 0) == 1;
}
static Tx context(H *h) {
    Tx t;
    memcpy(&t, h->context, 224);
    size_t bc = (h->context_len - 224) >> 5;
    t.blob_count = bc;
    t.blobs = bc ? (W *)(h->context + 224) : NULL;
    t.initcodes = NULL;
    t.initcode_count = 0;
    return t;
}
static W blockhash(H *h, int64_t n) {
    W b = {0};
    if (h->error || !flush_wb_c(h)) return b;
    if (call_io(h, 10, 0, (jlong)n) == 0 && !h->error) memcpy(&b, h->io, 32);
    return b;
}
static void emit(H *h, const A *a, const uint8_t *d, size_t n, const W *t, size_t count) {
    if (h->error) return;
    if (count > 4) {
        fail(h, "log topic count");
        return;
    }
    int wb_n = h->wb_pending;
    h->wb_pending = 0;
    memcpy(h->io, a, 20);
    if (count) memcpy(h->io + 20, t, count * 32);
    if (n <= BESU_INLINE_LOG_DATA) {
        if (n) memcpy(h->io + 20 + count * 32, d, n);
        jint packed = (jint)((wb_n << 8) | (int)count);
        call_io(h, 11, packed, (jlong)n);
        return;
    }
    JNIEnv *e = h->env;
    jbyteArray data = array(e, d, n);
    if (!data || (*e)->ExceptionCheck(e)) {
        fail(h, "log data");
        goto done;
    }
    (*e)->CallVoidMethod(e, h->host, mid_emit_log_large, data, (jint)count, (jint)wb_n);
    if ((*e)->ExceptionCheck(e)) fail(h, "host log callback");
done:
    if (data) (*e)->DeleteLocalRef(e, data);
}
static int access_account(H *h, const A *a) {
    if (h->error || !flush_wb_c(h)) return 0;
    memcpy(h->io, a, 20);
    jlong res = call_io(h, 12, 0, 0);
    if (h->error || res < 0) return 0;
    uint64_t u = (uint64_t)res;
    uint8_t hs = (uint8_t)((u >> 1) & 3u);
    if (hs != 0) {
        h->hint_addr = *a;
        h->hint_len = (size_t)(u >> 32);
        h->hint_state = hs;
        if (hs == 2) memcpy(h->hint_code23, h->io + 8, 23);
    } else {
        h->hint_state = 0;
    }
    return (int)(u & 1u);
}
static int access_storage(H *h, const A *a, const W *k) {
    if (batching) abort();
    if (h->error || !flush_wb_c(h)) return 0;
    memcpy(h->io, a, 20);
    memcpy(h->io + 20, k, 32);
    return call_io(h, 13, 0, 0) == 1;
}
static W tload(H *h, const A *a, const W *k) {
    W b = {0};
    if (h->error || !flush_wb_c(h)) return b;
    memcpy(h->io, a, 20);
    memcpy(h->io + 20, k, 32);
    if (call_io(h, 14, 0, 0) == 0 && !h->error) memcpy(&b, h->io, 32);
    return b;
}
static void tstore(H *h, const A *a, const W *k, const W *v) {
    if (h->error || !flush_wb_c(h)) return;
    memcpy(h->io, a, 20);
    memcpy(h->io + 20, k, 32);
    memcpy(h->io + 52, v, 32);
    call_io(h, 15, 0, 0);
}
static void free_child_output(const R *r) { free((void *)r->output_data); }
static R child(H *h, const M *m) {
    R r = {.status_code = EVMC_INTERNAL_ERROR};
    JNIEnv *e = h->env;
    h->hint_state = 0;
    if (h->error) return r;
    int wb_n = h->wb_pending;
    h->wb_pending = 0;

    uint8_t *p = h->io;
    memcpy(p, &m->recipient, 20); p += 20;
    int32_t kind = (int32_t)m->kind;
    uint32_t flags = m->flags;
    memcpy(p, &kind, 4); p += 4;
    memcpy(p, &flags, 4); p += 4;
    memcpy(p, &m->sender, 20); p += 20;
    memcpy(p, &m->code_address, 20); p += 20;
    memcpy(p, &m->value, 32); p += 32;
    memcpy(p, &m->create2_salt, 32); p += 32;

    jbyteArray large_in = NULL;
    jint inline_len = -1;
    if (m->input_size <= BESU_INLINE_CHILD_IN) {
        if (m->input_size) memcpy(p, m->input_data, m->input_size);
        inline_len = (jint)m->input_size;
    } else {
        large_in = array(e, m->input_data, m->input_size);
        if (!large_in || (*e)->ExceptionCheck(e)) {
            fail(h, "child input");
            goto done;
        }
    }
    jbyteArray large_out = (*e)->CallObjectMethod(
        e, h->host, mid_child, large_in, inline_len, (jlong)m->gas, (jint)wb_n);
    if ((*e)->ExceptionCheck(e)) {
        fail(h, "child callback");
        goto done_out;
    }
    int32_t status = EVMC_INTERNAL_ERROR;
    int64_t gas_left = 0;
    int32_t out_len = 0;
    memcpy(&status, h->io, 4);
    memcpy(&gas_left, h->io + 4, 8);
    memcpy(&r.create_address, h->io + 12, 20);
    memcpy(&out_len, h->io + 32, 4);
    if (out_len < 0) {
        fail(h, "child output length");
        goto done_out;
    }
    r.status_code = (enum evmc_status_code)status;
    r.gas_left = gas_left;
    if (out_len > 0) {
        if (!large_out) {
            if ((size_t)out_len > BESU_CHILD_INLINE_OUT) {
                fail(h, "child inline overflow");
                r.status_code = EVMC_INTERNAL_ERROR;
                goto done_out;
            }
            memcpy(h->call_out, h->io + 36, (size_t)out_len);
            r.output_data = h->call_out;
            r.output_size = (size_t)out_len;
            r.release = NULL;
        } else {
            jsize actual = (*e)->GetArrayLength(e, large_out);
            if (actual != out_len) {
                fail(h, "child output length mismatch");
                r.status_code = EVMC_INTERNAL_ERROR;
                goto done_out;
            }
            void *buf = malloc((size_t)out_len);
            if (!buf) {
                fail(h, "child output alloc");
                r.status_code = EVMC_INTERNAL_ERROR;
                goto done_out;
            }
            (*e)->GetByteArrayRegion(e, large_out, 0, out_len, buf);
            if ((*e)->ExceptionCheck(e)) {
                free(buf);
                fail(h, "child output copy");
                r.status_code = EVMC_INTERNAL_ERROR;
                goto done_out;
            }
            r.output_data = buf;
            r.output_size = (size_t)out_len;
            r.release = free_child_output;
        }
    }
done_out:
    if (large_out) (*e)->DeleteLocalRef(e, large_out);
done:
    if (large_in) (*e)->DeleteLocalRef(e, large_in);
    return r;
}

struct evmc_host_interface {
    bool (*exists)(H *, const A *);
    W (*load)(H *, const A *, const W *);
    int (*store)(H *, const A *, const W *, const W *);
    W (*balance)(H *, const A *);
    size_t (*codesize)(H *, const A *);
    W (*codehash)(H *, const A *);
    size_t (*copycode)(H *, const A *, size_t, uint8_t *, size_t);
    bool (*destroy)(H *, const A *, const A *);
    R (*child)(H *, const M *);
    Tx (*context)(H *);
    W (*blockhash)(H *, int64_t);
    void (*emit)(H *, const A *, const uint8_t *, size_t, const W *, size_t);
    int (*access_account)(H *, const A *);
    int (*access_storage)(H *, const A *, const W *);
    W (*tload)(H *, const A *, const W *);
    void (*tstore)(H *, const A *, const W *, const W *);
};
static const struct evmc_host_interface host = {
    exists, load, store, balance, codesize, codehash, copycode, destroy,
    child, context, blockhash, emit, access_account, access_storage, tload, tstore
};

static void *worker_library;
static guillotine_bind_v1 bind_wb;
static int (*wb_stats)(struct evmc_vm *, WB *);

static int load_wb(void *raw, const uint8_t *a, const uint8_t *k, uint8_t *original, uint8_t *current) {
    H *h = raw;
    if (h->error || !flush_wb_c(h)) return -1;
    memcpy(h->io, a, 20);
    memcpy(h->io + 20, k, 32);
    jlong warm = call_io(h, 16, 0, 0);
    if (h->error || warm < 0 || warm > 1) return -1;
    memcpy(original, h->io, 32);
    memcpy(current, h->io + 32, 32);
    return (int)warm;
}

static int apply_wb(void *raw, const uint8_t *a, const uint8_t *records, size_t count) {
    H *h = raw;
    if (h->error || !count || count > 64) return 0;
    if (h->wb_pending > 0 && !flush_wb_c(h)) return 0;
    memcpy(h->wb, a, 20);
    memcpy(h->wb + 20, records, 96 * count);
    h->wb_pending = (int)count;
    return 1;
}

static void read_wb(struct evmc_vm *vm, WB *s) {
    if (!wb_stats(vm, s) || s->failures ||
        (vm && (s->enabled != (uint64_t)batching || s->batched != (uint64_t)batching)))
        abort();
}
static void wb_delta(const WB *after, const WB *before, jlong *out) {
    out[0] = (jlong)(after->frames - before->frames);
    out[1] = (jlong)(after->misses - before->misses);
    out[2] = (jlong)(after->hits - before->hits);
    out[3] = (jlong)(after->stores - before->stores);
    out[4] = (jlong)(after->batches - before->batches);
    out[5] = (jlong)(after->published - before->published);
    out[6] = (jlong)(after->barriers - before->barriers);
    out[7] = (jlong)(after->discarded - before->discarded);
    out[8] = (jlong)(after->failures - before->failures);
    out[9] = (jlong)after->peak_slots;
}

typedef struct {
    uint8_t *slabs[BESU_CODE_SLAB_DEPTH];
    int in_use;
    uint8_t *large_out;
    size_t large_out_len;
} CodeSlabPool;
static pthread_key_t slab_key;
static _Thread_local CodeSlabPool *tls_slab_pool;
static void free_code_slabs(void *p) {
    CodeSlabPool *pool = p;
    if (!pool) return;
    for (int i = 0; i < BESU_CODE_SLAB_DEPTH; i++) free(pool->slabs[i]);
    free(pool->large_out);
    free(pool);
}
static inline CodeSlabPool *thread_slab_pool(void) {
    CodeSlabPool *pool = tls_slab_pool;
    if (__builtin_expect(!pool, 0)) {
        pool = calloc(1, sizeof *pool);
        if (!pool || pthread_setspecific(slab_key, pool)) abort();
        tls_slab_pool = pool;
    }
    return pool;
}
static inline uint8_t *borrow_code_slab(size_t n, int *from_pool) {
    if (__builtin_expect(n <= BESU_CODE_SLAB_CAP, 1)) {
        CodeSlabPool *pool = thread_slab_pool();
        if (__builtin_expect(pool->in_use < BESU_CODE_SLAB_DEPTH, 1)) {
            int idx = pool->in_use++;
            uint8_t *slab = pool->slabs[idx];
            if (__builtin_expect(!slab, 0)) {
                slab = malloc(BESU_CODE_SLAB_CAP);
                if (!slab) abort();
                pool->slabs[idx] = slab;
            }
            *from_pool = 1;
            return slab;
        }
    }
    *from_pool = 0;
    uint8_t *buf = malloc(n);
    if (!buf) abort();
    return buf;
}
static inline void return_code_slab(uint8_t *buf, int from_pool) {
    if (!buf) return;
    if (__builtin_expect(from_pool, 1)) {
        CodeSlabPool *pool = tls_slab_pool;
        if (!pool || pool->in_use <= 0) abort();
        pool->in_use--;
    } else {
        free(buf);
    }
}

static pthread_once_t once = PTHREAD_ONCE_INIT;
static int vm_init_done;
static struct evmc_vm *(*create_vm)(void);
static int (*cache_state)(void);
static bool (*get_stats)(struct evmc_vm *, Stats *);
static Stats baseline;
static WB wb_base;
static int tuned;
static int osaka_only;
static pthread_mutex_t vm_pool_mu = PTHREAD_MUTEX_INITIALIZER;
static struct evmc_vm *hot_vm;
static struct evmc_vm *vm_pool[BESU_VM_POOL_MAX];
static size_t vm_pool_len;
static _Thread_local struct evmc_vm *active_vm;
static _Thread_local uint8_t *tls_arena;
static _Thread_local size_t tls_arena_cap;
static _Thread_local int tls_cache_state;
static _Thread_local uint64_t tls_root_calls;
static _Thread_local size_t active_tx_len;

static void delta(const Stats *after, const Stats *before, jlong *d) {
    d[0] = (jlong)(after->native_frames - before->native_frames);
    d[1] = (jlong)(after->compiled - before->compiled);
    d[2] = (jlong)(after->interpreted_frames - before->interpreted_frames);
    d[3] = (jlong)(after->compile_failures - before->compile_failures);
    d[4] = (jlong)(after->unhashed_frames - before->unhashed_frames);
    d[5] = (jlong)(after->contention_frames - before->contention_frames);
}

JNIEXPORT jlongArray JNICALL Java_org_hyperledger_besu_evm_FullHost_processStats(JNIEnv *e, jclass cls) {
    (void)cls;
    Stats s;
    if (!get_stats || !get_stats(NULL, &s) || !s.keccak_cache) abort();
    jlong d[16];
    delta(&s, &baseline, d);
    WB wb;
    read_wb(NULL, &wb);
    wb_delta(&wb, &wb_base, d + 6);
    jlongArray result = (*e)->NewLongArray(e, 16);
    if (result) (*e)->SetLongArrayRegion(e, result, 0, 16, d);
    return result;
}

static void init_vm(void) {
    const char *lib_path = getenv("GUILLOTINE_EVMC_LIB");
    if (!lib_path || !*lib_path) abort();
    void *lib = dlopen(lib_path, RTLD_NOW | RTLD_LOCAL);
    const char *jit = getenv("GUILLOTINE_JIT");
    if (jit && strcmp(jit, "1") && strcmp(jit, "0")) abort();
    const char *wb = getenv("GUILLOTINE_WRITEBACK");
    if (wb && strcmp(wb, "0") && strcmp(wb, "1")) abort();
    const char *strict = getenv("GUILLOTINE_OSAKA_ONLY");
    if (strict && !strcmp(strict, "1")) osaka_only = 1;
    batching = !wb || !strcmp(wb, "1");
    tuned = !jit || !strcmp(jit, "1");
    if (!lib || !(bind_wb = dlsym(lib, "guillotine_evmc_writeback_v1")) ||
        !(wb_stats = dlsym(lib, "guillotine_evmc_writeback_stats_v1")) ||
        !(get_stats = dlsym(lib, "guillotine_evmc_get_stats")) ||
        !get_stats(NULL, &baseline) || getenv("GUILLOTINE_NO_KECCAK_CACHE") ||
        !(cache_state = dlsym(lib, "guillotine_evmc_keccak_cache_state")) ||
        !(create_vm = dlsym(lib, "evmc_create_guillotine")) ||
        pthread_key_create(&slab_key, free_code_slabs))
        abort();
    if (!tuned || !batching ||
        !(profile = dlsym(lib, "guillotine_evmc_profile_v1")) ||
        !(nonllvm = dlsym(lib, "guillotine_evmc_nonllvm_v1")) || nonllvm() != 1 ||
        !(memory_limit = dlsym(lib, "guillotine_evmc_memory_limit_v1")) ||
        memory_limit() != 100ULL * 1024 * 1024)
        abort();
    worker_library = lib;
    read_wb(NULL, &wb_base);
    __atomic_store_n(&vm_init_done, 1, __ATOMIC_RELEASE);
}

static struct evmc_vm *create_verified_vm(void) {
    const char *fusion = getenv("FUSION");
    struct evmc_vm *vm = create_vm();
    if (!vm || vm->abi_version != 12 || !vm->set_option || cache_state() != 0 ||
        vm->set_option(vm, "keccak_cache_entries", "131072") ||
        vm->set_option(vm, "keccak_cache", "1") ||
        vm->set_option(vm, "host_journal", "1") ||
        vm->set_option(vm, "fusion", fusion ? fusion : "1") ||
        vm->set_option(vm, "jit", tuned ? "1" : "0") ||
        vm->set_option(vm, "jit_eager", "0") ||
        vm->set_option(vm, "cold_tier0", "1") ||
        (batching && bind_wb(vm, load_wb, apply_wb) != 1) ||
        vm->set_option(vm, "writeback", batching ? "1" : "0") ||
        vm->set_option(vm, "writeback_empty", "0") ||
        vm->set_option(vm, "writeback_batch", batching ? "1" : "0"))
        abort();
    WB wb;
    read_wb(vm, &wb);
    struct guillotine_profile_v1 got = {0};
    const struct guillotine_profile_v1 expected = {
        131072, 128, 87, 1, 1, 0, 2, 256, 2048, 500000, 512, 512, 1, 1, 0, 0
    };
    if (profile(vm, &got) != 1 || memcmp(&got, &expected, sizeof got)) abort();
    if (!check_guillotine_worker(worker_library, vm)) abort();
    Stats config;
    if (!get_stats(vm, &config) || !config.jit_supported ||
        config.jit_enabled != (uint64_t)tuned || !config.keccak_cache || config.call_threshold != 2)
        abort();
    return vm;
}

static void *cold_vm_thread(void *arg) {
    (void)arg;
    return create_verified_vm();
}

static inline struct evmc_vm *checkout_vm(void) {
    struct evmc_vm *vm = __atomic_exchange_n(&hot_vm, NULL, __ATOMIC_ACQUIRE);
    if (__builtin_expect(vm != NULL, 1)) return vm;
    if (pthread_mutex_lock(&vm_pool_mu)) abort();
    if (vm_pool_len > 0) vm = vm_pool[--vm_pool_len];
    if (pthread_mutex_unlock(&vm_pool_mu)) abort();
    if (__builtin_expect(vm != NULL, 1)) return vm;
    int cs = cache_state();
    if (cs < 0) abort();
    if (cs == 0) return create_verified_vm();
    pthread_t helper;
    void *created = NULL;
    if (pthread_create(&helper, NULL, cold_vm_thread, NULL) ||
        pthread_join(helper, &created) || !created)
        abort();
    return (struct evmc_vm *)created;
}

static inline void checkin_vm(struct evmc_vm *vm) {
    if (!vm) return;
    struct evmc_vm *expected = NULL;
    if (__builtin_expect(
            __atomic_compare_exchange_n(&hot_vm, &expected, vm, 0, __ATOMIC_RELEASE, __ATOMIC_RELAXED),
            1)) {
        return;
    }
    if (pthread_mutex_lock(&vm_pool_mu)) abort();
    if (vm_pool_len < BESU_VM_POOL_MAX) {
        vm_pool[vm_pool_len++] = vm;
        vm = NULL;
    }
    if (pthread_mutex_unlock(&vm_pool_mu)) abort();
    if (vm) vm->destroy(vm);
}

static void __attribute__((destructor)) destroy_vm_pool(void) {
    if (!worker_library) return;
    struct evmc_vm *hvm = __atomic_exchange_n(&hot_vm, NULL, __ATOMIC_ACQUIRE);
    if (hvm) hvm->destroy(hvm);
    if (pthread_mutex_lock(&vm_pool_mu)) return;
    size_t n = vm_pool_len;
    struct evmc_vm *local[BESU_VM_POOL_MAX];
    for (size_t i = 0; i < n; i++) local[i] = vm_pool[i];
    vm_pool_len = 0;
    pthread_mutex_unlock(&vm_pool_mu);
    for (size_t i = 0; i < n; i++) local[i]->destroy(local[i]);
}

static inline int sample_timed_cache_state(void) {
    int cs = tls_cache_state;
    uint64_t rc = tls_root_calls++;
    if (__builtin_expect(cs < 2 && (rc < 4 || (rc & 1023u) == 0), 0)) {
        cs = cache_state();
        if (cs >= 0) tls_cache_state = cs;
    }
    return cs;
}

static inline void release_root_state(void) {
    struct evmc_vm *done_vm = active_vm;
    active_vm = NULL;
    active_tx_len = 0;
    checkin_vm(done_vm);
}

JNIEXPORT jbyteArray JNICALL Java_org_hyperledger_besu_evm_FullHost_takeLargeOutput(JNIEnv *e, jobject obj) {
    (void)obj;
    CodeSlabPool *pool = tls_slab_pool;
    if (!pool || !pool->large_out || !pool->large_out_len) abort();
    uint8_t *buf = pool->large_out;
    size_t len = pool->large_out_len;
    pool->large_out = NULL;
    pool->large_out_len = 0;
    jbyteArray out = array(e, buf, len);
    free(buf);
    if (!out) abort();
    return out;
}

JNIEXPORT jlong JNICALL Java_org_hyperledger_besu_evm_FullHost_executeFast(
    JNIEnv *e, jobject obj, jlong gas, jlong packedMeta) {
    uint64_t meta = (uint64_t)packedMeta;
    size_t code_n = (size_t)(meta & BESU_FAST_CODE_MASK);
    size_t in_n = (size_t)((meta >> BESU_FAST_IN_SHIFT) & BESU_FAST_IN_MASK);
    int rev = (int)((meta >> BESU_FAST_REV_SHIFT) & BESU_FAST_REV_MASK);
    int depth = (int)((meta >> BESU_FAST_DEPTH_SHIFT) & BESU_FAST_DEPTH_MASK);
    int readonly = (meta & BESU_FAST_READONLY_BIT) != 0;

    if (__builtin_expect(osaka_only ? (rev != EVMC_OSAKA) : (rev < EVMC_CANCUN || rev > EVMC_OSAKA), 0)) abort();
    if (__builtin_expect(depth < 0 || depth > 1024 || in_n > BESU_INLINE_EXEC_IN || code_n > BESU_INLINE_CODE, 0))
        abort();

    uint8_t *io = tls_arena;
    if (__builtin_expect(!io, 0)) abort();
    uint8_t *wb = io + BESU_IO_MIN_CAP;
    uint8_t *hdr0 = wb + BESU_WB_MIN_CAP;
    uint8_t *code0 = hdr0 + BESU_HDR0_CAP;
    unsigned char *ctx = code0 + BESU_CODE0_CAP;
    size_t ctx_len;

    if (__builtin_expect(depth == 0, 1)) {
        if (__builtin_expect(tls_arena_cap < BESU_ARENA_FIXED + 224 || active_vm != NULL, 0))
            abort();
        ctx_len = 224;
        active_tx_len = 224;
        active_vm = checkout_vm();
    } else {
        if (__builtin_expect(!active_vm || active_tx_len < 224, 0))
            abort();
        ctx_len = active_tx_len;
    }

    H h;
    h.env = e;
    h.host = obj;
    h.error = NULL;
    h.io = io;
    h.wb = wb;
    h.context = ctx;
    h.context_len = ctx_len;
    h.wb_pending = 0;
    h.hint_len = 0;
    h.hint_state = 0;
    struct evmc_vm *vm = active_vm;

    M m;
    m.kind = EVMC_CALL;
    m.flags = readonly ? EVMC_STATIC : 0;
    m.depth = depth;
    m.gas = gas;
    m.input_data = NULL;
    m.input_size = 0;
    memset(&m.create2_salt, 0, sizeof m.create2_salt);
    m.code = NULL;
    m.code_size = 0;

    uint8_t input_stack[BESU_INLINE_INPUT];
    uint8_t *input_heap = NULL;
    int code_from_pool = 0;
    uint8_t *c = NULL;

    if (__builtin_expect(depth == 0, 1)) {
        memcpy(&m.recipient, hdr0, 20);
        memcpy(&m.sender, hdr0 + 20, 20);
        memcpy(&m.code_address, hdr0 + 40, 20);
        memcpy(&m.value, hdr0 + 60, 32);
        if (__builtin_expect(in_n > 0, 0)) {
            m.input_size = in_n;
            uint8_t *dst = in_n <= BESU_INLINE_INPUT ? input_stack : (input_heap = malloc(in_n));
            if (!dst) abort();
            memcpy(dst, io, in_n);
            m.input_data = dst;
        }
        c = code_n > 0 ? code0 : NULL;
    } else {
        memcpy(&m.recipient, io, 20);
        memcpy(&m.sender, io + 20, 20);
        memcpy(&m.code_address, io + 40, 20);
        memcpy(&m.value, io + 60, 32);
        if (in_n > 0) {
            m.input_size = in_n;
            uint8_t *dst = in_n <= BESU_INLINE_INPUT ? input_stack : (input_heap = malloc(in_n));
            if (!dst) abort();
            memcpy(dst, io + 92, in_n);
            m.input_data = dst;
        }
        if (code_n > 0) {
            c = borrow_code_slab(code_n, &code_from_pool);
            memcpy(c, io + 92 + in_n, code_n);
        }
    }

    R r = vm->execute(vm, &host, &h, (enum evmc_revision)rev, &m, c, code_n);

    if (__builtin_expect(depth != 0, 0)) return_code_slab(c, code_from_pool);
    if (__builtin_expect(input_heap != NULL, 0)) free(input_heap);

    if (__builtin_expect(h.error != NULL, 0)) {
        if (r.release) r.release(&r);
        if (depth == 0) release_root_state();
        (*e)->Throw(e, h.error);
        return 0;
    }

    int64_t f_left = r.gas_left;
    int64_t f_refund = r.gas_refund;
    int cs = depth == 0 ? sample_timed_cache_state() : 0;
    int wb_pending = h.wb_pending;
    h.wb_pending = 0;

    memcpy(io, &f_left, 8);
    if (__builtin_expect(f_refund != 0, 0)) memcpy(io + 8, &f_refund, 8);

    uint64_t res = ((uint64_t)(uint8_t)r.status_code)
                 | ((uint64_t)(uint8_t)wb_pending << BESU_RES_WB_SHIFT)
                 | (f_refund != 0 ? BESU_RES_REFUND_BIT : 0ULL)
                 | (cs < 0 ? BESU_RES_CACHE_ERR_BIT : ((uint64_t)(cs & 3) << BESU_RES_CACHE_SHIFT))
                 | ((uint64_t)(uint32_t)r.output_size << BESU_RES_OUTLEN_SHIFT);

    if (r.output_size > 0) {
        if (__builtin_expect(r.output_size <= BESU_INLINE_OUT, 1)) {
            memcpy(io + 16, r.output_data, r.output_size);
        } else {
            if (r.output_size > INT32_MAX) abort();
            CodeSlabPool *pool = thread_slab_pool();
            if (pool->large_out) abort();
            uint8_t *copy = malloc(r.output_size);
            if (!copy) abort();
            memcpy(copy, r.output_data, r.output_size);
            pool->large_out = copy;
            pool->large_out_len = r.output_size;
            res |= BESU_RES_LARGE_OUT_BIT;
        }
    }
    if (r.release) r.release(&r);
    if (depth == 0) release_root_state();
    return (jlong)res;
}

JNIEXPORT jbyteArray JNICALL Java_org_hyperledger_besu_evm_FullHost_executePacked(
    JNIEnv *e, jobject obj, jbyteArray largeCode, jint inlineCodeLen,
    jbyteArray largeInput, jint inlineInputLen,
    jobject arena, jint txLen, jint rev, jint depth,
    jboolean readonly, jlong gas, jlongArray detailedFields) {
    if (__builtin_expect(!__atomic_load_n(&vm_init_done, __ATOMIC_ACQUIRE), 0)) {
        pthread_once(&once, init_vm);
    }
    init_jni_ids(e, obj);
    if (osaka_only ? (rev != EVMC_OSAKA) : (rev < EVMC_CANCUN || rev > EVMC_OSAKA)) abort();
    if (depth < 0 || depth > 1024) abort();

    uint8_t *io;
    uint8_t *wb;
    unsigned char *ctx;
    size_t ctx_len;
    if (depth == 0) {
        if (txLen < 224 || (txLen - 224) % 32) abort();
        size_t required = (size_t)txLen + BESU_ARENA_FIXED;
        if (arena) {
            io = (uint8_t *)(*e)->GetDirectBufferAddress(e, arena);
            jlong capacity = (*e)->GetDirectBufferCapacity(e, arena);
            if (!io || capacity < (jlong)required) abort();
            tls_arena = io;
            tls_arena_cap = (size_t)capacity;
        } else {
            if (!tls_arena || tls_arena_cap < required) abort();
            io = tls_arena;
        }
        wb = io + BESU_IO_MIN_CAP;
        ctx = io + BESU_ARENA_FIXED;
        ctx_len = (size_t)txLen;
        if (active_vm) abort();
        active_tx_len = ctx_len;
        active_vm = checkout_vm();
    } else {
        if (!active_vm || !tls_arena || active_tx_len < 224) abort();
        io = tls_arena;
        wb = io + BESU_IO_MIN_CAP;
        ctx = io + BESU_ARENA_FIXED;
        ctx_len = active_tx_len;
    }

    H h;
    h.env = e;
    h.host = obj;
    h.error = NULL;
    h.io = io;
    h.wb = wb;
    h.context = ctx;
    h.context_len = ctx_len;
    h.wb_pending = 0;
    h.hint_len = 0;
    h.hint_state = 0;
    struct evmc_vm *vm = active_vm;

    M m = {.kind = EVMC_CALL, .flags = readonly ? EVMC_STATIC : 0, .gas = gas, .depth = depth};
    memcpy(&m.recipient, io, 20);
    memcpy(&m.sender, io + 20, 20);
    memcpy(&m.code_address, io + 40, 20);
    memcpy(&m.value, io + 60, 32);

    uint8_t input_stack[BESU_INLINE_INPUT];
    uint8_t *input_heap = NULL;
    size_t inline_in_off = 0;
    if (inlineInputLen >= 0) {
        size_t in_n = (size_t)inlineInputLen;
        if (in_n > BESU_INLINE_EXEC_IN) abort();
        inline_in_off = in_n;
        m.input_size = in_n;
        if (in_n > 0) {
            uint8_t *dst = in_n <= BESU_INLINE_INPUT ? input_stack : (input_heap = malloc(in_n));
            if (!dst) abort();
            memcpy(dst, io + 92, in_n);
            m.input_data = dst;
        }
    } else if (largeInput != NULL) {
        size_t in_n = (size_t)(*e)->GetArrayLength(e, largeInput);
        m.input_size = in_n;
        if (in_n > 0) {
            uint8_t *dst = in_n <= BESU_INLINE_INPUT ? input_stack : (input_heap = malloc(in_n));
            if (!dst) abort();
            (*e)->GetByteArrayRegion(e, largeInput, 0, (jsize)in_n, (jbyte *)dst);
            if ((*e)->ExceptionCheck(e)) abort();
            m.input_data = dst;
        }
    }

    size_t n = 0;
    int code_from_pool = 0;
    uint8_t *c = NULL;
    if (inlineCodeLen >= 0) {
        n = (size_t)inlineCodeLen;
        if (n > BESU_INLINE_CODE) abort();
        if (n > 0) {
            c = borrow_code_slab(n, &code_from_pool);
            memcpy(c, io + 92 + inline_in_off, n);
        }
    } else if (largeCode != NULL) {
        n = (size_t)(*e)->GetArrayLength(e, largeCode);
        if (n > 0) {
            c = borrow_code_slab(n, &code_from_pool);
            (*e)->GetByteArrayRegion(e, largeCode, 0, (jsize)n, (jbyte *)c);
            if ((*e)->ExceptionCheck(e)) abort();
        }
    }

    // Besu's creation processor validates/deposits output once. Run initcode
    // as pre-funded bytecode, bypassing the EVMC plug-in's own deposit step.
    Stats before;
    WB wb_before;
    const bool detailed = !depth && detailedFields != NULL && (*e)->GetArrayLength(e, detailedFields) >= 21;
    if (detailed && !get_stats(vm, &before)) abort();
    if (detailed) read_wb(vm, &wb_before);

    R r = vm->execute(vm, &host, &h, (enum evmc_revision)rev, &m, c, n);

    return_code_slab(c, code_from_pool);
    if (__builtin_expect(input_heap != NULL, 0)) free(input_heap);

    jbyteArray out = NULL;
    if (h.error) {
        if (r.release) r.release(&r);
        if (depth == 0) release_root_state();
        (*e)->Throw(e, h.error);
        return NULL;
    }

    int64_t f0 = r.status_code;
    int64_t f1 = r.gas_left;
    int64_t f2 = r.gas_refund;
    int64_t f3 = (int64_t)(uintptr_t)&h;
    int64_t f4;
    if (depth == 0) {
        if (detailed) {
            int cs = cache_state();
            if (cs >= 0 && cs > tls_cache_state) tls_cache_state = cs;
            f4 = cs;
        } else {
            f4 = sample_timed_cache_state();
        }
    } else {
        f4 = 0;
    }
    int64_t f5 = (int64_t)r.output_size;
    int64_t f6 = (int64_t)h.wb_pending;
    h.wb_pending = 0;

    memcpy(io, &f0, 8);
    memcpy(io + 8, &f1, 8);
    memcpy(io + 16, &f2, 8);
    memcpy(io + 24, &f3, 8);
    memcpy(io + 32, &f4, 8);
    memcpy(io + 40, &f5, 8);
    memcpy(io + 48, &f6, 8);

    if (detailed) {
        jlong f[21] = {f0, f1, f2, f3, f4};
        Stats after;
        if (!get_stats(vm, &after)) abort();
        delta(&after, &before, f + 5);
        WB wb_after;
        read_wb(vm, &wb_after);
        wb_delta(&wb_after, &wb_before, f + 11);
        (*e)->SetLongArrayRegion(e, detailedFields, 0, 21, f);
    }

    if (r.output_size > 0) {
        if (r.output_size <= BESU_INLINE_OUT) {
            memcpy(io + 56, r.output_data, r.output_size);
        } else if (!(out = array(e, r.output_data, r.output_size))) {
            abort();
        }
    }
    if (r.release) r.release(&r);

    if (depth == 0) release_root_state();
    return out;
}
