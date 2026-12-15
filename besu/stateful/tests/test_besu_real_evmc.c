// Real-DSO parity, rollback, coalesced write-back, RAM-only WARM hint, nested call,
// Tier 2 lifecycle, multi-threaded LIFO pool, exception poisoning, and JNI hygiene
// suite for besu/stateful/host.c against real libguillotine_evmc.{so,dylib}.
// Keep test calls embedded in assertions active under optimized C builds.
#ifdef NDEBUG
#undef NDEBUG
#endif
#include <assert.h>
#include <dlfcn.h>
#include <inttypes.h>
#include <pthread.h>
#include <signal.h>
#include <stdarg.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/wait.h>
#include <unistd.h>

#include "mock_jni.h"
#include "evmc_guillotine.h"
#include "tier2.h"
#include "writeback.h"

extern JNIEXPORT jlongArray JNICALL Java_org_hyperledger_besu_evm_FullHost_processStats(JNIEnv *e, jclass cls);
extern JNIEXPORT jboolean JNICALL Java_org_hyperledger_besu_evm_FullHost_hasExecuteInto(JNIEnv *e, jclass cls);
extern JNIEXPORT void JNICALL Java_org_hyperledger_besu_evm_FullHost_bindUpcalls(
    JNIEnv *e, jclass cls, jlong loadWbAddr, jlong dispatchIoAddr);
extern JNIEXPORT jlong JNICALL Java_org_hyperledger_besu_evm_FullHost_executeFast(
    JNIEnv *e, jobject obj, jlong gas, jlong packedMeta);
extern JNIEXPORT jbyteArray JNICALL Java_org_hyperledger_besu_evm_FullHost_takeLargeOutput(
    JNIEnv *e, jobject obj);
extern JNIEXPORT jbyteArray JNICALL Java_org_hyperledger_besu_evm_FullHost_executePacked(
    JNIEnv *e, jobject obj, jbyteArray largeCode, jint inlineCodeLen,
    jbyteArray largeInput, jint inlineInputLen,
    jobject arena, jint txLen, jint rev, jint depth,
    jboolean readonly, jlong gas, jlongArray detailedFields);

typedef enum { OBJ_BYTES = 1, OBJ_LONGS, OBJ_DIRBUF, OBJ_HOST, OBJ_CLASS, OBJ_EXC } ObjKind;

typedef struct {
    ObjKind kind;
    int is_global;
    size_t len;
    void *data;
} MockObj;

#define MAX_SLOTS 128
#define MAX_ACCTS 8
#define MAX_SNAPS 24

typedef struct {
    uint8_t addr[20];
    uint8_t balance[32];
    uint8_t code_hash[32];
    const uint8_t *code;
    size_t code_len;
    int exists;
    int in_ram_cache; // Simulates EVM.peekCachedCode RAM-only hit!
} Acct;

typedef struct {
    uint8_t addr[20];
    uint8_t key[32];
    uint8_t orig[32];
    uint8_t cur[32];
    int warm;
} Slot;

typedef struct {
    Slot slots[MAX_SLOTS];
    size_t n_slots;
    uint8_t transient_val[32];
    int small_logs;
    int large_logs;
    int selfdestructs;
} World;

typedef struct {
    uint8_t arena[32768 + 8192 + 96 + 24576 + 224 + 32 * 128];
    jint tx_len;
    uint8_t *io, *wb, *hdr0, *code0, *tx;
    MockObj arena_obj, host_obj;
    int arena_bound;
    uint8_t recipient[20];
    int64_t block_number;
    int rev;
    int depth;
    Acct accts[MAX_ACCTS];
    size_t n_accts;
    World world;
    World snaps[MAX_SNAPS];
    size_t n_snaps;

    int fail_on_balance;
    int fail_on_lazy_tx;
    int tstore_after_fail;
    int mutate_acct66_on_call;
    int child_use_fast;

    // Telemetry proving zero-redundancy coalescing and WARM hints!
    int wb_loads;
    int standalone_wb_applies;
    int piggyback_child_wb;
    int piggyback_log_wb;
    int piggyback_exec_wb;
    size_t wb_records;
    int codesize_jni_calls;
    int copycode_jni_calls;
    int child_calls;
    int lazy_tx_calls;
} BesuState;

struct mock_jmethodID { int id; };
static struct mock_jmethodID g_mid_dispatch = {1};
static struct mock_jmethodID g_mid_log_large = {2};
static struct mock_jmethodID g_mid_child = {3};
static struct mock_jmethodID g_mid_load_wb = {4};
static int g_load_wb_fail_next = 0;

static pthread_mutex_t g_jni_mu = PTHREAD_MUTEX_INITIALIZER;
static uint64_t g_get_object_class_calls;
static uint64_t g_get_method_id_calls;
static uint64_t g_get_direct_buf_calls, g_get_capacity_calls;
static uint64_t g_new_byte_array_calls;
static uint64_t g_jni_load_wb_calls, g_jni_dispatch_io_calls;
static uint64_t g_upcall_load_wb_calls, g_upcall_dispatch_io_calls;
static int64_t g_live_local_refs;

static _Thread_local jthrowable tls_pending_exc = NULL;
static _Thread_local jthrowable tls_thrown_exc = NULL;
static _Thread_local BesuState *tls_upcall_state = NULL;
static _Thread_local JNIEnv *tls_upcall_env = NULL;

static MockObj *alloc_obj(ObjKind kind, size_t len) {
    MockObj *o = calloc(1, sizeof *o);
    assert(o);
    o->kind = kind;
    o->len = len;
    if (len > 0) {
        o->data = calloc(1, kind == OBJ_LONGS ? len * sizeof(jlong) : len);
        assert(o->data);
    }
    pthread_mutex_lock(&g_jni_mu);
    g_live_local_refs++;
    pthread_mutex_unlock(&g_jni_mu);
    return o;
}

static void free_obj(MockObj *o) {
    if (!o) return;
    free(o->data);
    free(o);
}

static Acct *find_acct(BesuState *s, const uint8_t a[20]) {
    for (size_t i = 0; i < s->n_accts; i++) {
        if (!memcmp(s->accts[i].addr, a, 20)) return &s->accts[i];
    }
    return NULL;
}

static Acct *add_acct(BesuState *s, uint8_t id, const uint8_t *code, size_t len, int ram_cached) {
    assert(s->n_accts < MAX_ACCTS);
    Acct *a = &s->accts[s->n_accts++];
    memset(a, 0, sizeof *a);
    a->addr[19] = id;
    a->exists = 1;
    a->balance[31] = id;
    a->code_hash[31] = (uint8_t)(id ^ 0xA5);
    a->code = code;
    a->code_len = len;
    a->in_ram_cache = ram_cached;
    return a;
}

static Slot *find_slot(BesuState *s, const uint8_t a[20], const uint8_t k[32]) {
    for (size_t i = 0; i < s->world.n_slots; i++) {
        if (!memcmp(s->world.slots[i].addr, a, 20) && !memcmp(s->world.slots[i].key, k, 32))
            return &s->world.slots[i];
    }
    assert(s->world.n_slots < MAX_SLOTS);
    Slot *sl = &s->world.slots[s->world.n_slots++];
    memset(sl, 0, sizeof *sl);
    memcpy(sl->addr, a, 20);
    memcpy(sl->key, k, 32);
    return sl;
}

static uint8_t read_slot_byte(const BesuState *s, uint8_t addr_id, uint8_t key_byte) {
    uint8_t a[20] = {0}, k[32] = {0};
    a[19] = addr_id; k[31] = key_byte;
    for (size_t i = 0; i < s->world.n_slots; i++) {
        if (!memcmp(s->world.slots[i].addr, a, 20) && !memcmp(s->world.slots[i].key, k, 32))
            return s->world.slots[i].cur[31];
    }
    return 0;
}

static jclass jni_GetObjectClass(JNIEnv *e, jobject obj) {
    (void)e; (void)obj;
    pthread_mutex_lock(&g_jni_mu); g_get_object_class_calls++; pthread_mutex_unlock(&g_jni_mu);
    return alloc_obj(OBJ_CLASS, 0);
}
static jmethodID jni_GetMethodID(JNIEnv *e, jclass cls, const char *name, const char *sig) {
    (void)e; (void)cls;
    pthread_mutex_lock(&g_jni_mu); g_get_method_id_calls++; pthread_mutex_unlock(&g_jni_mu);
    if (!strcmp(name, "dispatchIO") && !strcmp(sig, "(IIJ)J")) return &g_mid_dispatch;
    if (!strcmp(name, "loadWb") && !strcmp(sig, "(J)J")) return &g_mid_load_wb;
    if (!strcmp(name, "emitLogLarge") && !strcmp(sig, "([BII)V")) return &g_mid_log_large;
    if (!strcmp(name, "childCall") && !strcmp(sig, "([BIJI)[B")) return &g_mid_child;
    return NULL;
}
static jclass jni_FindClass(JNIEnv *e, const char *name) {
    (void)e; assert(!strcmp(name, "java/lang/IllegalStateException"));
    return alloc_obj(OBJ_CLASS, 0);
}
static jobject jni_NewGlobalRef(JNIEnv *e, jobject o) {
    (void)e; (void)o;
    MockObj *g = calloc(1, sizeof *g);
    g->kind = OBJ_CLASS; g->is_global = 1;
    return g;
}
static void jni_DeleteLocalRef(JNIEnv *e, jobject o) {
    (void)e;
    if (!o) return;
    MockObj *m = o;
    assert(!m->is_global);
    pthread_mutex_lock(&g_jni_mu); g_live_local_refs--; pthread_mutex_unlock(&g_jni_mu);
    free_obj(m);
}
static jboolean jni_ExceptionCheck(JNIEnv *e) { (void)e; return tls_pending_exc != NULL; }
static jthrowable jni_ExceptionOccurred(JNIEnv *e) { (void)e; return tls_pending_exc; }
static void jni_ExceptionClear(JNIEnv *e) { (void)e; tls_pending_exc = NULL; }
static jint jni_Throw(JNIEnv *e, jthrowable ex) { (void)e; tls_thrown_exc = ex; return 0; }
static jint jni_ThrowNew(JNIEnv *e, jclass cls, const char *msg) {
    (void)e; (void)cls;
    MockObj *ex = alloc_obj(OBJ_EXC, strlen(msg) + 1);
    memcpy(ex->data, msg, strlen(msg) + 1);
    tls_pending_exc = ex;
    return 0;
}
static jbyteArray jni_NewByteArray(JNIEnv *e, jsize len) {
    (void)e;
    pthread_mutex_lock(&g_jni_mu); g_new_byte_array_calls++; pthread_mutex_unlock(&g_jni_mu);
    return alloc_obj(OBJ_BYTES, (size_t)len);
}
static void jni_SetByteArrayRegion(JNIEnv *e, jbyteArray arr, jsize st, jsize len, const jbyte *buf) {
    (void)e; MockObj *m = arr;
    assert(m && m->kind == OBJ_BYTES && (size_t)(st + len) <= m->len);
    memcpy((uint8_t *)m->data + st, buf, (size_t)len);
}
static void jni_GetByteArrayRegion(JNIEnv *e, jbyteArray arr, jsize st, jsize len, jbyte *buf) {
    (void)e; MockObj *m = arr;
    assert(m && m->kind == OBJ_BYTES && (size_t)(st + len) <= m->len);
    memcpy(buf, (uint8_t *)m->data + st, (size_t)len);
}
static jbyte *jni_GetByteArrayElements(JNIEnv *e, jbyteArray arr, jboolean *isCopy) {
    (void)e; (void)arr; (void)isCopy;
    abort(); // Regression guard: NEVER call GetByteArrayElements!
}
static void jni_ReleaseByteArrayElements(JNIEnv *e, jbyteArray arr, jbyte *el, jint mode) {
    (void)e; (void)arr; (void)el; (void)mode;
    abort();
}
static jsize jni_GetArrayLength(JNIEnv *e, jobject arr) {
    (void)e; MockObj *m = arr;
    assert(m && (m->kind == OBJ_BYTES || m->kind == OBJ_LONGS));
    return (jsize)m->len;
}
static jlongArray jni_NewLongArray(JNIEnv *e, jsize len) { (void)e; return alloc_obj(OBJ_LONGS, (size_t)len); }
static void jni_SetLongArrayRegion(JNIEnv *e, jlongArray arr, jsize st, jsize len, const jlong *buf) {
    (void)e; MockObj *m = arr;
    assert(m && m->kind == OBJ_LONGS && (size_t)(st + len) <= m->len);
    memcpy((jlong *)m->data + st, buf, (size_t)len * sizeof(jlong));
}
static void *jni_GetDirectBufferAddress(JNIEnv *e, jobject buf) {
    (void)e; MockObj *m = buf;
    pthread_mutex_lock(&g_jni_mu); g_get_direct_buf_calls++; pthread_mutex_unlock(&g_jni_mu);
    assert(m && m->kind == OBJ_DIRBUF);
    return m->data;
}
static jlong jni_GetDirectBufferCapacity(JNIEnv *e, jobject buf) {
    (void)e; MockObj *m = buf;
    assert(m && m->kind == OBJ_DIRBUF);
    pthread_mutex_lock(&g_jni_mu); g_get_capacity_calls++; pthread_mutex_unlock(&g_jni_mu);
    return (jlong)m->len;
}

static int apply_wb_from_buf(JNIEnv *e, BesuState *s, int count) {
    assert(count >= 1 && count <= 64);
    assert(memcmp(s->wb, s->recipient, 20) == 0);
    for (int i = 0; i < count; i++) {
        const uint8_t *rec = s->wb + 20 + (size_t)i * 96;
        Slot *sl = find_slot(s, s->recipient, rec);
        if (memcmp(sl->cur, rec + 32, 32) != 0) {
            jni_ThrowNew(e, NULL, "Stale write-back");
            return 0;
        }
        memcpy(sl->cur, rec + 64, 32);
    }
    s->wb_records += (size_t)count;
    return 1;
}

static jlong handle_load_wb(BesuState *s, jlong small_key) {
    if (g_load_wb_fail_next) {
        g_load_wb_fail_next = 0;
        return -1;
    }
    uint8_t *io = s->io;
    uint8_t key32[32];
    if (small_key >= 0) {
        memset(key32, 0, 32);
        uint64_t v = (uint64_t)small_key;
        for (int i = 31; i >= 24; i--) { key32[i] = (uint8_t)v; v >>= 8; }
    } else {
        memcpy(key32, io, 32);
    }
    Slot *sl = find_slot(s, s->recipient, key32);
    int w = sl->warm;
    sl->warm = 1;
    s->wb_loads++;
    int orig_zero = 1;
    for (int i = 0; i < 32; i++) if (sl->orig[i]) { orig_zero = 0; break; }
    int orig_eq_cur = memcmp(sl->orig, sl->cur, 32) == 0;
    int cur_fits60 = 1;
    for (int i = 0; i < 24; i++) if (sl->cur[i]) { cur_fits60 = 0; break; }
    if (cur_fits60 && (sl->cur[24] & 0xf0u)) cur_fits60 = 0;
    if ((orig_zero || orig_eq_cur) && cur_fits60) {
        uint64_t val = 0;
        for (int i = 24; i < 32; i++) val = (val << 8) | sl->cur[i];
        return (jlong)((1ULL << 62) | (val << 2) | (orig_zero ? 0ULL : 2ULL) | (w ? 1ULL : 0ULL));
    }
    memcpy(io, sl->orig, 32);
    memcpy(io + 32, sl->cur, 32);
    return w ? 2 : 1;
}

static jlong jni_CallLongMethodA(JNIEnv *e, jobject obj, jmethodID mid, const jvalue *args) {
    (void)e;
    assert(mid == &g_mid_load_wb);
    g_jni_load_wb_calls++;
    BesuState *s = ((MockObj *)obj)->data;
    return handle_load_wb(s, args[0].j);
}

static jlong handle_dispatch_io(JNIEnv *e, BesuState *s, jint op, jint arg1, jlong arg2) {
    uint8_t *io = s->io;

    switch (op) {
        case 0: { Acct *a = find_acct(s, io); return (a && a->exists) ? 1 : 0; }
        case 3: {
            if (s->fail_on_balance) { jni_ThrowNew(e, NULL, "injected balance error"); return -1; }
            Acct *a = find_acct(s, io);
            if (a) memcpy(io, a->balance, 32); else memset(io, 0, 32);
            return 0;
        }
        case 4: {
            s->codesize_jni_calls++;
            Acct *a = find_acct(s, io);
            return a ? (jlong)a->code_len : 0;
        }
        case 5: {
            Acct *a = find_acct(s, io);
            if (a && a->exists) memcpy(io, a->code_hash, 32); else memset(io, 0, 32);
            return 0;
        }
        case 6: {
            s->copycode_jni_calls++;
            Acct *a = find_acct(s, io);
            size_t off = (size_t)arg2;
            if (!a || off >= a->code_len || arg1 <= 0) return 0;
            size_t rem = a->code_len - off;
            size_t n = (size_t)arg1 < rem ? (size_t)arg1 : rem;
            memcpy(io, a->code + off, n);
            return (jlong)n;
        }
        case 7: { s->world.selfdestructs++; return 1; }
        case 10: {
            memset(io, 0, 32);
            if (arg2 >= 0 && arg2 < s->block_number && s->block_number - arg2 <= 256)
                io[31] = (uint8_t)(arg2 & 0xff);
            return 0;
        }
        case 11: {
            int wb_n = (int)((uint32_t)arg1 >> 8);
            int topics = arg1 & 0xff;
            if (wb_n > 0) {
                s->piggyback_log_wb++;
                if (!apply_wb_from_buf(e, s, wb_n)) return -1;
            }
            assert(topics <= 4 && arg2 <= 4096);
            s->world.small_logs++;
            return 0;
        }
        case 12: {
            // Mirror FullHost.java RAM-only WARM hint!
            Acct *a = find_acct(s, io);
            int hs = 0;
            uint32_t hlen = 0;
            if (!a || a->code_len == 0) {
                hs = 1; hlen = 0;
            } else if (a->in_ram_cache) {
                hlen = (uint32_t)a->code_len;
                if (hlen == 23) {
                    memcpy(io + 8, a->code, 23);
                    hs = 2;
                } else {
                    hs = 1;
                }
            }
            return (jlong)(1ULL | ((uint64_t)hs << 1) | ((uint64_t)hlen << 32));
        }
        case 14: { memcpy(io, s->world.transient_val, 32); return 0; }
        case 15: {
            if (s->fail_on_balance) s->tstore_after_fail++;
            memcpy(s->world.transient_val, io + 52, 32);
            return 0;
        }
        case 16: {
            assert(memcmp(io, s->recipient, 20) == 0);
            Slot *sl = find_slot(s, s->recipient, io + 20);
            int w = sl->warm; sl->warm = 1;
            memcpy(io, sl->orig, 32);
            memcpy(io + 32, sl->cur, 32);
            s->wb_loads++;
            return w;
        }
        case 17: {
            s->standalone_wb_applies++;
            return apply_wb_from_buf(e, s, arg1);
        }
        case 18: {
            s->lazy_tx_calls++;
            if (s->fail_on_lazy_tx) {
                jni_ThrowNew(e, NULL, "injected lazy tx error");
                return -1;
            }
            // Populate fresh tx fields into s->tx (224B) from BesuState.
            memset(s->tx, 0, 224);
            s->tx[32 + 19] = 0x11; // origin
            int64_t ts = 1700000000, gl = 30000000;
            memcpy(s->tx + 72, &s->block_number, 8);
            memcpy(s->tx + 80, &ts, 8);
            memcpy(s->tx + 88, &gl, 8);
            s->tx[128 + 31] = 1; // chain_id
            return 224;
        }
        default: abort();
    }
}

static jlong jni_CallLongMethod(JNIEnv *e, jobject obj, jmethodID mid, ...) {
    assert(mid == &g_mid_dispatch);
    g_jni_dispatch_io_calls++;
    va_list ap;
    va_start(ap, mid);
    jint op = va_arg(ap, jint);
    jint arg1 = va_arg(ap, jint);
    jlong arg2 = va_arg(ap, jlong);
    va_end(ap);

    BesuState *s = ((MockObj *)obj)->data;
    return handle_dispatch_io(e, s, op, arg1, arg2);
}

static jlong mock_upcall_load_wb(jlong small_key) {
    assert(tls_upcall_state != NULL);
    g_upcall_load_wb_calls++;
    return handle_load_wb(tls_upcall_state, small_key);
}

static jlong mock_upcall_dispatch_io(jint op, jint arg1, jlong arg2) {
    assert(tls_upcall_state != NULL && tls_upcall_env != NULL);
    g_upcall_dispatch_io_calls++;
    jlong res = handle_dispatch_io(tls_upcall_env, tls_upcall_state, op, arg1, arg2);
    if (tls_pending_exc) {
        jni_DeleteLocalRef(tls_upcall_env, tls_pending_exc);
        tls_pending_exc = NULL;
        return INT64_MIN;
    }
    return res;
}

static void jni_CallVoidMethod(JNIEnv *e, jobject obj, jmethodID mid, ...) {
    assert(mid == &g_mid_log_large);
    va_list ap;
    va_start(ap, mid);
    jbyteArray data = va_arg(ap, jbyteArray);
    jint topics = va_arg(ap, jint);
    jint wb_n = va_arg(ap, jint);
    va_end(ap);
    BesuState *s = ((MockObj *)obj)->data;
    if (wb_n > 0) {
        s->piggyback_log_wb++;
        if (!apply_wb_from_buf(e, s, wb_n)) return;
    }
    MockObj *d = data;
    assert(d && d->kind == OBJ_BYTES && d->len > 4096 && topics <= 4);
    s->world.large_logs++;
}

static jobject jni_CallObjectMethod(JNIEnv *e, jobject obj, jmethodID mid, ...) {
    assert(mid == &g_mid_child);
    va_list ap;
    va_start(ap, mid);
    jbyteArray large_in = va_arg(ap, jbyteArray);
    jint inline_len = va_arg(ap, jint);
    jlong gas = va_arg(ap, jlong);
    jint wb_n = va_arg(ap, jint);
    va_end(ap);

    BesuState *s = ((MockObj *)obj)->data;
    uint8_t *io = s->io;
    s->child_calls++;
    if (s->mutate_acct66_on_call) {
        uint8_t a66[20] = {0}; a66[19] = 0x66;
        Acct *ac = find_acct(s, a66);
        if (ac) { ac->code_len = 99; ac->in_ram_cache = 0; }
    }

    if (wb_n > 0) {
        s->piggyback_child_wb++;
        if (!apply_wb_from_buf(e, s, wb_n)) return NULL;
    }

    uint8_t rec[20], snd[20], ctr[20], val[32];
    int32_t kind = 0, flags = 0;
    memcpy(rec, io, 20);
    memcpy(&kind, io + 20, 4);
    memcpy(&flags, io + 24, 4);
    memcpy(snd, io + 28, 20);
    memcpy(ctr, io + 48, 20);
    memcpy(val, io + 68, 32);

    size_t in_len = 0;
    uint8_t *in_copy = NULL;
    if (inline_len >= 0) {
        in_len = (size_t)inline_len;
        if (in_len > 0) { in_copy = malloc(in_len); memcpy(in_copy, io + 132, in_len); }
    } else if (large_in) {
        MockObj *li = large_in;
        in_len = li->len;
        in_copy = malloc(in_len); memcpy(in_copy, li->data, in_len);
    }

    // Snapshot & reenter execute() at depth + 1 (passing NULL for the packed buffer to prove depth>0 reuse!)
    assert(s->n_snaps < MAX_SNAPS);
    s->snaps[s->n_snaps++] = s->world;
    uint8_t prev_rec[20];
    memcpy(prev_rec, s->recipient, 20);
    memcpy(s->recipient, rec, 20);
    s->depth++;

    memcpy(io, rec, 20);
    memcpy(io + 20, snd, 20);
    memcpy(io + 40, ctr, 20);
    memcpy(io + 60, val, 32);

    jbyteArray exec_large_in = NULL;
    MockObj in_arr = { .kind = OBJ_BYTES, .len = in_len, .data = in_copy };
    jint exec_inline_in = 0;
    size_t exec_in_off = 0;
    if (in_len == 0) {
        exec_inline_in = 0;
    } else if (in_len <= 4096) {
        memcpy(io + 92, in_copy, in_len);
        exec_inline_in = (jint)in_len;
        exec_in_off = in_len;
    } else {
        exec_large_in = &in_arr;
        exec_inline_in = -1;
    }

    Acct *target = find_acct(s, ctr);
    size_t tcode_len = target ? target->code_len : 0;
    MockObj code_arr = { .kind = OBJ_BYTES, .len = tcode_len, .data = (void *)(target ? target->code : NULL) };
    jbyteArray exec_large_code = NULL;
    jint exec_inline_code = 0;
    if (tcode_len > 0 && tcode_len <= 24576) {
        memcpy(io + 92 + exec_in_off, target->code, tcode_len);
        exec_inline_code = (jint)tcode_len;
    } else if (tcode_len > 24576) {
        exec_large_code = &code_arr;
        exec_inline_code = -1;
    }
    jbyteArray child_large_out = NULL;
    int64_t st = 0, left = 0, out_len64 = 0, wb_pend = 0;
    size_t child_inline_out_off = 56;
    if (s->child_use_fast && in_len <= 4096 && tcode_len <= 24576) {
        child_inline_out_off = 16;
        uint64_t cmeta = ((uint64_t)tcode_len & 0xffffULL)
                       | (((uint64_t)in_len & 0xffffULL) << 16)
                       | (((uint64_t)s->rev & 0xffULL) << 32)
                       | (((uint64_t)s->depth & 0xfffULL) << 40)
                       | ((flags & 1) ? (1ULL << 52) : 0ULL);
        jlong craw = Java_org_hyperledger_besu_evm_FullHost_executeFast(
            e, obj, gas, (jlong)cmeta);
        s->depth--;
        free(in_copy);
        if (tls_thrown_exc) {
            s->world = s->snaps[--s->n_snaps];
            memcpy(s->recipient, prev_rec, 20);
            tls_pending_exc = tls_thrown_exc;
            tls_thrown_exc = NULL;
            return NULL;
        }
        uint64_t cres = (uint64_t)craw;
        if (craw >= 0) {
            st = 0;
            left = gas - (int64_t)(cres & 0x3ffffffULL);
            out_len64 = (int32_t)((cres >> 26) & 0x7fffULL);
            wb_pend = (int)((cres >> 41) & 0x7fULL);
            if (wb_pend == 127) wb_pend = 1;
        } else {
            st = (int8_t)(cres & 0xffULL);
            wb_pend = (int)((cres >> 8) & 0xffULL);
            out_len64 = (int32_t)((cres >> 24) & 0x7fffffffULL);
            memcpy(&left, io, 8);
            if (cres & (1ULL << 17)) {
                child_large_out = Java_org_hyperledger_besu_evm_FullHost_takeLargeOutput(e, obj);
            }
        }
    } else {
        child_large_out = Java_org_hyperledger_besu_evm_FullHost_executePacked(
            e, obj, exec_large_code, exec_inline_code, exec_large_in, exec_inline_in,
            NULL, -1, s->rev, s->depth, (flags & 1) != 0, gas, NULL);

        s->depth--;
        free(in_copy);

        if (tls_thrown_exc) {
            s->world = s->snaps[--s->n_snaps];
            memcpy(s->recipient, prev_rec, 20);
            tls_pending_exc = tls_thrown_exc;
            tls_thrown_exc = NULL;
            return NULL;
        }

        memcpy(&st, io, 8);
        memcpy(&left, io + 8, 8);
        memcpy(&out_len64, io + 40, 8);
        memcpy(&wb_pend, io + 48, 8);
    }

    if (wb_pend > 0) {
        s->piggyback_exec_wb++;
        assert(apply_wb_from_buf(e, s, (int)wb_pend));
    }
    if (st == 0) s->n_snaps--;
    else s->world = s->snaps[--s->n_snaps];
    memcpy(s->recipient, prev_rec, 20);

    int32_t st32 = (int32_t)st;
    int32_t out_len = (int32_t)out_len64;
    uint8_t inline_tmp[16384];
    jbyteArray ret_large_out = child_large_out;
    if (out_len > 0 && !child_large_out) {
        assert(out_len <= 16384);
        memcpy(inline_tmp, io + child_inline_out_off, (size_t)out_len);
        if (out_len > 512) {
            ret_large_out = jni_NewByteArray(e, out_len);
            jni_SetByteArrayRegion(e, ret_large_out, 0, out_len, (const jbyte *)inline_tmp);
        }
    }

    memcpy(io, &st32, 4);
    memcpy(io + 4, &left, 8);
    memcpy(io + 12, rec, 20);
    memcpy(io + 32, &out_len, 4);
    if (out_len > 0 && !ret_large_out) {
        memcpy(io + 36, inline_tmp, (size_t)out_len);
        return NULL;
    }
    return ret_large_out;
}

static const struct JNINativeInterface_ g_jni = {
    .GetObjectClass = jni_GetObjectClass, .GetMethodID = jni_GetMethodID,
    .FindClass = jni_FindClass, .NewGlobalRef = jni_NewGlobalRef,
    .DeleteLocalRef = jni_DeleteLocalRef, .ExceptionCheck = jni_ExceptionCheck,
    .ExceptionOccurred = jni_ExceptionOccurred, .ExceptionClear = jni_ExceptionClear,
    .Throw = jni_Throw, .ThrowNew = jni_ThrowNew,
    .NewByteArray = jni_NewByteArray, .SetByteArrayRegion = jni_SetByteArrayRegion,
    .GetByteArrayRegion = jni_GetByteArrayRegion,
    .GetByteArrayElements = jni_GetByteArrayElements, .ReleaseByteArrayElements = jni_ReleaseByteArrayElements,
    .GetArrayLength = jni_GetArrayLength, .NewLongArray = jni_NewLongArray,
    .SetLongArrayRegion = jni_SetLongArrayRegion,
    .GetDirectBufferAddress = jni_GetDirectBufferAddress, .GetDirectBufferCapacity = jni_GetDirectBufferCapacity,
    .CallLongMethod = jni_CallLongMethod, .CallLongMethodA = jni_CallLongMethodA, .CallVoidMethod = jni_CallVoidMethod,
    .CallObjectMethod = jni_CallObjectMethod,
};

static void init_besu(BesuState *s, int64_t block_num, int rev) {
    memset(s, 0, sizeof *s);
    s->block_number = block_num;
    s->rev = rev;
    s->recipient[19] = 0x55;
    s->io = s->arena;
    s->wb = s->arena + 32768;
    s->hdr0 = s->arena + 40960;
    s->code0 = s->arena + 41056;
    s->tx = s->arena + 65632;
    s->tx_len = 256;
    s->arena_obj = (MockObj){ .kind = OBJ_DIRBUF, .len = sizeof s->arena, .data = s->arena };
    s->host_obj = (MockObj){ .kind = OBJ_HOST, .data = s };
    int64_t ts = 1700000000, gl = 30000000;
    memcpy(s->tx + 72, &block_num, 8);
    memcpy(s->tx + 80, &ts, 8);
    memcpy(s->tx + 88, &gl, 8);
    s->tx[128 + 31] = 1; // chain_id
    s->tx[224 + 31] = (uint8_t)(block_num & 0xff); // blob hash 0
}

typedef struct {
    int64_t status, gas_left, refund, out_len;
    uint8_t out_data[20000];
} TopRes;

static TopRes run_top_fast_flags(JNIEnv *e, BesuState *s, const uint8_t *code, size_t code_len,
                                 const uint8_t *in, size_t in_len, int64_t gas, uint64_t extra_flags) {
    TopRes tr = {0};
    assert(s->arena_bound && s->tx_len == 224 && code_len <= 24576 && in_len <= 4096);
    memset(s->hdr0, 0, 92);
    memcpy(s->hdr0, s->recipient, 20);
    s->hdr0[20 + 19] = 0x11;
    memcpy(s->hdr0 + 40, s->recipient, 20);
    if (in_len > 0) memcpy(s->io, in, in_len);
    if (code_len > 0) memcpy(s->code0, code, code_len);

    uint64_t meta = ((uint64_t)code_len & 0xffffULL)
                  | (((uint64_t)in_len & 0xffffULL) << 16)
                  | (((uint64_t)s->rev & 0xffULL) << 32)
                  | (1ULL << 53)
                  | extra_flags;
    s->snaps[s->n_snaps++] = s->world;
    jlong raw_res = Java_org_hyperledger_besu_evm_FullHost_executeFast(
        e, &s->host_obj, gas, (jlong)meta);
    uint64_t res = (uint64_t)raw_res;
    if (tls_thrown_exc || (raw_res < 0 && (res & (1ULL << 21)))) {
        s->world = s->snaps[--s->n_snaps];
        tr.status = (raw_res < 0 && (res & (1ULL << 21))) ? -98 : -99;
        return tr;
    }
    int wb_pend = 0;
    jbyteArray out = NULL;
    if (raw_res >= 0) {
        tr.status = 0;
        tr.gas_left = gas - (int64_t)(res & 0x3ffffffULL);
        tr.out_len = (int32_t)((res >> 26) & 0x7fffULL);
        wb_pend = (int)((res >> 41) & 0x7fULL);
        if (wb_pend == 127) {
            int64_t nv = 0;
            memcpy(&nv, s->io, 8);
            uint64_t wb_lo = 0;
            for (int i = 0; i < 8; i++) wb_lo = (wb_lo << 8) | s->wb[108 + i];
            assert((uint64_t)nv == wb_lo);
            wb_pend = 1;
        }
    } else {
        tr.status = (int8_t)(res & 0xffULL);
        wb_pend = (int)((res >> 8) & 0xffULL);
        tr.out_len = (int32_t)((res >> 24) & 0x7fffffffULL);
        memcpy(&tr.gas_left, s->io, 8);
        if (res & (1ULL << 16)) memcpy(&tr.refund, s->io + 8, 8);
        out = (res & (1ULL << 17))
            ? Java_org_hyperledger_besu_evm_FullHost_takeLargeOutput(e, &s->host_obj)
            : NULL;
    }
    if (wb_pend > 0) {
        s->piggyback_exec_wb++;
        assert(apply_wb_from_buf(e, s, wb_pend));
    }
    if (tr.status == 0) s->n_snaps--;
    else s->world = s->snaps[--s->n_snaps];

    if (tr.out_len > 0) {
        assert((size_t)tr.out_len <= sizeof tr.out_data);
        if (out) {
            MockObj *mo = out;
            assert((int64_t)mo->len == tr.out_len);
            memcpy(tr.out_data, mo->data, mo->len);
            jni_DeleteLocalRef(e, out);
        } else {
            assert(tr.out_len <= 16384);
            memcpy(tr.out_data, s->io + 16, (size_t)tr.out_len);
        }
    } else {
        assert(out == NULL);
    }
    return tr;
}

static TopRes run_top_fast(JNIEnv *e, BesuState *s, const uint8_t *code, size_t code_len,
                           const uint8_t *in, size_t in_len, int64_t gas) {
    return run_top_fast_flags(e, s, code, code_len, in, in_len, gas, 0ULL);
}

static TopRes run_top(JNIEnv *e, BesuState *s, const uint8_t *code, size_t code_len,
                      const uint8_t *in, size_t in_len, int64_t gas, jlongArray detailed) {
    TopRes tr = {0};
    memset(s->io, 0, 92);
    memcpy(s->io, s->recipient, 20);
    s->io[20 + 19] = 0x11;
    memcpy(s->io + 40, s->recipient, 20);

    jbyteArray large_in = NULL;
    MockObj in_arr = { .kind = OBJ_BYTES, .len = in_len, .data = (void *)in };
    jint inline_in = 0;
    size_t in_off = 0;
    if (in_len == 0) {
        inline_in = 0;
    } else if (in_len <= 4096) {
        memcpy(s->io + 92, in, in_len);
        inline_in = (jint)in_len;
        in_off = in_len;
    } else {
        large_in = &in_arr;
        inline_in = -1;
    }
    MockObj code_arr = { .kind = OBJ_BYTES, .len = code_len, .data = (void *)code };
    jbyteArray large_code = NULL;
    jint inline_code = 0;
    if (code_len > 0 && code_len <= 24576) {
        memcpy(s->io + 92 + in_off, code, code_len);
        inline_code = (jint)code_len;
    } else if (code_len > 24576) {
        large_code = &code_arr;
        inline_code = -1;
    }

    s->snaps[s->n_snaps++] = s->world;
    jbyteArray out = Java_org_hyperledger_besu_evm_FullHost_executePacked(
        e, &s->host_obj, large_code, inline_code, large_in, inline_in,
        &s->arena_obj, s->tx_len, s->rev, 0, 0, gas, detailed);
    if (tls_thrown_exc) {
        s->world = s->snaps[--s->n_snaps];
        tr.status = -99;
        return tr;
    }
    s->arena_bound = 1;
    int64_t wb_pend = 0;
    memcpy(&tr.status, s->io, 8);
    memcpy(&tr.gas_left, s->io + 8, 8);
    memcpy(&tr.refund, s->io + 16, 8);
    memcpy(&tr.out_len, s->io + 40, 8);
    memcpy(&wb_pend, s->io + 48, 8);
    if (wb_pend > 0) {
        s->piggyback_exec_wb++;
        assert(apply_wb_from_buf(e, s, (int)wb_pend));
    }
    if (tr.status == 0) s->n_snaps--;
    else s->world = s->snaps[--s->n_snaps];

    if (tr.out_len > 0) {
        assert((size_t)tr.out_len <= sizeof tr.out_data);
        if (out) {
            MockObj *mo = out;
            assert((int64_t)mo->len == tr.out_len);
            memcpy(tr.out_data, mo->data, mo->len);
            jni_DeleteLocalRef(e, out);
        } else {
            assert(tr.out_len <= 16384);
            memcpy(tr.out_data, s->io + 56, (size_t)tr.out_len);
        }
    } else {
        assert(out == NULL);
    }
    return tr;
}

typedef struct { uint8_t buf[2048]; size_t len; } Code;
static void e1(Code *c, uint8_t op) { c->buf[c->len++] = op; }
static void ep1(Code *c, uint8_t v) { e1(c, 0x60); e1(c, v); }
static void ep2(Code *c, uint16_t v) { e1(c, 0x61); e1(c, (uint8_t)(v >> 8)); e1(c, (uint8_t)(v & 0xff)); }

static Code make_tier2_code(void) {
    Code c = {0};
    ep1(&c, 0); ep2(&c, 30000);
    size_t lp = c.len; e1(&c, 0x5b);
    e1(&c, 0x90); ep1(&c, 1); e1(&c, 0x01); e1(&c, 0x90);
    ep1(&c, 1); e1(&c, 0x90); e1(&c, 0x03);
    e1(&c, 0x80); ep2(&c, (uint16_t)lp); e1(&c, 0x57);
    e1(&c, 0x50);
    for (int i = 0; i < 180; i++) { ep1(&c, 1); e1(&c, 0x01); }
    e1(&c, 0x43); e1(&c, 0x01);
    ep1(&c, 0); e1(&c, 0x52); ep1(&c, 32); ep1(&c, 0); e1(&c, 0xf3);
    return c;
}

typedef struct { const Code *code; int id; } SeqArg;
static void *seq_thread(void *arg) {
    SeqArg *a = arg;
    JNIEnv env = &g_jni;
    BesuState *s = calloc(1, sizeof *s);
    init_besu(s, 900 + a->id, EVMC_OSAKA);
    add_acct(s, 0x55, a->code->buf, a->code->len, 1);
    TopRes r = run_top(&env, s, a->code->buf, a->code->len, NULL, 0, 2000000, NULL);
    assert(r.status == 0 && r.out_len == 32);
    uint64_t got = ((uint64_t)r.out_data[30] << 8) | r.out_data[31];
    assert(got == 30180 + (uint64_t)(900 + a->id));
    free(s);
    return NULL;
}

typedef struct { pthread_mutex_t mu; pthread_cond_t cv; int count, target; } Bar;
static void bar_init(Bar *b, int t) { pthread_mutex_init(&b->mu, NULL); pthread_cond_init(&b->cv, NULL); b->count = 0; b->target = t; }
static void bar_wait(Bar *b) {
    pthread_mutex_lock(&b->mu);
    if (++b->count == b->target) pthread_cond_broadcast(&b->cv);
    else while (b->count < b->target) pthread_cond_wait(&b->cv, &b->mu);
    pthread_mutex_unlock(&b->mu);
}
typedef struct { const Code *code; Bar *bar; int id; } ConcArg;
static void *conc_thread(void *opaque) {
    ConcArg *ca = opaque;
    JNIEnv env = &g_jni;
    BesuState *s = calloc(1, sizeof *s);
    for (int phase = 0; phase < 2; phase++) {
        if (phase == 1) bar_wait(ca->bar);
        int iters = (phase == 0) ? 1 : 6;
        for (int k = 0; k < iters; k++) {
            init_besu(s, 2000 + ca->id * 10 + k, EVMC_OSAKA);
            add_acct(s, 0x55, ca->code->buf, ca->code->len, 1);
            TopRes r = run_top(&env, s, ca->code->buf, ca->code->len, NULL, 0, 2000000, NULL);
            assert(r.status == 0 && r.out_len == 32);
            uint64_t got = ((uint64_t)r.out_data[30] << 8) | r.out_data[31];
            assert(got == 30180 + (uint64_t)(2000 + ca->id * 10 + k));
        }
    }
    free(s);
    return NULL;
}

static void expect_abort_cfg(const char *dso, const char *osaka_only, const char *no_kc, int rev) {
    pid_t pid = fork();
    assert(pid >= 0);
    if (pid == 0) {
        setenv("GUILLOTINE_EVMC_LIB", dso, 1);
        if (osaka_only) setenv("GUILLOTINE_OSAKA_ONLY", osaka_only, 1); else unsetenv("GUILLOTINE_OSAKA_ONLY");
        if (no_kc) setenv("GUILLOTINE_NO_KECCAK_CACHE", no_kc, 1); else unsetenv("GUILLOTINE_NO_KECCAK_CACHE");
        JNIEnv env = &g_jni;
        BesuState *s = calloc(1, sizeof *s);
        init_besu(s, 1, rev);
        uint8_t stop[1] = { 0x00 };
        (void)run_top(&env, s, stop, 1, NULL, 0, 100000, NULL);
        _exit(0);
    }
    int st = 0;
    assert(waitpid(pid, &st, 0) == pid);
    assert(WIFSIGNALED(st) && WTERMSIG(st) == SIGABRT);
}

int main(int argc, char **argv) {
    assert(argc == 2);
    const char *dso = argv[1];

    // Fail-closed startup / revision guards in isolated forked children
    expect_abort_cfg(dso, "1", NULL, EVMC_PRAGUE);
    expect_abort_cfg(dso, NULL, NULL, EVMC_SHANGHAI);
    expect_abort_cfg(dso, NULL, "1", EVMC_OSAKA);

    setenv("GUILLOTINE_EVMC_LIB", dso, 1);
    unsetenv("GUILLOTINE_OSAKA_ONLY");
    unsetenv("GUILLOTINE_NO_KECCAK_CACHE");

    JNIEnv env = &g_jni;
    BesuState *s = calloc(1, sizeof *s);

    // Read the final BLOBHASH from a context larger than the initial 4096 bytes.
    {
        uint8_t code[] = {0x60, 127, 0x49, 0x5f, 0x52, 0x60, 32, 0x5f, 0xf3};
        init_besu(s, 99, EVMC_OSAKA);
        s->tx_len = 224 + 32 * 128;
        s->tx[s->tx_len - 1] = 0xa5;
        add_acct(s, 0x55, code, sizeof code, 1);
        TopRes r = run_top(&env, s, code, sizeof code, NULL, 0, 100000, NULL);
        assert(r.status == 0 && r.out_len == 32 && r.out_data[31] == 0xa5);
    }

    // 1. Coalesced write-back on LOG3 (ERC-20 transfer pattern) + execute return:
    //    SSTORE(0, 0x11), SSTORE(1, 0x22), LOG3(32B), SSTORE(2, 0x33), RETURN(32B)
    //    -> ZERO standalone op 17 calls! First batch piggybacked onto LOG3, second onto execute return!
    //    -> ZERO NewByteArray calls (inline 32B log + inline 32B return)!
    {
        Code c = {0};
        ep1(&c, 0x11); ep1(&c, 0); e1(&c, 0x55);
        ep1(&c, 0x22); ep1(&c, 1); e1(&c, 0x55);
        ep1(&c, 3); ep1(&c, 2); ep1(&c, 1); ep1(&c, 32); ep1(&c, 0); e1(&c, 0xa3); // LOG3
        ep1(&c, 0x33); ep1(&c, 2); e1(&c, 0x55);
        ep1(&c, 0x7F); ep1(&c, 0); e1(&c, 0x52);
        ep1(&c, 32); ep1(&c, 0); e1(&c, 0xf3); // RETURN(0, 32)

        uint64_t nba0 = g_new_byte_array_calls;
        init_besu(s, 100, EVMC_OSAKA);
        add_acct(s, 0x55, c.buf, c.len, 1);
        TopRes r = run_top(&env, s, c.buf, c.len, NULL, 0, 500000, NULL);
        assert(r.status == 0 && r.out_len == 32 && r.out_data[31] == 0x7F);
        assert(s->wb_loads == 3 && s->wb_records == 3);
        assert(s->standalone_wb_applies == 0);
        assert(s->piggyback_log_wb == 1 && s->piggyback_exec_wb == 1);
        assert(s->world.small_logs == 1);
        assert(read_slot_byte(s, 0x55, 0) == 0x11);
        assert(read_slot_byte(s, 0x55, 1) == 0x22);
        assert(read_slot_byte(s, 0x55, 2) == 0x33);
        assert(g_new_byte_array_calls == nba0); // LITERALLY ZERO NewByteArray!
    }

    // 2. 70-slot loop: forces 1 standalone flush (slot 1..64 when 2nd batch arrives) + 1 piggybacked return (slot 65..70)!
    {
        Code c = {0};
        ep1(&c, 0);
        size_t jd = c.len; e1(&c, 0x5b);
        e1(&c, 0x80); ep1(&c, 70); e1(&c, 0x11); e1(&c, 0x15);
        size_t px = c.len + 1; ep2(&c, 0); e1(&c, 0x57);
        e1(&c, 0x80); ep1(&c, 1); e1(&c, 0x01); e1(&c, 0x81); e1(&c, 0x55);
        ep1(&c, 1); e1(&c, 0x01); ep2(&c, (uint16_t)jd); e1(&c, 0x56);
        size_t ex = c.len; e1(&c, 0x5b); e1(&c, 0x50); e1(&c, 0x00);
        c.buf[px] = (uint8_t)(ex >> 8); c.buf[px + 1] = (uint8_t)(ex & 0xff);

        init_besu(s, 101, EVMC_OSAKA);
        add_acct(s, 0x55, c.buf, c.len, 1);
        TopRes r = run_top(&env, s, c.buf, c.len, NULL, 0, 5000000, NULL);
        assert(r.status == 0 && s->wb_loads == 70 && s->wb_records == 70);
        assert(s->standalone_wb_applies == 1 && s->piggyback_exec_wb == 1);
        for (uint8_t i = 0; i < 70; i++) assert(read_slot_byte(s, 0x55, i) == (uint8_t)(i + 1));
    }

    // 3. RAM-only WARM hint collapse (EXTCODESIZE + EIP-7702 23B delegator + child CALL barrier piggyback + revert rollback)
    {
        // Account 0x66: RAM-cached 23-byte EIP-7702 delegator pointing to 0x77!
        uint8_t deleg23[23] = { 0xef, 0x01, 0x00 };
        deleg23[22] = 0x77;
        // Account 0x77: reads slot[0] (must see parent's 0xAA via piggybacked child wb!), writes slot[0]=0xBB, returns 32B!
        Code target = {0};
        ep1(&target, 0); e1(&target, 0x54); ep1(&target, 0); e1(&target, 0x52); // MSTORE(0, SLOAD(0))
        ep1(&target, 0xBB); ep1(&target, 0); e1(&target, 0x55);
        ep1(&target, 32); ep1(&target, 0); e1(&target, 0xf3);

        // Account 0x88: reverting child writing slot[0]=0xDD then REVERT(32B)
        Code rev_child = {0};
        ep1(&rev_child, 0xDD); ep1(&rev_child, 0); e1(&rev_child, 0x55);
        ep1(&rev_child, 32); ep1(&rev_child, 0); e1(&rev_child, 0xfd);

        // Parent 0x55: SSTORE(0, 0xAA), EXTCODESIZE(0x66) [RAM hint -> 0 codesize JNI!],
        // DELEGATECALL(0x66 -> resolves 0xef0100->0x77 via 23B RAM hint -> 0 copycode JNI! and piggybacks SSTORE(0,0xAA)!),
        // CALL(0x88 -> reverts), RETURN(64B: child_saw || final_slot0).
        Code parent = {0};
        ep1(&parent, 0xAA); ep1(&parent, 0); e1(&parent, 0x55); // SSTORE(0, 0xAA)
        ep1(&parent, 0x66); e1(&parent, 0x3b); e1(&parent, 0x50); // EXTCODESIZE(0x66) -> warm + RAM hint!
        // DELEGATECALL(gas=0xC000, addr=0x66, in=0..0, out=0..32)
        ep1(&parent, 32); ep1(&parent, 0); ep1(&parent, 0); ep1(&parent, 0);
        ep1(&parent, 0x66); ep2(&parent, 0xC000); e1(&parent, 0xf4); e1(&parent, 0x50);
        // CALL(gas=0xC000, addr=0x88, val=0, in=0..0, out=0..0) -> reverts
        ep1(&parent, 0); ep1(&parent, 0); ep1(&parent, 0); ep1(&parent, 0);
        ep1(&parent, 0); ep1(&parent, 0x88); ep2(&parent, 0xC000); e1(&parent, 0xf1); e1(&parent, 0x50);
        ep1(&parent, 0); e1(&parent, 0x54); ep1(&parent, 32); e1(&parent, 0x52); // MSTORE(32, SLOAD(0))
        ep1(&parent, 64); ep1(&parent, 0); e1(&parent, 0xf3);

        uint64_t nba0 = g_new_byte_array_calls;
        uint64_t dbuf0 = g_get_direct_buf_calls, cap0 = g_get_capacity_calls;
        init_besu(s, 200, EVMC_OSAKA);
        add_acct(s, 0x55, parent.buf, parent.len, 1);
        add_acct(s, 0x66, deleg23, 23, 1);
        add_acct(s, 0x77, target.buf, target.len, 1);
        add_acct(s, 0x88, rev_child.buf, rev_child.len, 1);
        TopRes r = run_top(&env, s, parent.buf, parent.len, NULL, 0, 2000000, NULL);
        assert(r.status == 0 && r.out_len == 64);
        assert(r.out_data[31] == 0xAA); // target saw parent's piggybacked 0xAA!
        assert(r.out_data[63] == 0xBB); // slot0 survived rev_child's revert!
        assert(read_slot_byte(s, 0x55, 0) == 0xBB);
        assert(s->codesize_jni_calls == 0); // 100% satisfied by RAM-only WARM hint!
        assert(s->copycode_jni_calls == 0); // 23B EIP-7702 delegator satisfied by RAM-only WARM hint!
        assert(s->piggyback_child_wb >= 1);
        assert(g_new_byte_array_calls == nba0); // ZERO NewByteArray across parent + 2 children!
        // GetDirectBufferAddress called once at depth 0, NEVER at depth 1!
        assert(g_get_direct_buf_calls - dbuf0 == 1);
        assert(g_get_capacity_calls - cap0 == 1);
    }

    // 3b. Verify RAM-only WARM hint is invalidated after child() so post-call EXTCODESIZE queries host!
    {
        Code empty_child = {0};
        e1(&empty_child, 0x00); // STOP
        Code p = {0};
        // EXTCODESIZE(0x66) [populates WARM hint] -> CALL(0x77) [MUST invalidate hint!] -> EXTCODESIZE(0x66) [MUST call op 4!]
        ep1(&p, 0x66); e1(&p, 0x3b); e1(&p, 0x50);
        ep1(&p, 0); ep1(&p, 0); ep1(&p, 0); ep1(&p, 0);
        ep1(&p, 0); ep1(&p, 0x77); ep2(&p, 0xC000); e1(&p, 0xf1); e1(&p, 0x50);
        ep1(&p, 0x66); e1(&p, 0x3b); ep1(&p, 0); e1(&p, 0x52);
        ep1(&p, 32); ep1(&p, 0); e1(&p, 0xf3);

        uint8_t dummy_code[99] = { 0x00 };
        init_besu(s, 201, EVMC_OSAKA);
        s->mutate_acct66_on_call = 1;
        add_acct(s, 0x55, p.buf, p.len, 1);
        add_acct(s, 0x66, dummy_code, 42, 1);
        add_acct(s, 0x77, empty_child.buf, empty_child.len, 1);
        TopRes r = run_top(&env, s, p.buf, p.len, NULL, 0, 2000000, NULL);
        assert(r.status == 0 && r.out_len == 32 && r.out_data[31] == 99);
        // First EXTCODESIZE(0x66) used WARM hint (0 JNI op4); CALL(0x77) cleared hint and mutated
        // 0x66's code_len to 99 with in_ram_cache=0 so second EXTCODESIZE(0x66) called op 4 -> 99!
        assert(s->codesize_jni_calls == 1);
    }

    // 4. Multi-chunk 40 KiB EXTCODECOPY + large LOG (>4096B) + large input (4097B) + large output (18000B)
    {
        static uint8_t big40k[40000];
        for (size_t i = 0; i < sizeof big40k; i++) big40k[i] = (uint8_t)((i * 3 + 5) & 0xff);
        static uint8_t big_in[4097];
        big_in[4096] = 0xEE;

        // EXTCODECOPY(0x66, off=0, size=40000) -> mem[0..40000]; LOG1(mem[0..5000], topic=1);
        // Copy CALLDATALOAD(4096) byte into mem[0], RETURN(mem[0..18000])
        Code c = {0};
        ep2(&c, 40000); ep1(&c, 0); ep1(&c, 0); ep1(&c, 0x66); e1(&c, 0x3c); // EXTCODECOPY
        ep1(&c, 1); ep2(&c, 5000); ep1(&c, 0); e1(&c, 0xa1); // LOG1 5000B -> emitLogLarge!
        ep2(&c, 4096); e1(&c, 0x35); ep1(&c, 248); e1(&c, 0x1c); // byte 4096 = 0xEE
        ep1(&c, 0); e1(&c, 0x53); // MSTORE8(0, 0xEE)
        ep2(&c, 18000); ep1(&c, 0); e1(&c, 0xf3); // RETURN(0, 18000) -> large output (>16384B)!

        init_besu(s, 300, EVMC_OSAKA);
        add_acct(s, 0x55, c.buf, c.len, 0);
        add_acct(s, 0x66, big40k, sizeof big40k, 0); // NOT ram cached -> exercises multi-chunk copycode!
        TopRes r = run_top(&env, s, c.buf, c.len, big_in, sizeof big_in, 5000000, NULL);
        assert(r.status == 0 && r.out_len == 18000);
        assert(r.out_data[0] == 0xEE && r.out_data[17999] == big40k[17999]);
        assert(s->copycode_jni_calls == 2); // 32768 + 7232
        assert(s->world.large_logs == 1);
    }

    // 4b. executeFast zero-GetDirectBufferAddress reuse, inline 24 KiB code, >24 KiB largeCode, and >16 KiB takeLargeOutput
    {
        // First bind arena on this thread with tx_len=224, then run executeFast with 0 GetDirectBufferAddress calls!
        uint8_t ret42[] = {0x60, 0x2a, 0x5f, 0x52, 0x60, 0x20, 0x5f, 0xf3};
        init_besu(s, 301, EVMC_OSAKA);
        s->tx_len = 224;
        add_acct(s, 0x55, ret42, sizeof ret42, 1);
        TopRes r0 = run_top(&env, s, ret42, sizeof ret42, NULL, 0, 100000, NULL);
        assert(r0.status == 0 && r0.out_len == 32 && r0.out_data[31] == 0x2a);

        uint64_t dbuf0 = g_get_direct_buf_calls, cap0 = g_get_capacity_calls, nba0 = g_new_byte_array_calls;
        TopRes rf = run_top_fast(&env, s, ret42, sizeof ret42, NULL, 0, 100000);
        assert(rf.status == 0 && rf.out_len == 32 && rf.out_data[31] == 0x2a);
        assert(g_get_direct_buf_calls == dbuf0 && g_get_capacity_calls == cap0 && g_new_byte_array_calls == nba0);

        // executeFast with >16384B output exercises takeLargeOutput()!
        uint8_t bigret[] = {0x60, 0x7b, 0x5f, 0x53, 0x61, 0x46, 0x50, 0x5f, 0xf3}; // MSTORE8(0,0x7b); RETURN(0,18000)
        TopRes rl = run_top_fast(&env, s, bigret, sizeof bigret, NULL, 0, 500000);
        assert(rl.status == 0 && rl.out_len == 18000 && rl.out_data[0] == 0x7b && rl.out_data[17999] == 0);

        // >24576B initcode fallback via executePacked largeCode path (JUMPDESTs + RETURN(42))
        static uint8_t big_code[26000];
        memset(big_code, 0x5b, sizeof big_code); // JUMPDEST
        memcpy(big_code + sizeof big_code - sizeof ret42, ret42, sizeof ret42);
        TopRes rbc = run_top(&env, s, big_code, sizeof big_code, NULL, 0, 5000000, NULL);
        assert(rbc.status == 0 && rbc.out_len == 32 && rbc.out_data[31] == 0x2a);
    }

    // 4c. Dedicated 0-arg loadWb() path: increment + exception poisoning via java_error!
    {
        uint8_t inc[] = {0x5f, 0x54, 0x60, 0x01, 0x01, 0x80, 0x5f, 0x55, 0x5f, 0x52, 0x60, 0x20, 0x5f, 0xf3};
        init_besu(s, 302, EVMC_OSAKA);
        s->tx_len = 224;
        add_acct(s, 0x55, inc, sizeof inc, 1);
        TopRes rb = run_top(&env, s, inc, sizeof inc, NULL, 0, 1000000, NULL);
        assert(rb.status == 0 && rb.out_len == 32 && rb.out_data[31] == 1);

        TopRes r1 = run_top_fast(&env, s, inc, sizeof inc, NULL, 0, 1000000);
        assert(r1.status == 0 && r1.out_len == 32 && r1.out_data[31] == 2);
        assert(read_slot_byte(s, 0x55, 0) == 2);

        // Exception poisoning via loadWb() returning -1 (in forked child so main process wb_stats.failures stays 0):
        {
            pid_t pid = fork();
            assert(pid >= 0);
            if (pid == 0) {
                Code poison = {0};
                ep1(&poison, 0); e1(&poison, 0x54); e1(&poison, 0x50); // SLOAD(0) -> fails in loadWb()!
                ep1(&poison, 0xAB); ep1(&poison, 0); e1(&poison, 0x5d); // TSTORE(0, 0xAB) MUST NOT run!
                e1(&poison, 0x00);
                s->fail_on_balance = 1;
                g_load_wb_fail_next = 1;
                TopRes rp = run_top_fast(&env, s, poison.buf, poison.len, NULL, 0, 500000);
                assert(rp.status == -98);
                assert(s->tstore_after_fail == 0);
                _exit(0);
            }
            int st = 0;
            assert(waitpid(pid, &st, 0) == pid);
            assert(WIFEXITED(st) && WEXITSTATUS(st) == 0);
        }
    }

    // 4d. execute_into_v1 & lazy tx coverage: symbol detection, exact 16384B boundary & 16385B overflow,
    //     no live input overlap (64B stack & 513B heap input), 70-slot writeback + 1024B output survival,
    //     inline & large REVERT, nested executeFast calls, error/exception cleanup, and lazy op=18 counts.
    {
        void *probe = dlopen(dso, RTLD_NOW | RTLD_LOCAL);
        assert(probe != NULL);
        int dso_has_into = dlsym(probe, "guillotine_evmc_execute_into_v1") != NULL;
        dlclose(probe);
        assert(Java_org_hyperledger_besu_evm_FullHost_hasExecuteInto(&env, NULL) == (jboolean)dso_has_into);

        // Bind arena with tx_len=224.
        uint8_t ret42[] = {0x60, 0x2a, 0x5f, 0x52, 0x60, 0x20, 0x5f, 0xf3};
        init_besu(s, 310, EVMC_OSAKA);
        s->tx_len = 224;
        add_acct(s, 0x55, ret42, sizeof ret42, 1);
        TopRes r_bind = run_top(&env, s, ret42, sizeof ret42, NULL, 0, 100000, NULL);
        assert(r_bind.status == 0 && r_bind.out_len == 32 && r_bind.out_data[31] == 0x2a);

        // (1) Exact 16384B inline boundary (zero NewByteArray, trailing canary untouched) & 16385B overflow.
        {
            Code c16k = {0};
            ep1(&c16k, 0xa1); ep1(&c16k, 0); e1(&c16k, 0x53);         // MSTORE8(0, 0xa1)
            ep1(&c16k, 0xb2); ep2(&c16k, 16383); e1(&c16k, 0x53);     // MSTORE8(16383, 0xb2)
            ep2(&c16k, 16384); ep1(&c16k, 0); e1(&c16k, 0xf3);        // RETURN(0, 16384)
            s->io[16 + 16384] = 0xcc;
            uint64_t nba0 = g_new_byte_array_calls;
            TopRes rf = run_top_fast(&env, s, c16k.buf, c16k.len, NULL, 0, 1000000);
            assert(rf.status == 0 && rf.out_len == 16384);
            assert(rf.out_data[0] == 0xa1 && rf.out_data[16383] == 0xb2);
            assert(s->io[16 + 16384] == 0xcc);
            assert(g_new_byte_array_calls == nba0);

            s->io[56 + 16384] = 0xcd;
            TopRes rp = run_top(&env, s, c16k.buf, c16k.len, NULL, 0, 1000000, NULL);
            assert(rp.status == 0 && rp.out_len == 16384);
            assert(rp.out_data[0] == 0xa1 && rp.out_data[16383] == 0xb2);
            assert(s->io[56 + 16384] == 0xcd);
            assert(g_new_byte_array_calls == nba0);

            Code c16k1 = {0};
            ep1(&c16k1, 0xc3); ep1(&c16k1, 0); e1(&c16k1, 0x53);      // MSTORE8(0, 0xc3)
            ep1(&c16k1, 0xd4); ep2(&c16k1, 16384); e1(&c16k1, 0x53);  // MSTORE8(16384, 0xd4)
            ep2(&c16k1, 16385); ep1(&c16k1, 0); e1(&c16k1, 0xf3);     // RETURN(0, 16385)
            TopRes rf2 = run_top_fast(&env, s, c16k1.buf, c16k1.len, NULL, 0, 1000000);
            assert(rf2.status == 0 && rf2.out_len == 16385);
            assert(rf2.out_data[0] == 0xc3 && rf2.out_data[16384] == 0xd4);
            TopRes rp2 = run_top(&env, s, c16k1.buf, c16k1.len, NULL, 0, 1000000, NULL);
            assert(rp2.status == 0 && rp2.out_len == 16385);
            assert(rp2.out_data[0] == 0xc3 && rp2.out_data[16384] == 0xd4);
        }

        // (2) No live input overlap: 64B stack input and 513B heap input (>BESU_INLINE_INPUT),
        //     returning 64B that would overlap io[16..80] if input_data aliased io!
        {
            // CALLDATALOAD(0) ^ 0x55 -> mem[0]; CALLDATALOAD(32) ^ 0xaa -> mem[32]; RETURN(0, 64)
            Code cin = {0};
            ep1(&cin, 0); e1(&cin, 0x35); ep1(&cin, 0x55); e1(&cin, 0x18); ep1(&cin, 0); e1(&cin, 0x52);
            ep1(&cin, 32); e1(&cin, 0x35); ep1(&cin, 0xaa); e1(&cin, 0x18); ep1(&cin, 32); e1(&cin, 0x52);
            ep1(&cin, 64); ep1(&cin, 0); e1(&cin, 0xf3);

            uint8_t in64[64];
            for (size_t i = 0; i < sizeof in64; i++) in64[i] = (uint8_t)(i + 1);
            TopRes r64f = run_top_fast(&env, s, cin.buf, cin.len, in64, sizeof in64, 500000);
            assert(r64f.status == 0 && r64f.out_len == 64);
            assert(r64f.out_data[0] == 1 && r64f.out_data[31] == (32 ^ 0x55));
            assert(r64f.out_data[32] == 33 && r64f.out_data[63] == (64 ^ 0xaa));

            uint8_t in513[513];
            for (size_t i = 0; i < sizeof in513; i++) in513[i] = (uint8_t)((i * 7 + 3) & 0xff);
            // Also verify byte 512 from heap input survives into output!
            Code cin513 = {0};
            ep2(&cin513, 512); e1(&cin513, 0x35); ep1(&cin513, 248); e1(&cin513, 0x1c); // byte 512
            ep1(&cin513, 0); e1(&cin513, 0x53);
            ep1(&cin513, 32); e1(&cin513, 0x35); ep1(&cin513, 32); e1(&cin513, 0x52);
            ep1(&cin513, 64); ep1(&cin513, 0); e1(&cin513, 0xf3);
            TopRes r513f = run_top_fast(&env, s, cin513.buf, cin513.len, in513, sizeof in513, 500000);
            assert(r513f.status == 0 && r513f.out_len == 64);
            assert(r513f.out_data[0] == in513[512] && memcmp(r513f.out_data + 32, in513 + 32, 32) == 0);
            TopRes r513p = run_top(&env, s, cin513.buf, cin513.len, in513, sizeof in513, 500000, NULL);
            assert(r513p.status == 0 && r513p.out_len == 64);
            assert(r513p.out_data[0] == in513[512] && memcmp(r513p.out_data + 32, in513 + 32, 32) == 0);
        }

        // (3) 70-slot multi-batch writeback + 1024B inline output survival (proves apply_wb/flush_wb_c
        //     triggered by db.syncStorage(false) AFTER finalizeEvmcHostedOutput never clobbers io+16!).
        {
            Code c70 = {0};
            ep1(&c70, 0);
            size_t jd = c70.len; e1(&c70, 0x5b);
            e1(&c70, 0x80); ep1(&c70, 70); e1(&c70, 0x11); e1(&c70, 0x15);
            size_t px = c70.len + 1; ep2(&c70, 0); e1(&c70, 0x57);
            e1(&c70, 0x80); ep1(&c70, 3); e1(&c70, 0x01); e1(&c70, 0x81); e1(&c70, 0x55);
            ep1(&c70, 1); e1(&c70, 0x01); ep2(&c70, (uint16_t)jd); e1(&c70, 0x56);
            size_t ex = c70.len; e1(&c70, 0x5b); e1(&c70, 0x50);
            ep1(&c70, 0xe1); ep1(&c70, 0); e1(&c70, 0x53);       // MSTORE8(0, 0xe1)
            ep1(&c70, 0xe2); ep2(&c70, 512); e1(&c70, 0x53);     // MSTORE8(512, 0xe2)
            ep1(&c70, 0xe3); ep2(&c70, 1023); e1(&c70, 0x53);    // MSTORE8(1023, 0xe3)
            ep2(&c70, 1024); ep1(&c70, 0); e1(&c70, 0xf3);       // RETURN(0, 1024)
            c70.buf[px] = (uint8_t)(ex >> 8); c70.buf[px + 1] = (uint8_t)(ex & 0xff);

            init_besu(s, 311, EVMC_OSAKA);
            s->tx_len = 224;
            add_acct(s, 0x55, c70.buf, c70.len, 1);
            TopRes rb = run_top(&env, s, ret42, sizeof ret42, NULL, 0, 100000, NULL);
            assert(rb.status == 0);
            TopRes r70 = run_top_fast(&env, s, c70.buf, c70.len, NULL, 0, 5000000);
            assert(r70.status == 0 && r70.out_len == 1024);
            assert(r70.out_data[0] == 0xe1 && r70.out_data[512] == 0xe2 && r70.out_data[1023] == 0xe3);
            assert(s->standalone_wb_applies == 1 && s->piggyback_exec_wb == 1);
            for (uint8_t i = 0; i < 70; i++) assert(read_slot_byte(s, 0x55, i) == (uint8_t)(i + 3));
        }

        // (4) REVERT with inline 32B, exact 16384B, and overflow 16385B outputs via executeFast & executePacked.
        {
            uint8_t slot0_before = read_slot_byte(s, 0x55, 0);
            Code rev32 = {0};
            ep1(&rev32, 0x99); ep1(&rev32, 0); e1(&rev32, 0x55);
            ep1(&rev32, 0x6b); ep1(&rev32, 0); e1(&rev32, 0x52);
            ep1(&rev32, 32); ep1(&rev32, 0); e1(&rev32, 0xfd);
            TopRes rr = run_top_fast(&env, s, rev32.buf, rev32.len, NULL, 0, 500000);
            assert(rr.status == EVMC_REVERT && rr.out_len == 32 && rr.out_data[31] == 0x6b);
            assert(read_slot_byte(s, 0x55, 0) == slot0_before);

            Code rev16k1 = {0};
            ep1(&rev16k1, 0x88); ep1(&rev16k1, 0); e1(&rev16k1, 0x55);
            ep1(&rev16k1, 0xf1); ep1(&rev16k1, 0); e1(&rev16k1, 0x53);
            ep1(&rev16k1, 0xf2); ep2(&rev16k1, 16384); e1(&rev16k1, 0x53);
            ep2(&rev16k1, 16385); ep1(&rev16k1, 0); e1(&rev16k1, 0xfd);
            TopRes rrl = run_top_fast(&env, s, rev16k1.buf, rev16k1.len, NULL, 0, 1000000);
            assert(rrl.status == EVMC_REVERT && rrl.out_len == 16385);
            assert(rrl.out_data[0] == 0xf1 && rrl.out_data[16384] == 0xf2);
            assert(read_slot_byte(s, 0x55, 0) == slot0_before);
        }

        // (5) Nested executeFast calls + lazy tx context (BESU_FAST_LAZY_TX_BIT = 1ULL<<54):
        //     - Pure return with LAZY_TX_BIT: 0 op=18 calls on new DSO!
        //     - Parent (no tx opcodes) -> child via executeFast (reads NUMBER) -> parent reads NUMBER:
        //       exact 1 op=18 call across both frames, exact block number returned!
        //     - Failing op=18 throws cleanly and resets tx_loaded.
        {
            const uint64_t LAZY_BIT = 1ULL << 54;
            init_besu(s, 312, EVMC_OSAKA);
            s->tx_len = 224;
            add_acct(s, 0x55, ret42, sizeof ret42, 1);
            assert(run_top(&env, s, ret42, sizeof ret42, NULL, 0, 100000, NULL).status == 0);
            memset(s->tx, 0, 224); // Poison tx buffer to prove lazy op=18 actually populates it!
            s->lazy_tx_calls = 0;
            TopRes r_pure = run_top_fast_flags(&env, s, ret42, sizeof ret42, NULL, 0, 100000, LAZY_BIT);
            assert(r_pure.status == 0 && r_pure.out_len == 32 && r_pure.out_data[31] == 0x2a);
            if (dso_has_into) {
                assert(s->lazy_tx_calls == 0);
            } else {
                assert(s->lazy_tx_calls == 1);
            }

            // Nested executeFast child (0x77) reads NUMBER and returns 1024B;
            // parent (0x55) calls 0x77 (no tx read before call!), then reads NUMBER^ORIGIN^CHAINID and returns 64B.
            Code child_ctx = {0};
            e1(&child_ctx, 0x43); ep1(&child_ctx, 0); e1(&child_ctx, 0x52);          // MSTORE(0, NUMBER)
            ep1(&child_ctx, 0x7d); ep2(&child_ctx, 1023); e1(&child_ctx, 0x53);      // MSTORE8(1023, 0x7d)
            ep2(&child_ctx, 1024); ep1(&child_ctx, 0); e1(&child_ctx, 0xf3);         // RETURN(0, 1024)

            Code parent_ctx = {0};
            // CALL(gas=0x30000, addr=0x77, val=0, in=0..0, out=0..32)
            ep1(&parent_ctx, 32); ep1(&parent_ctx, 0); ep1(&parent_ctx, 0); ep1(&parent_ctx, 0);
            ep1(&parent_ctx, 0); ep1(&parent_ctx, 0x77); ep2(&parent_ctx, 0xC000); e1(&parent_ctx, 0xf1); e1(&parent_ctx, 0x50);
            // MSTORE(32, NUMBER ^ ORIGIN ^ CHAINID)
            e1(&parent_ctx, 0x43); e1(&parent_ctx, 0x32); e1(&parent_ctx, 0x18);
            e1(&parent_ctx, 0x46); e1(&parent_ctx, 0x18); ep1(&parent_ctx, 32); e1(&parent_ctx, 0x52);
            ep1(&parent_ctx, 64); ep1(&parent_ctx, 0); e1(&parent_ctx, 0xf3);

            init_besu(s, 313, EVMC_OSAKA);
            s->tx_len = 224;
            s->child_use_fast = 1;
            add_acct(s, 0x55, parent_ctx.buf, parent_ctx.len, 1);
            add_acct(s, 0x77, child_ctx.buf, child_ctx.len, 1);
            assert(run_top(&env, s, ret42, sizeof ret42, NULL, 0, 100000, NULL).status == 0);
            memset(s->tx, 0, 224);
            s->lazy_tx_calls = 0;
            TopRes rn = run_top_fast_flags(&env, s, parent_ctx.buf, parent_ctx.len, NULL, 0, 2000000, LAZY_BIT);
            assert(rn.status == 0 && rn.out_len == 64);
            uint64_t child_num = ((uint64_t)rn.out_data[30] << 8) | rn.out_data[31];
            uint64_t parent_xor = ((uint64_t)rn.out_data[62] << 8) | rn.out_data[63];
            assert(child_num == 313);
            assert(parent_xor == (313u ^ 0x11u ^ 1u));
            assert(s->child_calls == 1);
            assert(s->lazy_tx_calls == 1); // Loaded ONCE by child (or parent on old DSO), reused by both!

            // Exception during lazy op=18 propagates cleanly and does not poison subsequent calls.
            Code read_num = {0};
            e1(&read_num, 0x43); ep1(&read_num, 0); e1(&read_num, 0x52);
            ep1(&read_num, 32); ep1(&read_num, 0); e1(&read_num, 0xf3);
            s->fail_on_lazy_tx = 1;
            TopRes rfail = run_top_fast_flags(&env, s, read_num.buf, read_num.len, NULL, 0, 100000, LAZY_BIT);
            assert(rfail.status == -99 && tls_thrown_exc != NULL);
            jni_DeleteLocalRef(&env, tls_thrown_exc);
            tls_thrown_exc = NULL;
            s->fail_on_lazy_tx = 0;
            s->lazy_tx_calls = 0;
            TopRes rok = run_top_fast_flags(&env, s, read_num.buf, read_num.len, NULL, 0, 100000, LAZY_BIT);
            assert(rok.status == 0 && rok.out_len == 32 && ((((uint64_t)rok.out_data[30] << 8) | rok.out_data[31]) == 313));
            assert(s->lazy_tx_calls == 1);
        }
    }

    // 4e. Direct upcall stubs (bindUpcalls): load_wb_upcall + dispatch_io_upcall with zero JNI
    //     CallLongMethodA/CallLongMethod traffic, nested executeFast calls, exception poisoning
    //     via -1 and INT64_MIN, and clean unbind fallback to JNI.
    {
        uint8_t inc[] = {0x5f, 0x54, 0x60, 0x01, 0x01, 0x80, 0x5f, 0x55, 0x5f, 0x52, 0x60, 0x20, 0x5f, 0xf3};
        init_besu(s, 320, EVMC_OSAKA);
        s->tx_len = 224;
        add_acct(s, 0x55, inc, sizeof inc, 1);
        assert(run_top(&env, s, inc, sizeof inc, NULL, 0, 1000000, NULL).status == 0);
        assert(read_slot_byte(s, 0x55, 0) == 1);

        tls_upcall_state = s;
        tls_upcall_env = &env;
        Java_org_hyperledger_besu_evm_FullHost_bindUpcalls(
            &env, NULL,
            (jlong)(uintptr_t)mock_upcall_load_wb,
            (jlong)(uintptr_t)mock_upcall_dispatch_io);

        uint64_t jni_wb0 = g_jni_load_wb_calls;
        uint64_t jni_io0 = g_jni_dispatch_io_calls;
        uint64_t up_wb0 = g_upcall_load_wb_calls;
        uint64_t up_io0 = g_upcall_dispatch_io_calls;

        // Increment runs purely through load_wb_upcall (zero JNI CallLongMethodA).
        TopRes ru1 = run_top_fast(&env, s, inc, sizeof inc, NULL, 0, 1000000);
        assert(ru1.status == 0 && ru1.out_len == 32 && ru1.out_data[31] == 2);
        assert(read_slot_byte(s, 0x55, 0) == 2);
        assert(g_upcall_load_wb_calls == up_wb0 + 1);
        assert(g_jni_load_wb_calls == jni_wb0);
        assert(g_jni_dispatch_io_calls == jni_io0);

        // Nested call + lazy tx + LOG1 + BALANCE + SSTORE all run through upcalls (zero JNI dispatchIO/loadWb).
        Code child_u = {0};
        ep1(&child_u, 0); e1(&child_u, 0x54); ep1(&child_u, 5); e1(&child_u, 0x01); // SLOAD(0)+5
        e1(&child_u, 0x80); ep1(&child_u, 0); e1(&child_u, 0x55);                   // SSTORE(0, v)
        e1(&child_u, 0x43); e1(&child_u, 0x01);                                     // + NUMBER
        ep1(&child_u, 0); e1(&child_u, 0x52); ep1(&child_u, 32); ep1(&child_u, 0); e1(&child_u, 0xf3);

        Code parent_u = {0};
        ep1(&parent_u, 0xaa); ep1(&parent_u, 32); ep1(&parent_u, 0); e1(&parent_u, 0xa1); // LOG1
        ep1(&parent_u, 32); ep1(&parent_u, 0); ep1(&parent_u, 0); ep1(&parent_u, 0);
        ep1(&parent_u, 0); ep1(&parent_u, 0x77); ep2(&parent_u, 0xC000); e1(&parent_u, 0xf1); e1(&parent_u, 0x50);
        ep1(&parent_u, 32); ep1(&parent_u, 0); e1(&parent_u, 0xf3);

        s->child_use_fast = 1;
        add_acct(s, 0x77, child_u.buf, child_u.len, 1);
        memset(s->tx, 0, 224);
        s->lazy_tx_calls = 0;
        TopRes run = run_top_fast_flags(&env, s, parent_u.buf, parent_u.len, NULL, 0, 2000000, 1ULL << 54);
        assert(run.status == 0 && run.out_len == 32);
        uint64_t got_u = ((uint64_t)run.out_data[30] << 8) | run.out_data[31];
        assert(got_u == 325u); // 0 + 5 + 320
        assert(read_slot_byte(s, 0x77, 0) == 5);
        assert(s->world.small_logs == 1 && s->lazy_tx_calls == 1);
        assert(g_upcall_load_wb_calls > up_wb0 + 1);
        assert(g_upcall_dispatch_io_calls > up_io0);
        assert(g_jni_load_wb_calls == jni_wb0);
        assert(g_jni_dispatch_io_calls == jni_io0);

        // dispatch_io_upcall exception poisoning via INT64_MIN suppresses subsequent TSTORE cleanly.
        Code c_bal = {0};
        ep1(&c_bal, 0x66); e1(&c_bal, 0x31); e1(&c_bal, 0x50); // BALANCE(0x66) -> INT64_MIN
        ep1(&c_bal, 0xAB); ep1(&c_bal, 0); e1(&c_bal, 0x5d);   // TSTORE MUST NOT run!
        e1(&c_bal, 0x00);
        s->fail_on_balance = 1;
        s->tstore_after_fail = 0;
        TopRes rbf = run_top_fast(&env, s, c_bal.buf, c_bal.len, NULL, 0, 500000);
        assert(rbf.status == -98 && s->tstore_after_fail == 0);
        assert(g_jni_dispatch_io_calls == jni_io0);
        s->fail_on_balance = 0;

        // load_wb_upcall exception poisoning via -1 (forked so main process wb_stats.failures stays 0).
        {
            pid_t pid = fork();
            assert(pid >= 0);
            if (pid == 0) {
                Code poison = {0};
                ep1(&poison, 0); e1(&poison, 0x54); e1(&poison, 0x50);
                ep1(&poison, 0xAB); ep1(&poison, 0); e1(&poison, 0x5d);
                e1(&poison, 0x00);
                s->fail_on_balance = 1;
                s->tstore_after_fail = 0;
                g_load_wb_fail_next = 1;
                uint64_t jw0 = g_jni_load_wb_calls;
                TopRes rp = run_top_fast(&env, s, poison.buf, poison.len, NULL, 0, 500000);
                assert(rp.status == -98 && s->tstore_after_fail == 0 && g_jni_load_wb_calls == jw0);
                _exit(0);
            }
            int st = 0;
            assert(waitpid(pid, &st, 0) == pid);
            assert(WIFEXITED(st) && WEXITSTATUS(st) == 0);
        }

        // Unbind upcalls -> transparent fallback back to JNI CallLongMethodA.
        Java_org_hyperledger_besu_evm_FullHost_bindUpcalls(&env, NULL, 0, 0);
        tls_upcall_state = NULL;
        tls_upcall_env = NULL;
        uint64_t jni_wb1 = g_jni_load_wb_calls;
        TopRes rfb = run_top_fast(&env, s, inc, sizeof inc, NULL, 0, 1000000);
        assert(rfb.status == 0 && rfb.out_len == 32 && rfb.out_data[31] == 3);
        assert(g_jni_load_wb_calls == jni_wb1 + 1);
    }

    // 5. Deep recursion (depth 18 > 16-slot code slab pool!) + multi-fork Cancun/Prague/Osaka
    {
        Code rec = {0};
        ep1(&rec, 0); e1(&rec, 0x35); ep1(&rec, 248); e1(&rec, 0x1c); // depth
        e1(&rec, 0x80); e1(&rec, 0x15);
        size_t p_leaf = rec.len + 1; ep2(&rec, 0); e1(&rec, 0x57);
        ep1(&rec, 1); e1(&rec, 0x90); e1(&rec, 0x03); ep1(&rec, 0); e1(&rec, 0x53);
        ep1(&rec, 32); ep1(&rec, 0); ep1(&rec, 1); ep1(&rec, 0);
        ep1(&rec, 0); ep1(&rec, 0x55); ep2(&rec, 0xFFFF); e1(&rec, 0xf1); e1(&rec, 0x50);
        ep1(&rec, 32); ep1(&rec, 0); e1(&rec, 0xf3);
        size_t pc_leaf = rec.len; e1(&rec, 0x5b); e1(&rec, 0x50);
        e1(&rec, 0x43); ep1(&rec, 0); e1(&rec, 0x52); // MSTORE(0, NUMBER)
        ep1(&rec, 32); ep1(&rec, 0); e1(&rec, 0xf3);
        rec.buf[p_leaf] = (uint8_t)(pc_leaf >> 8); rec.buf[p_leaf + 1] = (uint8_t)(pc_leaf & 0xff);

        for (int rev = EVMC_CANCUN; rev <= EVMC_OSAKA; rev++) {
            init_besu(s, 400 + rev, rev);
            add_acct(s, 0x55, rec.buf, rec.len, 1);
            uint8_t in[1] = { 18 };
            TopRes r = run_top(&env, s, rec.buf, rec.len, in, 1, 10000000, NULL);
            assert(r.status == 0 && r.out_len == 32 && s->child_calls == 18);
            uint64_t got = ((uint64_t)r.out_data[30] << 8) | r.out_data[31];
            assert(got == (uint64_t)(400 + rev));
        }
    }

    // 6. Exception poisoning: BALANCE throws -> subsequent TSTORE suppressed -> original exception rethrown!
    {
        Code c = {0};
        ep1(&c, 0x66); e1(&c, 0x31); e1(&c, 0x50); // BALANCE(0x66) throws!
        ep1(&c, 0xAB); ep1(&c, 0); e1(&c, 0x5d);   // TSTORE(0, 0xAB) MUST NOT run!
        e1(&c, 0x00);
        init_besu(s, 500, EVMC_OSAKA);
        s->fail_on_balance = 1;
        add_acct(s, 0x55, c.buf, c.len, 1);
        TopRes r = run_top(&env, s, c.buf, c.len, NULL, 0, 500000, NULL);
        assert(r.status == -99 && tls_thrown_exc != NULL);
        assert(s->tstore_after_fail == 0);
        jni_DeleteLocalRef(&env, tls_thrown_exc);
        tls_thrown_exc = NULL;
    }

    // 7. Tier 2 JIT compilation + sequential LIFO pool reuse + concurrent cold_vm_thread + detailedFields & processStats
    {
        Code t2 = make_tier2_code();
        for (int i = 0; i < 5; i++) {
            MockObj *det = (i == 4) ? alloc_obj(OBJ_LONGS, 21) : NULL;
            init_besu(s, 800 + i, EVMC_OSAKA);
            add_acct(s, 0x55, t2.buf, t2.len, 1);
            TopRes r = run_top(&env, s, t2.buf, t2.len, NULL, 0, 2000000, det);
            assert(r.status == 0 && r.out_len == 32);
            if (det) {
                jlong *f = det->data;
                assert(f[0] == 0 && f[5] == 1 && f[11] == 1 && f[19] == 0); // 1 native frame, 1 wb frame, 0 wb failures
                jni_DeleteLocalRef(&env, det);
            }
        }
        jlongArray ps1 = Java_org_hyperledger_besu_evm_FullHost_processStats(&env, NULL);
        jlong c1 = ((jlong *)((MockObj *)ps1)->data)[1];
        jlong n1 = ((jlong *)((MockObj *)ps1)->data)[0];
        assert(c1 >= 1 && n1 >= 3);
        jni_DeleteLocalRef(&env, ps1);

        for (int i = 0; i < 4; i++) {
            pthread_t th;
            SeqArg sa = { .code = &t2, .id = i };
            assert(!pthread_create(&th, NULL, seq_thread, &sa));
            assert(!pthread_join(th, NULL));
        }
        jlongArray ps2 = Java_org_hyperledger_besu_evm_FullHost_processStats(&env, NULL);
        jlong *d2 = ((MockObj *)ps2)->data;
        assert(d2[1] == c1 && d2[0] == n1 + 4); // 0 new compiles across 4 sequential threads, +4 native!
        jni_DeleteLocalRef(&env, ps2);

        Bar bar;
        bar_init(&bar, 4);
        pthread_t ths[4];
        ConcArg ca[4];
        for (int i = 0; i < 4; i++) {
            ca[i] = (ConcArg){ .code = &t2, .bar = &bar, .id = i };
            assert(!pthread_create(&ths[i], NULL, conc_thread, &ca[i]));
        }
        for (int i = 0; i < 4; i++) assert(!pthread_join(ths[i], NULL));

        jlongArray ps3 = Java_org_hyperledger_besu_evm_FullHost_processStats(&env, NULL);
        jlong d3[16];
        memcpy(d3, ((MockObj *)ps3)->data, sizeof d3);
        jni_DeleteLocalRef(&env, ps3);
        assert(d3[3] == 0 && d3[5] == 0 && d3[14] == 0); // 0 compile failures, 0 contention, 0 wb failures
        assert(d3[6] == d3[0] + d3[2]); // wb.frames == native + interpreted!
        assert(g_get_object_class_calls == 1);
        assert(g_get_method_id_calls == 4);
        assert(g_live_local_refs == 0);
        printf("PASS besu/stateful real-DSO suite: native=%" PRId64 " compiled=%" PRId64
               " interpreted=%" PRId64 " wb_frames=%" PRId64 " published=%" PRId64
               " get_cls=%" PRIu64 " get_mid=%" PRIu64 " live_refs=%" PRId64 "\n",
               d3[0], d3[1], d3[2], d3[6], d3[11],
               g_get_object_class_calls, g_get_method_id_calls, g_live_local_refs);
    }

    free(s);
    return 0;
}
