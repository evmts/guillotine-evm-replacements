#include "host.h"
#include <pthread.h>
#include <dlfcn.h>
#include <string.h>
struct evmc_host_context {
 uintptr_t id;
 Tx tx;
 int failed;
 uint8_t call_out[HOST_INLINE_OUT];
};
#include "writeback.h"
#include "worker.h"
static void *approved_dso;
extern int goWBLoad(uintptr_t,uint8_t*,uint8_t*,uint8_t*,uint8_t*);
extern int goWBApply(uintptr_t,uint8_t*,uint8_t*,size_t);
static guillotine_bind_v1 wb_bind;
static int (*wb_stats)(struct evmc_vm*,struct guillotine_wb_stats_v1*);
static int wb_load(void *ctx,const uint8_t *addr,const uint8_t *k,uint8_t *original,uint8_t *current){
 H *h=ctx;
 int status=goWBLoad(h->id,(uint8_t*)addr,(uint8_t*)k,original,current);
 if(status!=0 && status!=1)h->failed=1;
 return status;
}
static int wb_apply(void *ctx,const uint8_t *addr,const uint8_t *records,size_t n){
 H *h=ctx;
 int ok=goWBApply(h->id,(uint8_t*)addr,(uint8_t*)records,n);
 if(ok!=1)h->failed=1;
 return ok;
}
static void register_wb(struct evmc_vm *vm){
 struct guillotine_wb_stats_v1 cfg={0};
 if(!wb_bind || !wb_stats || wb_bind(vm,wb_load,wb_apply)!=1 ||
    vm->set_option(vm,"writeback_empty","0") || vm->set_option(vm,"writeback","1") || vm->set_option(vm,"writeback_batch","1") ||
    wb_stats(vm,&cfg)!=1 || cfg.enabled!=1 || cfg.batched!=1 || cfg.failures)abort();
}

extern void goState(uintptr_t,Query *);
static void query(H*h,Query*q){if(q->op==SET||q->op==SLOT||q->op==GET)abort(); goState(h->id,q);}
static bool exists(H*h,const A*a){ Query q={.op=EXISTS,.a=*a}; query(h,&q);return q.n; }
static W get(H*h,const A*a,const W*k){ Query q={.op=GET,.a=*a,.k=*k}; query(h,&q);return q.v; }
static int set(H*h,const A*a,const W*k,const W*v){ Query q={.op=SET,.a=*a,.k=*k,.v=*v}; query(h,&q);return q.n; }
static W balance(H*h,const A*a){ Query q={.op=BALANCE,.a=*a}; query(h,&q);return q.v; }
static size_t size(H*h,const A*a){ Query q={.op=SIZE,.a=*a}; query(h,&q);return q.n; }
static W hash(H*h,const A*a){ Query q={.op=HASH,.a=*a}; query(h,&q);return q.v; }
static size_t copy_code(H*h,const A*a,size_t off,uint8_t*p,size_t n){ Query q={.op=COPY,.a=*a,.n=off,.data=p,.len=n}; query(h,&q);return q.n; }
static bool destroy(H*h,const A*a,const A*b){ Query q={.op=DESTROY,.a=*a,.b=*b}; query(h,&q);return q.n; }
static void free_output(const Res*r){free((void*)r->output_data);}
static Res call(H*h,const Msg*m){
 Query q={.op=CALL,.msg=m,.call_out=h->call_out,.call_out_cap=HOST_INLINE_OUT};
 query(h,&q);
 if(q.call_out_inline){
  q.result.output_data=h->call_out;
  q.result.release=NULL;
 } else if(q.result.output_data){
  q.result.release=free_output;
 }
 return q.result;
}
static Tx context(H*h){return h->tx;}
static W blockhash(H*h,int64_t n){ Query q={.op=BLOCKHASH,.n=n}; query(h,&q);return q.v; }
static void emit(H*h,const A*a,const uint8_t*d,size_t n,const W*t,size_t l){Query q={.op=LOG,.a=*a,.data=(uint8_t*)d,.len=n,.topics=(W*)t,.n=l};query(h,&q);}
static int warm(H*h,const A*a){ Query q={.op=WARM,.a=*a}; query(h,&q);return q.n; }
static int slot(H*h,const A*a,const W*k){ Query q={.op=SLOT,.a=*a,.k=*k}; query(h,&q);return q.n; }
static W tload(H*h,const A*a,const W*k){ Query q={.op=TLOAD,.a=*a,.k=*k}; query(h,&q);return q.v; }
static void tstore(H*h,const A*a,const W*k,const W*v){ Query q={.op=TSTORE,.a=*a,.k=*k,.v=*v}; query(h,&q); }
struct evmc_host_interface {
 bool (*exists)(H*,const A*);
 W (*get)(H*,const A*,const W*);
 int (*set)(H*,const A*,const W*,const W*);
 W (*balance)(H*,const A*);
 size_t (*size)(H*,const A*);
 W (*hash)(H*,const A*);
 size_t (*copy_code)(H*,const A*,size_t,uint8_t*,size_t);
 bool (*destroy)(H*,const A*,const A*);
 Res (*call)(H*,const Msg*);
 Tx (*context)(H*);
 W (*blockhash)(H*,int64_t);
 void (*emit)(H*,const A*,const uint8_t*,size_t,const W*,size_t);
 int (*warm)(H*,const A*);
 int (*slot)(H*,const A*,const W*);
 W (*tload)(H*,const A*,const W*);
 void (*tstore)(H*,const A*,const W*,const W*);
};
static const struct evmc_host_interface callbacks={exists,get,set,balance,size,hash,copy_code,destroy,call,context,blockhash,emit,warm,slot,tload,tstore};
static pthread_once_t once=PTHREAD_ONCE_INIT;
static pthread_key_t key;
static struct evmc_vm *(*factory)(void);
static int osaka_only;
static void drop(void *p){struct evmc_vm *vm=p;vm->destroy(vm);}
static void init_host(void){
 const char *path=getenv("GUILLOTINE_EVMC_LIB");
 if(!path||!*path)abort();
 const char *strict=getenv("GUILLOTINE_OSAKA_ONLY");
 if(strict && !strcmp(strict,"1"))osaka_only=1;
 void *lib=dlopen(path,RTLD_LOCAL|RTLD_NOW);
 if(lib){
  approved_dso=lib;
  wb_bind=dlsym(lib,"guillotine_evmc_writeback_v1");
  wb_stats=dlsym(lib,"guillotine_evmc_writeback_stats_v1");
 }
 if(!wb_bind||!wb_stats||!lib||!(factory=dlsym(lib,"evmc_create_guillotine"))||pthread_key_create(&key,drop))abort();
}
static Res invoke(uintptr_t id,ExecArg *arg,uint8_t *code,size_t len,uint8_t *input,size_t n,W *hashes,int rev){
 pthread_once(&once,init_host);
 if(osaka_only ? (rev!=14) : (rev<12||rev>14))abort();
 struct evmc_vm *vm=pthread_getspecific(key);
 if(!vm){
  const char *jit=getenv("BENCH_JIT");
  if(!jit)jit="1";
  if(strcmp(jit,"0")&&strcmp(jit,"1"))abort();
  vm=factory();
  const char *fusion=getenv("FUSION");
  if(!vm||vm->abi_version!=12||!vm->set_option||vm->set_option(vm,"keccak_cache","1")||vm->set_option(vm,"fusion",fusion?fusion:"1")||
    vm->set_option(vm,"cold_tier0","1")||vm->set_option(vm,"jit",jit)||vm->set_option(vm,"host_journal","1")||pthread_setspecific(key,vm))abort();
  register_wb(vm);
  if(!check_guillotine_worker(approved_dso,vm))abort();
 }
 H h;
 h.id=id;
 h.tx=arg->tx;
 h.tx.hashes=hashes;
 h.failed=0;
 Msg msg=arg->msg;
 msg.input_data=input;
 msg.input_size=n;
 Res result=vm->execute(vm,&callbacks,&h,rev,&msg,code,len);
 if(h.failed){
  if(result.release)result.release(&result);
  arg->copied=0;
  return (Res){.status_code=-1};
 }
 if(result.output_size>0 && result.output_size<=HOST_INLINE_OUT && result.output_data!=NULL){
  memcpy(arg->out,result.output_data,result.output_size);
  if(result.release)result.release(&result);
  result.output_data=NULL;
  result.release=NULL;
  arg->copied=1;
 } else {
  arg->copied=0;
 }
 return result;
}
void release_host(Res*r){if(r->release)r->release(r);}

// The Go entry point locks this foreign thread for its lifetime. All
// jobs and results cross synchronized Go channels, never an async C pointer.
extern void goDeepWorker(uintptr_t);
static _Thread_local int on_deep_stack;
static void *deep(void *opaque){
 on_deep_stack=1;
 goDeepWorker((uintptr_t)opaque);
 return NULL;
}
int start_deep_worker(uintptr_t id){
 pthread_t thread;
 pthread_attr_t attr;
 int err=pthread_attr_init(&attr);
 if(err)return err;
 err=pthread_attr_setstacksize(&attr,128u*1024*1024);
 if(!err)err=pthread_attr_setdetachstate(&attr,PTHREAD_CREATE_DETACHED);
 if(!err)err=pthread_create(&thread,&attr,deep,(void*)id);
 if(pthread_attr_destroy(&attr))abort();
 return err;
}
Res execute_host(uintptr_t id,ExecArg *arg,uint8_t *code,size_t len,uint8_t *input,size_t n,W *hashes,int rev){
 if(arg->msg.depth>=3 && !on_deep_stack)abort();
 return invoke(id,arg,code,len,input,n,hashes,rev);
}
