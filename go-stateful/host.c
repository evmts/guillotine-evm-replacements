#if defined(__linux__) && !defined(_GNU_SOURCE)
#define _GNU_SOURCE
#endif
#include "host.h"
#include <pthread.h>
#include <dlfcn.h>
#include <string.h>
#ifdef GUILLOTINE_HASH_AUDIT
#include <stdio.h>
#endif
#define HOST_CODE_BUF_CAP (256u * 1024u)
typedef struct {
 A addr;
 uint8_t buf[HOST_WB_INLINE * HOST_WB_REC];
 int count;
 int pre_commits;
} PendingWB;
typedef struct {
 LogRec recs[HOST_LOG_INLINE];
 uint8_t data[HOST_LOG_DATA_CAP];
 int count;
 size_t data_used;
} PendingLogs;
#define HOST_WARM_CACHE 64
typedef struct {
 A addrs[HOST_WARM_CACHE];
 size_t lens[HOST_WARM_CACHE];
 uint8_t code23[HOST_WARM_CACHE][23];
 uint8_t states[HOST_WARM_CACHE];
 int count;
} WarmCache;
typedef struct {
 struct evmc_vm *vm;
 uint8_t *code_buf;
 size_t code_used;
 int commits;
 int invoke_depth;
 PendingWB wb;
 PendingLogs logs;
 WarmCache warm;
} HostThread;
_Static_assert(sizeof(guillotine_fast_call_req_v1)==192,"fast_call_req ABI size");
struct evmc_host_context {
 uintptr_t id;
 Tx *tx;
 int *tx_loaded;
 HostThread *ts;
 int rev;
 int failed;
 uint8_t allow_direct;
 uint8_t allow_logs;
 uint8_t is_static;
 uint8_t hint_state;
 A hint_addr;
 size_t hint_len;
 uint8_t hint_code23[23];
 uint8_t call_out[HOST_INLINE_OUT];
};
typedef struct {
 int on_deep;
 int state;
 uintptr_t lo;
 uintptr_t hi;
} ThreadStack;
static _Thread_local ThreadStack tls_stack;
#include "writeback.h"
#include "worker.h"
static void *approved_dso;
extern int goWBLoad(uintptr_t,uint8_t*,uint8_t*,uint8_t*,uint8_t*,uint8_t*,uint8_t*,int,int,int);
extern int goWBApply(uintptr_t,uint8_t*,uint8_t*,size_t,int,int);
extern int goLogBatch(uintptr_t,LogRec*,int,uint8_t*,size_t);
extern int goDirectRevert(uintptr_t,int);
extern void goDirectInvalid(uintptr_t,int,int64_t);
extern int goDirectCreateCommit(uintptr_t,uint8_t*,uint8_t*,int,int,int,uint8_t*,size_t);
extern void goFastCall(uintptr_t,guillotine_fast_call_req_v1*,FastCallCtx*);
static guillotine_bind_v1 wb_bind;
static int (*wb_stats)(struct evmc_vm*,struct guillotine_wb_stats_v1*);
static guillotine_execute_into_v1 exec_into;
static guillotine_execute_into_hashed_v1 exec_into_hashed;
static guillotine_fast_call_bind_v1 fc_bind;
static const struct evmc_host_interface callbacks;
static Res fast_call(H *h,guillotine_fast_call_req_v1 *req);
static int needs_deep_stack(int depth);

static void invalidate_warm_hints(HostThread *ts){
 for(int i=0;i<ts->warm.count;i++)ts->warm.states[i]=0;
}
static int flush_logs_c(H *h){
 HostThread *ts=h->ts;
 if(ts->logs.count<=0)return 1;
 int n=ts->logs.count;
 size_t dlen=ts->logs.data_used;
 ts->logs.count=0;
 ts->logs.data_used=0;
 int ok=goLogBatch(h->id,ts->logs.recs,n,dlen?ts->logs.data:NULL,dlen);
 if(ok!=1)h->failed=1;
 return ok;
}

static int flush_wb_c(H *h){
 HostThread *ts=h->ts;
 if(ts->wb.count<=0 && ts->wb.pre_commits<=0 && ts->commits<=0)return 1;
 int n=ts->wb.count;
 int pre=ts->wb.pre_commits;
 int c=ts->commits;
 ts->wb.count=0;
 ts->wb.pre_commits=0;
 ts->commits=0;
 int ok=goWBApply(h->id,ts->wb.addr.bytes,ts->wb.buf,(size_t)n,pre,c);
 if(ok!=1)h->failed=1;
 return ok;
}
static int wb_load(void *ctx,const uint8_t *addr,const uint8_t *k,uint8_t *original,uint8_t *current){
 H *h=ctx;
 if(h->failed)return -1;
 HostThread *ts=h->ts;
 int wc=ts->wb.count;
 int pre=ts->wb.pre_commits;
 int pc=ts->commits;
 uint8_t *waddr=NULL,*wdata=NULL;
 if(wc>0){
  waddr=ts->wb.addr.bytes;
  wdata=ts->wb.buf;
  ts->wb.count=0;
 }
 if(pre>0)ts->wb.pre_commits=0;
 if(pc>0)ts->commits=0;
 int status=goWBLoad(h->id,(uint8_t*)addr,(uint8_t*)k,original,current,waddr,wdata,wc,pre,pc);
 if(status!=0 && status!=1)h->failed=1;
 return status;
}
static int wb_apply(void *ctx,const uint8_t *addr,const uint8_t *records,size_t n){
 H *h=ctx;
 if(h->failed || h->is_static){h->failed=1;return 0;}
 HostThread *ts=h->ts;
 if(ts->wb.count==0 && n>0 && n<=HOST_WB_INLINE){
  ts->wb.pre_commits=ts->commits;
  ts->commits=0;
  memcpy(ts->wb.addr.bytes,addr,20);
  memcpy(ts->wb.buf,records,n*HOST_WB_REC);
  ts->wb.count=(int)n;
  return 1;
 }
 if(!flush_wb_c(h))return 0;
 if(n>0 && n<=HOST_WB_INLINE){
  ts->wb.pre_commits=0;
  memcpy(ts->wb.addr.bytes,addr,20);
  memcpy(ts->wb.buf,records,n*HOST_WB_REC);
  ts->wb.count=(int)n;
  return 1;
 }
 int ok=goWBApply(h->id,(uint8_t*)addr,(uint8_t*)records,n,0,0);
 if(ok!=1)h->failed=1;
 return ok;
}
static void register_wb(struct evmc_vm *vm){
 struct guillotine_wb_stats_v1 cfg={0};
 if(!wb_bind || !wb_stats || wb_bind(vm,wb_load,wb_apply)!=1 ||
    vm->set_option(vm,"writeback_empty","0") || vm->set_option(vm,"writeback","1") || vm->set_option(vm,"writeback_batch","1") ||
    wb_stats(vm,&cfg)!=1 || cfg.enabled!=1 || cfg.batched!=1 || cfg.failures)abort();
 if(fc_bind && fc_bind(vm,fast_call)!=1)abort();
}

extern void goState(uintptr_t,Query *);
static void query(H*h,Query*q){
 if(q->op==SET||q->op==SLOT||q->op==GET)abort();
 if(h->failed){
  q->n=0;
  q->v=(W){0};
  if(q->op==CALL || q->op==FAST_CALL){
   q->result.status_code=-1;
   q->result.output_size=0;
   q->call_out_inline=0;
   q->direct_ready=0;
  }
  return;
 }
 HostThread *ts=h->ts;
 if(ts->wb.pre_commits>0){
  q->pre_commits=ts->wb.pre_commits;
  ts->wb.pre_commits=0;
 }
 if(ts->wb.count>0){
  q->wb_addr=ts->wb.addr;
  q->wb_data=ts->wb.buf;
  q->wb_count=ts->wb.count;
  ts->wb.count=0;
 }
 if(ts->commits>0){
  q->pending_commits=ts->commits;
  ts->commits=0;
 }
 if(ts->logs.count>0){
  q->log_recs=ts->logs.recs;
  q->log_count=ts->logs.count;
  q->log_data=ts->logs.data_used?ts->logs.data:NULL;
  q->log_data_len=ts->logs.data_used;
  ts->logs.count=0;
  ts->logs.data_used=0;
 }
 goState(h->id,q);
 if(q->wb_failed)h->failed=1;
}
static bool exists(H*h,const A*a){ Query q={.op=EXISTS,.a=*a}; query(h,&q);return q.n; }
static W get(H*h,const A*a,const W*k){ Query q={.op=GET,.a=*a,.k=*k}; query(h,&q);return q.v; }
static int set(H*h,const A*a,const W*k,const W*v){ Query q={.op=SET,.a=*a,.k=*k,.v=*v}; query(h,&q);return q.n; }
static W balance(H*h,const A*a){ Query q={.op=BALANCE,.a=*a}; query(h,&q);return q.v; }
static size_t size(H*h,const A*a){
 if(!h->failed && h->hint_state!=0 && memcmp(&h->hint_addr,a,sizeof(A))==0)return h->hint_len;
 Query q={.op=SIZE,.a=*a}; query(h,&q);return q.n;
}
static W hash(H*h,const A*a){ Query q={.op=HASH,.a=*a}; query(h,&q);return q.v; }
static size_t copy_code(H*h,const A*a,size_t off,uint8_t*p,size_t n){
 if(!h->failed && h->hint_state==2 && off==0 && n==23 && memcmp(&h->hint_addr,a,sizeof(A))==0){
  memcpy(p,h->hint_code23,23);
  return 23;
 }
 Query q={.op=COPY,.a=*a,.n=off,.data=p,.len=n}; query(h,&q);return q.n;
}
static bool destroy(H*h,const A*a,const A*b){ h->hint_state=0; invalidate_warm_hints(h->ts); Query q={.op=DESTROY,.a=*a,.b=*b}; query(h,&q);return q.n; }
static void free_output(const Res*r){free((void*)r->output_data);}
static void record_warm_entry(HostThread *ts,const A *a,size_t len,const uint8_t *code23,uint8_t state){
 for(int i=0;i<ts->warm.count;i++){
  if(memcmp(&ts->warm.addrs[i],a,sizeof(A))==0){
   if(state!=0){
    ts->warm.lens[i]=len;
    ts->warm.states[i]=state;
    if(state==2 && code23)memcpy(ts->warm.code23[i],code23,23);
   }
   return;
  }
 }
 if(ts->warm.count<HOST_WARM_CACHE){
  int idx=ts->warm.count++;
  ts->warm.addrs[idx]=*a;
  ts->warm.lens[idx]=len;
  ts->warm.states[idx]=state;
  if(state==2 && code23)memcpy(ts->warm.code23[idx],code23,23);
 }
}
static Res run_direct_exec(H *h,int32_t depth,int64_t gas,const uint8_t *input_data,size_t input_size,uint8_t *child_code,size_t child_code_len,int child_code_heap,int child_code_pinned,int has_code_hash,W code_hash,A fetch_addr,uint8_t direct_static,A direct_sender,A direct_recipient,A direct_code_addr,W direct_value,size_t saved_code_used){
 HostThread *ts=h->ts;
 if(!child_code_heap && !child_code_pinned && child_code!=NULL)ts->code_used=saved_code_used+child_code_len;
 int saved_warm=ts->warm.count;
 H ch;
 ch.id=h->id;
 ch.tx=h->tx;
 ch.tx_loaded=h->tx_loaded;
 ch.ts=ts;
 ch.rev=h->rev;
 ch.failed=0;
 ch.allow_direct=1;
 ch.allow_logs=h->allow_logs;
 ch.is_static=direct_static!=0;
 ch.hint_state=0;
 Msg cmsg={
  .kind=EVMC_CALL,
  .flags=direct_static ? EVMC_STATIC : 0,
  .depth=depth,
  .gas=gas,
  .recipient=direct_recipient,
  .sender=direct_sender,
  .input_data=input_data,
  .input_size=input_size,
  .value=direct_value,
  .create2_salt=(W){0},
  .code_address=direct_code_addr,
  .code=NULL,
  .code_size=0,
 };
 Res cres;
 if(exec_into_hashed && has_code_hash){
  uint8_t miss=0;
  cres=exec_into_hashed(ts->vm,&callbacks,&ch,h->rev,&cmsg,child_code,child_code_len,&code_hash,h->call_out,HOST_INLINE_OUT,&miss);
#ifdef GUILLOTINE_HASH_AUDIT
  if(!child_code && child_code_len>0 && !miss && cres.status_code==EVMC_SUCCESS)
   fputs("hashed omitted-code hit\n",stderr);
#endif
  if(__builtin_expect(miss!=0 && child_code==NULL && child_code_len>0,0)){
   uint8_t *buf=NULL;
   int buf_heap=0;
   if(!ts->code_buf)ts->code_buf=(uint8_t*)malloc(HOST_CODE_BUF_CAP);
   if(ts->code_buf && saved_code_used+child_code_len<=HOST_CODE_BUF_CAP){
    buf=ts->code_buf+saved_code_used;
    ts->code_used=saved_code_used+child_code_len;
   } else {
    buf=(uint8_t*)malloc(child_code_len);
    buf_heap=1;
   }
   if(!buf){
    ch.failed=1;
    cres=(Res){.status_code=-1};
   } else {
    size_t got=copy_code(h,&fetch_addr,0,buf,child_code_len);
    if(h->failed || got!=child_code_len){
     ch.failed=1;
     cres=(Res){.status_code=-1};
    } else {
     miss=0;
     cres=exec_into_hashed(ts->vm,&callbacks,&ch,h->rev,&cmsg,buf,child_code_len,&code_hash,h->call_out,HOST_INLINE_OUT,&miss);
    }
#ifdef GUILLOTINE_HASH_AUDIT
    if(!miss && cres.status_code==EVMC_SUCCESS)
     fputs("hashed cold retry succeeded\n",stderr);
#endif
    if(buf_heap)free(buf);
    else ts->code_used=saved_code_used;
   }
  }
 } else {
  cres=exec_into
   ? exec_into(ts->vm,&callbacks,&ch,h->rev,&cmsg,child_code,child_code_len,h->call_out,HOST_INLINE_OUT)
   : ts->vm->execute(ts->vm,&callbacks,&ch,h->rev,&cmsg,child_code,child_code_len);
 }
 if(child_code_heap)free(child_code);
 else if(!child_code_pinned && child_code!=NULL)ts->code_used=saved_code_used;
 if(ch.failed){
  ts->wb.count=0;
  ts->wb.pre_commits=0;
  ts->commits=0;
  ts->logs.count=0;
  ts->logs.data_used=0;
  ts->warm.count=saved_warm;
  h->failed=1;
  if(cres.release)cres.release(&cres);
  return (Res){.status_code=-1};
 }
 if(cres.status_code<0 || cres.status_code>17 || cres.status_code==15 || cres.status_code==16 ||
    (cres.output_size!=0 && cres.output_data==NULL) ||
    cres.gas_left<0 || cres.gas_left>gas ||
    (cres.status_code!=0 && cres.gas_refund!=0) ||
    (cres.status_code!=0 && cres.status_code!=2 && (cres.gas_left!=0 || cres.output_size!=0))){
  ts->wb.count=0;
  ts->wb.pre_commits=0;
  ts->commits=0;
  ts->logs.count=0;
  ts->logs.data_used=0;
  ts->warm.count=saved_warm;
  h->failed=1;
  if(cres.release)cres.release(&cres);
  goDirectInvalid(h->id,(int)cres.status_code,cres.gas_left);
  return (Res){.status_code=-1};
 }
 if(cres.status_code==EVMC_SUCCESS){
  ts->commits++;
  return cres;
 }
 int inner_commits=ts->wb.pre_commits+ts->commits;
 ts->wb.count=0;
 ts->wb.pre_commits=0;
 ts->commits=0;
 ts->logs.count=0;
 ts->logs.data_used=0;
 ts->warm.count=saved_warm;
 if(!goDirectRevert(h->id,inner_commits)){
  h->failed=1;
  if(cres.release)cres.release(&cres);
  return (Res){.status_code=-1};
 }
 if(cres.status_code!=EVMC_REVERT){
  if(cres.release)cres.release(&cres);
  cres=(Res){.status_code=EVMC_FAILURE,.gas_left=0,.gas_refund=0};
 }
 return cres;
}
static Res run_direct_child(H *h,int32_t depth,int64_t gas,const uint8_t *input_data,size_t input_size,Query *q,size_t saved_code_used){
 return run_direct_exec(h,depth,gas,input_data,input_size,q->code_dst,q->direct_code_len,q->code_heap,q->code_pinned,q->direct_has_hash,q->direct_code_hash,q->direct_fetch_addr,q->direct_static,q->direct_sender,q->direct_recipient,q->direct_code_addr,q->direct_value,saved_code_used);
}
static Res run_direct_create(H *h,const Msg *m,Query *q){
 HostThread *ts=h->ts;
 int saved_warm=ts->warm.count;
 H ch;
 ch.id=h->id;
 ch.tx=h->tx;
 ch.tx_loaded=h->tx_loaded;
 ch.ts=ts;
 ch.rev=h->rev;
 ch.failed=0;
 ch.allow_direct=1;
 ch.allow_logs=h->allow_logs;
 ch.is_static=0;
 ch.hint_state=0;
 Msg cmsg={
  .kind=EVMC_CALL,
  .flags=0,
  .depth=m->depth,
  .gas=m->gas,
  .recipient=q->direct_recipient,
  .sender=q->direct_sender,
  .input_data=NULL,
  .input_size=0,
  .value=q->direct_value,
  .create2_salt=(W){0},
  .code_address=q->direct_code_addr,
  .code=NULL,
  .code_size=0,
 };
 Res cres=exec_into
  ? exec_into(ts->vm,&callbacks,&ch,h->rev,&cmsg,m->input_data,m->input_size,h->call_out,HOST_INLINE_OUT)
  : ts->vm->execute(ts->vm,&callbacks,&ch,h->rev,&cmsg,m->input_data,m->input_size);
 if(ch.failed){
  ts->wb.count=0;
  ts->wb.pre_commits=0;
  ts->commits=0;
  ts->logs.count=0;
  ts->logs.data_used=0;
  ts->warm.count=saved_warm;
  invalidate_warm_hints(ts);
  h->failed=1;
  if(cres.release)cres.release(&cres);
  return (Res){.status_code=-1};
 }
 if(cres.status_code<0 || cres.status_code>17 || cres.status_code==15 || cres.status_code==16 ||
    (cres.output_size!=0 && cres.output_data==NULL) ||
    cres.gas_left<0 || cres.gas_left>m->gas ||
    (cres.status_code!=0 && cres.gas_refund!=0) ||
    (cres.status_code!=0 && cres.status_code!=2 && (cres.gas_left!=0 || cres.output_size!=0))){
  ts->wb.count=0;
  ts->wb.pre_commits=0;
  ts->commits=0;
  ts->logs.count=0;
  ts->logs.data_used=0;
  ts->warm.count=saved_warm;
  invalidate_warm_hints(ts);
  h->failed=1;
  if(cres.release)cres.release(&cres);
  goDirectInvalid(h->id,(int)cres.status_code,cres.gas_left);
  return (Res){.status_code=-1};
 }
 if(cres.status_code==EVMC_SUCCESS){
  uint64_t dep_gas=(uint64_t)cres.output_size*200u;
  if(cres.output_size<=24576u &&
     !(cres.output_size>=1u && cres.output_data[0]==0xef) &&
     dep_gas<=(uint64_t)cres.gas_left){
   cres.gas_left-=(int64_t)dep_gas;
   if(__builtin_expect(ts->logs.count>0,0)){
    if(!flush_logs_c(h)){
     ts->wb.count=0;
     ts->wb.pre_commits=0;
     ts->commits=0;
     ts->warm.count=saved_warm;
     invalidate_warm_hints(ts);
     if(cres.release)cres.release(&cres);
     return (Res){.status_code=-1};
    }
   }
   int wc=ts->wb.count;
   int pre=ts->wb.pre_commits;
   int pc=ts->commits;
   uint8_t *waddr=NULL,*wdata=NULL;
   if(wc>0){
    waddr=ts->wb.addr.bytes;
    wdata=ts->wb.buf;
    ts->wb.count=0;
   }
   if(pre>0)ts->wb.pre_commits=0;
   if(pc>0)ts->commits=0;
   int ok=goDirectCreateCommit(h->id,waddr,wdata,wc,pre,pc,(uint8_t*)cres.output_data,cres.output_size);
   invalidate_warm_hints(ts);
   if(cres.release)cres.release(&cres);
   if(!ok){
    h->failed=1;
    return (Res){.status_code=-1};
   }
   cres.output_data=NULL;
   cres.output_size=0;
   cres.release=NULL;
   cres.create_address=q->direct_recipient;
   return cres;
  }
  cres.status_code=EVMC_FAILURE;
 }
 int inner_commits=ts->wb.pre_commits+ts->commits;
 ts->wb.count=0;
 ts->wb.pre_commits=0;
 ts->commits=0;
 ts->logs.count=0;
 ts->logs.data_used=0;
 ts->warm.count=saved_warm;
 invalidate_warm_hints(ts);
 if(!goDirectRevert(h->id,inner_commits)){
  h->failed=1;
  if(cres.release)cres.release(&cres);
  return (Res){.status_code=-1};
 }
 if(cres.status_code!=EVMC_REVERT){
  if(cres.release)cres.release(&cres);
  cres=(Res){.status_code=EVMC_FAILURE,.gas_left=0,.gas_refund=0};
 }
 return cres;
}
static Res call(H*h,const Msg*m){
 h->hint_state=0;
 if(h->failed)return (Res){.status_code=-1};
 int is_create = (m->kind==EVMC_CREATE || m->kind==EVMC_CREATE2);
 int try_direct = h->allow_direct &&
                  (m->kind==EVMC_CALL || m->kind==EVMC_DELEGATECALL || m->kind==EVMC_CALLCODE ||
                   (is_create && !h->is_static && m->input_size>0 && m->input_data!=NULL)) &&
                  (tls_stack.on_deep || !needs_deep_stack(m->depth));
 Query q={.op=CALL,.msg=m,.call_out=h->call_out,.call_out_cap=HOST_INLINE_OUT,.has_hashed_exec=(exec_into_hashed!=NULL)};
 HostThread *ts=h->ts;
 size_t saved_code_used=0;
 if(try_direct){
  q.try_direct=1;
  if(!is_create){
   if(!ts->code_buf)ts->code_buf=(uint8_t*)malloc(HOST_CODE_BUF_CAP);
   saved_code_used=ts->code_used;
   if(ts->code_buf && ts->code_used<HOST_CODE_BUF_CAP){
    q.code_dst=ts->code_buf+ts->code_used;
    q.code_cap=HOST_CODE_BUF_CAP-ts->code_used;
   }
  }
 }
 query(h,&q);
 if(!q.direct_ready){
  invalidate_warm_hints(ts);
  if(q.call_out_inline){
   q.result.output_data=h->call_out;
   q.result.release=NULL;
  } else if(q.result.output_data){
   q.result.release=free_output;
  }
  return q.result;
 }
 if(is_create)return run_direct_create(h,m,&q);
 return run_direct_child(h,m->depth,m->gas,m->input_data,m->input_size,&q,saved_code_used);
}
static Tx context(H*h){
 if(!*h->tx_loaded){
  TxVal tv;
  Query q={.op=TXCTX,.tx_out=&tv};
  query(h,&q);
  if(h->failed)return (Tx){0};
  h->tx->price=tv.price;
  h->tx->origin=tv.origin;
  h->tx->miner=tv.miner;
  h->tx->number=tv.number;
  h->tx->time=tv.time;
  h->tx->limit=tv.limit;
  h->tx->random=tv.random;
  h->tx->chain=tv.chain;
  h->tx->base=tv.base;
  h->tx->blob=tv.blob;
  *h->tx_loaded=1;
 }
 return *h->tx;
}
static W blockhash(H*h,int64_t n){ Query q={.op=BLOCKHASH,.n=n}; query(h,&q);return q.v; }
static void emit(H*h,const A*a,const uint8_t*d,size_t n,const W*t,size_t l){
 if(h->failed || h->is_static || l>4 || (n>0 && d==NULL) || (l>0 && t==NULL)){
  h->failed=1;
  return;
 }
 if(h->allow_logs && n<=HOST_LOG_DATA_CAP){
  HostThread *ts=h->ts;
  if(ts->logs.count>=HOST_LOG_INLINE || ts->logs.data_used+n>HOST_LOG_DATA_CAP){
   if(!flush_logs_c(h))return;
  }
  LogRec *rec=&ts->logs.recs[ts->logs.count++];
  rec->addr=*a;
  rec->data_off=(uint32_t)ts->logs.data_used;
  rec->data_len=(uint32_t)n;
  rec->topic_count=(uint8_t)l;
  rec->_pad[0]=rec->_pad[1]=rec->_pad[2]=0;
  for(size_t i=0;i<l;i++)rec->topics[i]=t[i];
  if(n>0){
   memcpy(ts->logs.data+ts->logs.data_used,d,n);
   ts->logs.data_used+=n;
  }
  return;
 }
 if(!flush_logs_c(h))return;
 Query q={.op=LOG,.a=*a,.data=(uint8_t*)d,.len=n,.topics=(W*)t,.n=l};
 query(h,&q);
}
static int warm(H*h,const A*a){
 if(h->failed)return 0;
 HostThread *ts=h->ts;
 if(h->allow_direct){
  for(int i=0;i<ts->warm.count;i++){
   if(memcmp(&ts->warm.addrs[i],a,sizeof(A))==0){
    if(ts->warm.states[i]!=0){
     h->hint_addr=*a;
     h->hint_len=ts->warm.lens[i];
     h->hint_state=ts->warm.states[i];
     if(ts->warm.states[i]==2)memcpy(h->hint_code23,ts->warm.code23[i],23);
    } else {
     h->hint_state=0;
    }
    return 1;
   }
  }
 }
 Query q={.op=WARM,.a=*a};
 query(h,&q);
 if(!h->failed){
  if(q.hint_state!=0){
   h->hint_addr=*a;
   h->hint_len=q.hint_len;
   h->hint_state=q.hint_state;
   if(q.hint_state==2)memcpy(h->hint_code23,q.hint_code23,23);
  } else {
   h->hint_state=0;
  }
  if(h->allow_direct && ts->warm.count<HOST_WARM_CACHE){
   int idx=ts->warm.count++;
   ts->warm.addrs[idx]=*a;
   ts->warm.lens[idx]=q.hint_len;
   ts->warm.states[idx]=q.hint_state;
   if(q.hint_state==2)memcpy(ts->warm.code23[idx],q.hint_code23,23);
  }
 } else {
  h->hint_state=0;
 }
 return q.n;
}
static int slot(H*h,const A*a,const W*k){ Query q={.op=SLOT,.a=*a,.k=*k}; query(h,&q);return q.n; }
static W tload(H*h,const A*a,const W*k){ Query q={.op=TLOAD,.a=*a,.k=*k}; query(h,&q);return q.v; }
static void tstore(H*h,const A*a,const W*k,const W*v){ Query q={.op=TSTORE,.a=*a,.k=*k,.v=*v}; query(h,&q); }
static Res fast_call(H *h,guillotine_fast_call_req_v1 *req){
 if(h->failed)return (Res){.status_code=-1};
 if(!h->allow_direct){
  uint64_t extra=0;
  if(!warm(h,&req->code_address))extra=req->cold_surcharge;
  if(h->failed)return (Res){.status_code=-1};
  A eff_code=req->code_address;
  uint32_t flags=req->flags;
  if(req->prague_delegation){
   if(size(h,&req->code_address)==23){
    uint8_t buf[23];
    if(copy_code(h,&req->code_address,0,buf,23)==23 && buf[0]==0xef && buf[1]==0x01 && buf[2]==0x00){
     A del;
     memcpy(del.bytes,buf+3,20);
     uint64_t dcost=warm(h,&del) ? req->warm_delegate_cost : req->cold_delegate_cost;
     extra=(extra > UINT64_MAX - dcost) ? UINT64_MAX : extra + dcost;
     if(memcmp(del.bytes,eff_code.bytes,20)!=0){
      flags|=2u;
      eff_code=del;
     }
    }
   }
   if(h->failed)return (Res){.status_code=-1};
  }
  if(extra > req->available_gas){
   req->extra_gas=extra;
   req->oog=1;
   return (Res){.status_code=EVMC_OUT_OF_GAS};
  }
  uint64_t rem=req->available_gas - extra;
  uint64_t max_fwd=rem - rem/64;
  uint64_t fwd=req->requested_gas < max_fwd ? req->requested_gas : max_fwd;
  req->extra_gas=extra;
  req->forwarded_gas=fwd;
  req->oog=0;
  Msg m={
   .kind=req->kind,
   .flags=flags,
   .depth=req->depth,
   .gas=(int64_t)fwd,
   .recipient=req->recipient,
   .sender=req->sender,
   .input_data=req->input_data,
   .input_size=req->input_size,
   .value=req->value,
   .create2_salt=(W){0},
   .code_address=eff_code,
   .code=NULL,
   .code_size=0,
  };
  return call(h,&m);
 }
 HostThread *ts=h->ts;
 h->hint_state=0;
 for(int i=0;i<ts->warm.count;i++){
  if(memcmp(&ts->warm.addrs[i],&req->code_address,sizeof(A))==0){
   if(ts->warm.states[i]==1 || !req->prague_delegation){
    uint64_t rem=req->available_gas;
    uint64_t max_fwd=rem - rem/64;
    uint64_t fwd=req->requested_gas < max_fwd ? req->requested_gas : max_fwd;
    req->extra_gas=0;
    req->forwarded_gas=fwd;
    req->oog=0;
    Msg m={
     .kind=req->kind,
     .flags=req->flags,
     .depth=req->depth,
     .gas=(int64_t)fwd,
     .recipient=req->recipient,
     .sender=req->sender,
     .input_data=req->input_data,
     .input_size=req->input_size,
     .value=req->value,
     .create2_salt=(W){0},
     .code_address=req->code_address,
     .code=NULL,
     .code_size=0,
    };
    return call(h,&m);
   }
   break;
  }
 }
 int try_direct=(req->kind==EVMC_CALL || req->kind==EVMC_DELEGATECALL || req->kind==EVMC_CALLCODE) &&
                (tls_stack.on_deep || !needs_deep_stack(req->depth));
 FastCallCtx fc;
 fc.pre_commits=0;
 fc.wb_count=0;
 fc.pending_commits=0;
 fc.log_count=0;
 if(ts->wb.pre_commits>0){
  fc.pre_commits=ts->wb.pre_commits;
  ts->wb.pre_commits=0;
 }
 if(ts->wb.count>0){
  fc.wb_addr=ts->wb.addr;
  fc.wb_data=ts->wb.buf;
  fc.wb_count=ts->wb.count;
  ts->wb.count=0;
 }
 if(ts->commits>0){
  fc.pending_commits=ts->commits;
  ts->commits=0;
 }
 if(ts->logs.count>0){
  fc.log_recs=ts->logs.recs;
  fc.log_count=ts->logs.count;
  fc.log_data=ts->logs.data_used?ts->logs.data:NULL;
  fc.log_data_len=ts->logs.data_used;
  ts->logs.count=0;
  ts->logs.data_used=0;
 }
 fc.try_direct=(uint8_t)try_direct;
 fc.direct_ready=0;
 fc.direct_static=0;
 fc.code_heap=0;
 fc.code_pinned=0;
 fc.direct_has_hash=0;
 fc.has_hashed_exec=(exec_into_hashed!=NULL);
 fc.wb_failed=0;
 fc.fc_has_delegate=0;
 fc.fc_empty_ok=0;
 fc.hint_state=0;
 fc.call_out=h->call_out;
 fc.call_out_cap=HOST_INLINE_OUT;
 fc.call_out_inline=0;
 fc.code_dst=NULL;
 fc.code_cap=0;
 size_t saved_code_used=0;
 if(try_direct){
  if(!ts->code_buf)ts->code_buf=(uint8_t*)malloc(HOST_CODE_BUF_CAP);
  saved_code_used=ts->code_used;
  if(ts->code_buf && ts->code_used<HOST_CODE_BUF_CAP){
   fc.code_dst=ts->code_buf+ts->code_used;
   fc.code_cap=HOST_CODE_BUF_CAP-ts->code_used;
  }
 }
 goFastCall(h->id,req,&fc);
 if(fc.wb_failed)h->failed=1;
 if(h->failed)return (Res){.status_code=-1};
 if(req->oog)return (Res){.status_code=EVMC_OUT_OF_GAS};
 record_warm_entry(ts,&req->code_address,fc.hint_len,fc.hint_state==2 ? fc.hint_code23 : NULL,fc.hint_state);
 if(fc.fc_has_delegate){
  record_warm_entry(ts,&fc.fc_delegate_addr,0,NULL,0);
 }
 if(!fc.direct_ready){
  if(!fc.fc_empty_ok)invalidate_warm_hints(ts);
  if(fc.call_out_inline){
   fc.result.output_data=h->call_out;
   fc.result.release=NULL;
  } else if(fc.result.output_data){
   fc.result.release=free_output;
  }
  return fc.result;
 }
 return run_direct_exec(h,req->depth,(int64_t)req->forwarded_gas,req->input_data,req->input_size,fc.code_dst,fc.direct_code_len,fc.code_heap,fc.code_pinned,fc.direct_has_hash,fc.direct_code_hash,fc.direct_fetch_addr,fc.direct_static,fc.direct_sender,fc.direct_recipient,fc.direct_code_addr,fc.direct_value,saved_code_used);
}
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
static int host_inited;
static pthread_key_t key;
static _Thread_local HostThread *tls_ts;
static struct evmc_vm *(*factory)(void);
static int osaka_only;
static int env_deep_depth=HOST_MAX_INLINE_DEPTH;
static int deep_depth_override;
static void drop(void *p){
 tls_ts=NULL;
 HostThread *ts=p;
 if(!ts)return;
 if(ts->vm)ts->vm->destroy(ts->vm);
 free(ts->code_buf);
 free(ts);
}
static void init_host(void){
 const char *path=getenv("GUILLOTINE_EVMC_LIB");
 if(!path||!*path)abort();
 const char *strict=getenv("GUILLOTINE_OSAKA_ONLY");
 if(strict && !strcmp(strict,"1"))osaka_only=1;
 const char *dd=getenv("GUILLOTINE_DEEP_DEPTH");
 if(dd && *dd){
  char *end=NULL;
  long v=strtol(dd,&end,10);
  if(!end||*end!='\0'||v<1||v>HOST_MAX_INLINE_DEPTH)abort();
  env_deep_depth=(int)v;
 }
 void *lib=dlopen(path,RTLD_LOCAL|RTLD_NOW);
 if(lib){
  approved_dso=lib;
  wb_bind=dlsym(lib,"guillotine_evmc_writeback_v1");
  wb_stats=dlsym(lib,"guillotine_evmc_writeback_stats_v1");
  exec_into=dlsym(lib,"guillotine_evmc_execute_into_v1");
  exec_into_hashed=dlsym(lib,"guillotine_evmc_execute_into_hashed_v1");
  fc_bind=dlsym(lib,"guillotine_evmc_fast_call_v1");
 }
 if(!wb_bind||!wb_stats||!lib||!(factory=dlsym(lib,"evmc_create_guillotine"))||pthread_key_create(&key,drop))abort();
 __atomic_store_n(&host_inited,1,__ATOMIC_RELEASE);
}
static Res invoke(uintptr_t id,ExecArg *arg,uint8_t *code,size_t len,uint8_t *input,size_t n,W *hashes,int rev){
 if(osaka_only ? (rev!=14) : (rev<12||rev>14))abort();
 HostThread *ts=tls_ts;
 if(__builtin_expect(!ts,0)){
  const char *jit=getenv("BENCH_JIT");
  if(!jit)jit="1";
  if(strcmp(jit,"0")&&strcmp(jit,"1"))abort();
  struct evmc_vm *vm=factory();
  const char *fusion=getenv("FUSION");
  if(!vm||vm->abi_version!=12||!vm->set_option||vm->set_option(vm,"keccak_cache","1")||vm->set_option(vm,"fusion",fusion?fusion:"1")||
    vm->set_option(vm,"cold_tier0","1")||vm->set_option(vm,"jit",jit)||vm->set_option(vm,"host_journal","1"))abort();
  register_wb(vm);
  if(!check_guillotine_worker(approved_dso,vm))abort();
  ts=(HostThread*)calloc(1,sizeof(HostThread));
  if(!ts||pthread_setspecific(key,ts))abort();
  ts->vm=vm;
  tls_ts=ts;
 }
 Tx root_tx;
 int root_tx_loaded=0;
 if(!arg->lazy_tx){
  root_tx=(Tx){
   .price=arg->tx.price,
   .origin=arg->tx.origin,
   .miner=arg->tx.miner,
   .number=arg->tx.number,
   .time=arg->tx.time,
   .limit=arg->tx.limit,
   .random=arg->tx.random,
   .chain=arg->tx.chain,
   .base=arg->tx.base,
   .blob=arg->tx.blob,
   .hashes=hashes,
   .count=arg->tx.count,
   .initcodes=NULL,
   .n=0,
  };
  root_tx_loaded=1;
 } else {
  root_tx.hashes=hashes;
  root_tx.count=arg->hash_count;
  root_tx.initcodes=NULL;
  root_tx.n=0;
 }
 H h;
 h.id=id;
 h.tx=&root_tx;
 h.tx_loaded=&root_tx_loaded;
 h.ts=ts;
 h.rev=rev;
 h.failed=0;
 h.allow_direct=arg->allow_direct;
 h.allow_logs=arg->allow_logs;
 h.is_static=(arg->msg.flags&EVMC_STATIC)!=0;
 h.hint_state=0;
 ts->wb.count=0;
 ts->wb.pre_commits=0;
 ts->commits=0;
 ts->logs.count=0;
 ts->logs.data_used=0;
 int top_invoke=(ts->invoke_depth==0);
 ts->invoke_depth++;
 if(top_invoke)ts->warm.count=0;
 int saved_warm=ts->warm.count;
 Msg msg={
  .kind=(enum evmc_call_kind)arg->msg.kind,
  .flags=arg->msg.flags,
  .depth=arg->msg.depth,
  .gas=arg->msg.gas,
  .recipient=arg->msg.recipient,
  .sender=arg->msg.sender,
  .input_data=input,
  .input_size=n,
  .value=arg->msg.value,
  .create2_salt=arg->msg.salt,
  .code_address=arg->msg.code_address,
  .code=NULL,
  .code_size=0,
 };
 int no_inline=arg->no_inline;
 Res result;
 if(exec_into_hashed && arg->has_code_hash){
  result=exec_into_hashed(ts->vm,&callbacks,&h,rev,&msg,code,len,&arg->code_hash,no_inline?NULL:arg->out,no_inline?0:HOST_INLINE_OUT,NULL);
 } else if(!no_inline && exec_into){
  result=exec_into(ts->vm,&callbacks,&h,rev,&msg,code,len,arg->out,HOST_INLINE_OUT);
 } else {
  result=ts->vm->execute(ts->vm,&callbacks,&h,rev,&msg,code,len);
 }
 arg->wb_count=0;
 arg->log_count=0;
 arg->log_data_len=0;
 arg->pre_commits=0;
 arg->pending_commits=0;
 if(h.failed){
  ts->wb.count=0;
  ts->wb.pre_commits=0;
  ts->commits=0;
  ts->logs.count=0;
  ts->logs.data_used=0;
  if(result.release)result.release(&result);
  arg->copied=0;
  result=(Res){.status_code=-1};
  goto done;
 }
 int can_inline_out=!no_inline && result.output_size>0 && result.output_size<=HOST_INLINE_OUT && result.output_data!=NULL;
 size_t cur_used=can_inline_out ? ((result.output_size+7u)&~(size_t)7u) : 0;
 if(result.status_code!=EVMC_SUCCESS){
  int pc=ts->wb.pre_commits+ts->commits;
  ts->wb.count=0;
  ts->wb.pre_commits=0;
  ts->commits=0;
  ts->logs.count=0;
  ts->logs.data_used=0;
  arg->pending_commits=pc;
 } else if(__builtin_expect((ts->wb.count | ts->wb.pre_commits | ts->commits | ts->logs.count)!=0,0)){
  if(ts->wb.count>0){
   size_t wb_bytes=(size_t)ts->wb.count*HOST_WB_REC;
   if(!no_inline && cur_used+wb_bytes<=HOST_INLINE_OUT){
    arg->wb_addr=ts->wb.addr;
    arg->wb_off=(uint16_t)cur_used;
    memcpy(arg->out+cur_used,ts->wb.buf,wb_bytes);
    arg->wb_count=(uint8_t)ts->wb.count;
    arg->pre_commits=ts->wb.pre_commits;
    arg->pending_commits=ts->commits;
    cur_used+=wb_bytes;
    ts->wb.count=0;
    ts->wb.pre_commits=0;
    ts->commits=0;
   } else if(!flush_wb_c(&h)){
    ts->logs.count=0;
    ts->logs.data_used=0;
    if(result.release)result.release(&result);
    arg->copied=0;
    result=(Res){.status_code=-1};
    goto done;
   }
  } else if(ts->wb.pre_commits>0 || ts->commits>0){
   arg->pending_commits=ts->wb.pre_commits+ts->commits;
   ts->wb.pre_commits=0;
   ts->commits=0;
  }
  if(ts->logs.count>0){
   size_t log_hdr_bytes=(size_t)ts->logs.count*sizeof(LogRec);
   size_t log_tot=log_hdr_bytes+ts->logs.data_used;
   size_t log_off=(cur_used+7u)&~(size_t)7u;
   if(!no_inline && log_off+log_tot<=HOST_INLINE_OUT){
    arg->log_off=(uint16_t)log_off;
    arg->log_count=(uint8_t)ts->logs.count;
    arg->log_data_len=(uint16_t)ts->logs.data_used;
    memcpy(arg->out+log_off,ts->logs.recs,log_hdr_bytes);
    if(ts->logs.data_used>0)memcpy(arg->out+log_off+log_hdr_bytes,ts->logs.data,ts->logs.data_used);
    ts->logs.count=0;
    ts->logs.data_used=0;
   } else if(!flush_logs_c(&h)){
    if(result.release)result.release(&result);
    arg->copied=0;
    result=(Res){.status_code=-1};
    goto done;
   }
  }
 }
 if(can_inline_out){
  if(result.output_data!=arg->out){
   memcpy(arg->out,result.output_data,result.output_size);
   if(result.release)result.release(&result);
  }
  result.output_data=NULL;
  result.release=NULL;
  arg->copied=1;
 } else {
  arg->copied=0;
 }
done:
 ts->invoke_depth--;
 if(top_invoke)ts->warm.count=0;
 else if(h.failed || result.status_code!=EVMC_SUCCESS)ts->warm.count=saved_warm;
 return result;
}
void release_host(Res*r){if(r->release)r->release(r);}

// The Go entry point locks this foreign thread for its lifetime. All
// jobs and results cross synchronized Go channels, never an async C pointer.
extern void goDeepWorker(uintptr_t);
#define HOST_MIN_NATIVE_STACK (1536u*1024u)
#define HOST_STACK_HEADROOM (1024u*1024u)

void set_deep_depth_for_test(int d){
 if(d<0||d>HOST_MAX_INLINE_DEPTH)abort();
 __atomic_store_n(&deep_depth_override,d,__ATOMIC_RELEASE);
}

static void init_tls_stack(uintptr_t sp){
 uintptr_t lo=0,hi=0;
 size_t sz=0;
#if defined(__APPLE__)
 pthread_t self=pthread_self();
 void *top=pthread_get_stackaddr_np(self);
 sz=pthread_get_stacksize_np(self);
 hi=(uintptr_t)top;
 if(top && sz>=HOST_MIN_NATIVE_STACK && sz<=hi){
  lo=hi-sz;
 }
#elif defined(__linux__)
 pthread_attr_t attr;
 if(pthread_getattr_np(pthread_self(),&attr)==0){
  void *addr=NULL;
  size_t guard=0;
  int rc=pthread_attr_getstack(&attr,&addr,&sz);
  int grc=pthread_attr_getguardsize(&attr,&guard);
  pthread_attr_destroy(&attr);
  if(rc==0 && grc==0 && addr!=NULL && sz>=HOST_MIN_NATIVE_STACK && guard<sz && (sz-guard)>=HOST_MIN_NATIVE_STACK){
   lo=(uintptr_t)addr+guard;
   hi=(uintptr_t)addr+sz;
  }
 }
#endif
 if(lo!=0 && hi>lo && sp>lo && sp<hi){
  tls_stack.lo=lo;
  tls_stack.hi=hi;
  tls_stack.state=1;
 } else {
  tls_stack.state=-1;
 }
}

static int needs_deep_stack(int depth){
 if(depth<=0)return 0;
 int limit=__atomic_load_n(&deep_depth_override,__ATOMIC_ACQUIRE);
 if(limit<=0)limit=env_deep_depth;
 if(depth>=limit)return 1;
 if(depth<3)return 0;
 volatile char probe=0;
 uintptr_t sp=(uintptr_t)&probe;
 if(tls_stack.state==0)init_tls_stack(sp);
 if(tls_stack.state!=1)return 1;
 if(sp<=tls_stack.lo || sp>=tls_stack.hi)return 1;
 if((sp-tls_stack.lo)<HOST_STACK_HEADROOM)return 1;
 return 0;
}

static void *deep(void *opaque){
 tls_stack.on_deep=1;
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
 if(__builtin_expect(!__atomic_load_n(&host_inited,__ATOMIC_ACQUIRE),0))pthread_once(&once,init_host);
 if(!tls_stack.on_deep && needs_deep_stack(arg->msg.depth)){
  arg->copied=0;
  arg->wb_count=0;
  arg->pending_commits=0;
  return (Res){.status_code=EVMC_NEED_DEEP_STACK};
 }
 return invoke(id,arg,code,len,input,n,hashes,rev);
}
