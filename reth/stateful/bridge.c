#define _GNU_SOURCE
#include "evmc_guillotine.h"
#include "tier2.h"
#include <inttypes.h>
#include <string.h>
#include <dlfcn.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include "writeback.h"
extern int reth_wb_load(void *,const uint8_t *,const uint8_t *,uint8_t *,uint8_t *);
extern int reth_wb_apply(void *,const uint8_t *,const uint8_t *,size_t);
static guillotine_bind_v1 bind_wb;
static int (*wb_stats)(struct evmc_vm *,struct guillotine_wb_stats_v1 *);
static int wb_active;
int reth_wb_enabled(void) { return wb_active; }
static void init_wb(void *lib) {
    const char *requested=getenv("RETH_WB");
    if (requested && strcmp(requested,"0") && strcmp(requested,"1")) abort();
    wb_active=!requested || !strcmp(requested,"1");
    bind_wb=dlsym(lib,"guillotine_evmc_writeback_v1");
    wb_stats=dlsym(lib,"guillotine_evmc_writeback_stats_v1");
    if (!bind_wb || !wb_stats) abort();
}
static void enable_wb(struct evmc_vm *vm) {
    struct guillotine_wb_stats_v1 s={0};
    if(vm->set_option(vm,"writeback_empty","0")) abort();
    if (!wb_active) {
        if (vm->set_option(vm,"writeback","0") || wb_stats(vm,&s)!=1 || s.enabled || s.batched || s.frames) abort();
        return;
    }
    if (bind_wb(vm,reth_wb_load,reth_wb_apply)!=1 ||
        vm->set_option(vm,"writeback","1") || vm->set_option(vm,"writeback_batch","1") ||
        wb_stats(vm,&s)!=1 || s.enabled!=1 || s.batched!=1 || s.frames || s.failures) abort();
}
static void report_wb(uint64_t frames) {
    struct guillotine_wb_stats_v1 s={0};
    if (wb_stats(NULL,&s)!=1 || s.failures || s.frames!=(wb_active ? frames : 0) || s.published>s.stores ||
        s.batches>s.published || s.published>64*s.batches) abort();
    fprintf(stderr,"RETH_WB_STATS {\"enabled\":%d,\"frames\":%" PRIu64 ",\"misses\":%" PRIu64 ",\"hits\":%" PRIu64
        ",\"stores\":%" PRIu64 ",\"batches\":%" PRIu64 ",\"published\":%" PRIu64
        ",\"barriers\":%" PRIu64 ",\"discarded\":%" PRIu64 ",\"failures\":%" PRIu64 ",\"peak_slots\":%" PRIu64 "}\n",
        wb_active,s.frames,s.misses,s.hits,s.stores,s.batches,s.published,s.barriers,s.discarded,s.failures,s.peak_slots);
}


_Static_assert(sizeof(struct evmc_message) == 184, "64-bit EVMC v12");
_Static_assert(sizeof(struct evmc_result) == 72, "64-bit EVMC v12");
static pthread_once_t once = PTHREAD_ONCE_INIT;
static pthread_key_t key;
static struct evmc_vm *(*create)(void);
static int (*cache_state)(void);
static bool (*get_stats)(struct evmc_vm *,struct guillotine_evmc_stats *);
static int tier2;
static int initial_state;
static struct guillotine_evmc_stats config;
static pthread_once_t configured = PTHREAD_ONCE_INIT;
static _Thread_local struct evmc_vm *setting_up;
static void report_stats(void) {
    struct guillotine_evmc_stats s = {0};
    if (get_stats && !get_stats(NULL,&s)) abort();
    report_wb(s.native_frames + s.interpreted_frames);
    fprintf(stderr,"RETH_EVMC_STATS {\"jit\":%" PRIu64 ",\"stats_available\":%d,\"keccak_cache\":%" PRIu64 ",\"initial_state\":%d,"
        "\"jit_supported\":%" PRIu64 ",\"threshold\":%" PRIu64 ",\"native\":%" PRIu64 ",\"compiled\":%" PRIu64
        ",\"interpreted\":%" PRIu64 ",\"failures\":%" PRIu64 ",\"unhashed\":%" PRIu64 ",\"contention\":%" PRIu64 "}\n",
        config.jit_enabled,!!get_stats,config.keccak_cache,initial_state,config.jit_supported,config.call_threshold,s.native_frames,s.compiled,
        s.interpreted_frames,s.compile_failures,s.unhashed_frames,s.contention_frames);
}
static void capture_config(void) {
    if (get_stats && !get_stats(setting_up,&config)) abort();
    initial_state = cache_state();
    if (atexit(report_stats)) abort();
}
int reth_keccak_state(void) {
    // Audit reads only. The loader checks cold state before creating each worker.
    return cache_state();
}
static void destroy(void *ptr) {
    struct evmc_vm *vm = ptr;
    vm->destroy(vm);
}
static void load_engine(void) {
    const char *path = getenv("GUILLOTINE_EVMC_LIB");
    if (!path || !*path) abort();
    void *lib = dlopen(path,RTLD_NOW|RTLD_LOCAL);
    if (!lib) { fprintf(stderr,"%s\n",dlerror()); abort(); }
    init_wb(lib);
    create = dlsym(lib,"evmc_create_guillotine");
    cache_state = dlsym(lib,"guillotine_evmc_keccak_cache_state");
    get_stats = dlsym(lib,"guillotine_evmc_get_stats");
    const char *jit = getenv("GUILLOTINE_JIT");
    if (jit && strcmp(jit,"0") && strcmp(jit,"1")) abort();
    tier2 = !jit || !strcmp(jit,"1");
    if (!get_stats) { fprintf(stderr,"Tier 2 requires a stats-capable library\n"); abort(); }
    if (!create || !cache_state || getenv("GUILLOTINE_NO_KECCAK_CACHE") || pthread_key_create(&key,destroy)) abort();
}
static struct evmc_vm *acquire(void) {
    pthread_once(&once,load_engine);
    struct evmc_vm *vm = pthread_getspecific(key);
    if (vm) return vm;
    const char *fusion = getenv("FUSION");
    int state = cache_state();
    if (state != 0) abort();
    vm = create();
    if (!vm || vm->abi_version != 12 || !vm->set_option ||
        vm->set_option(vm,"fusion",fusion ? fusion : "1") ||
        vm->set_option(vm,"cold_tier0","1") || vm->set_option(vm,"jit",tier2 ? "1" : "0") ||
        (get_stats && vm->set_option(vm,"jit_eager","0")) ||
        vm->set_option(vm,"keccak_cache","1") ||
        vm->set_option(vm,"host_journal","1") || pthread_setspecific(key,vm)) abort();
    enable_wb(vm);
    if (get_stats) {
        struct guillotine_evmc_stats s;
        if (!get_stats(vm,&s) || s.jit_enabled!=(uint64_t)tier2 || !s.keccak_cache ||
            (tier2 && (!s.jit_supported || s.call_threshold!=2))) abort();
    }
    setting_up=vm;
    pthread_once(&configured,capture_config);
    setting_up=NULL;
    return vm;
}
size_t reth_stack_size(void) {
    static _Thread_local size_t size;
    if (!size) {
#ifdef __APPLE__
        size=pthread_get_stacksize_np(pthread_self());
#else
        pthread_attr_t attr;
        if (pthread_getattr_np(pthread_self(), &attr) ||
            pthread_attr_getstacksize(&attr, &size) || pthread_attr_destroy(&attr)) abort();
#endif
    }
    return size;
}
struct evmc_result reth_execute(const struct evmc_host_interface *host,
                                struct evmc_host_context *context, int revision,
                                const struct evmc_message *msg) {
    struct evmc_vm *vm = acquire();
    return vm->execute(vm,host,context,revision,msg,msg->code,msg->code_size);
}
