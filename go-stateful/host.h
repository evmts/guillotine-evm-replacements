#include "evmc_guillotine.h"
#include <stdlib.h>
#define HOST_INLINE_OUT 512
#define HOST_WB_INLINE 8
#define HOST_WB_REC 96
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
// Pointer-free value copies for Go->C crossing so cgoCheckPointer skips recursive scans.
typedef struct {
 W price; A origin,miner; int64_t number,time,limit; W random,chain,base,blob;
 size_t count;
} TxVal;
typedef struct {
 int32_t kind;
 uint32_t flags;
 int32_t depth;
 int64_t gas;
 A recipient, sender, code_address;
 W value, salt;
} MsgVal;
typedef struct {
 TxVal tx;
 MsgVal msg;
 uint8_t out[HOST_INLINE_OUT];
 A wb_addr;
 int copied;
 int no_inline;
 uint16_t wb_off;
 uint8_t wb_count;
 uint8_t allow_direct;
 int pre_commits;
 int pending_commits;
} ExecArg;
typedef struct {
 int op; A a,b; W k,v; uint64_t n; uint8_t *data; size_t len; W *topics;
 const Msg *msg; Res result;
 uint8_t *call_out; size_t call_out_cap; int call_out_inline;
 size_t hint_len;
 uint8_t hint_code23[23];
 uint8_t hint_state;
 A wb_addr;
 uint8_t *wb_data;
 int wb_count;
 uint8_t wb_failed;
 int pre_commits;
 int pending_commits;
 uint8_t try_direct;
 uint8_t direct_ready;
 uint8_t direct_static;
 uint8_t code_heap;
 uint8_t *code_dst;
 size_t code_cap;
 size_t direct_code_len;
 A direct_sender;
 A direct_recipient;
 A direct_code_addr;
 W direct_value;
} Query;
enum { EXISTS=1,GET,SET,BALANCE,SIZE,HASH,COPY,DESTROY,CALL,BLOCKHASH,LOG,WARM,SLOT,TLOAD,TSTORE };
Res execute_host(uintptr_t id,ExecArg *arg,uint8_t *code,size_t len,uint8_t *input,size_t size,W *hashes,int rev);
void release_host(Res *);
int start_deep_worker(uintptr_t);
void set_deep_depth_for_test(int);
