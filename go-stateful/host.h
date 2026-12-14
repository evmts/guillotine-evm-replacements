#include "evmc_guillotine.h"
#include <stdlib.h>
#define HOST_INLINE_OUT 512
#define EVMC_NEED_DEEP_STACK (-99)
#define HOST_MAX_INLINE_DEPTH 64
typedef evmc_address A;
typedef evmc_bytes32 W;
typedef struct evmc_message Msg;
typedef struct evmc_result Res;
typedef struct evmc_host_context H;
typedef struct {
 W price; A origin,miner; int64_t number,time,limit; W random,chain,base,blob;
 const W *hashes; size_t count; const void *initcodes; size_t n;
} Tx;
typedef struct {
 Tx tx;
 Msg msg;
 uint8_t out[HOST_INLINE_OUT];
 int copied;
 int no_inline;
} ExecArg;
typedef struct {
 int op; A a,b; W k,v; uint64_t n; uint8_t *data; size_t len; W *topics;
 const Msg *msg; Res result;
 uint8_t *call_out; size_t call_out_cap; int call_out_inline;
} Query;
enum { EXISTS=1,GET,SET,BALANCE,SIZE,HASH,COPY,DESTROY,CALL,BLOCKHASH,LOG,WARM,SLOT,TLOAD,TSTORE };
Res execute_host(uintptr_t id,ExecArg *arg,uint8_t *code,size_t len,uint8_t *input,size_t size,W *hashes,int rev);
void release_host(Res *);
int start_deep_worker(uintptr_t);
void set_deep_depth_for_test(int);
