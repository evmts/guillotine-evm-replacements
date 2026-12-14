#pragma once
// Deterministic EVMC v12.1.0 differential tests, never performance fixtures.
#include "../writeback.h"
#include "../tier2.h"
#include <evmc/loader.h>
#include <evmc/mocked_host.hpp>
#include <atomic>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <dlfcn.h>
#include <string>
#include <thread>
#include <vector>
using namespace evmc;
static std::atomic<unsigned> checks{0};
#define CHECK(expr) do {++checks; if(!(expr)){std::fprintf(stderr,"FAIL line %d: %s\n",__LINE__,#expr);std::abort();}} while(0)
static bytes hex(const std::string& s){
    bytes b;
    for(size_t i=0;i<s.size();i+=2)b.push_back(std::stoul(s.substr(i,2),nullptr,16));
    return b;
}
static const address me{0x55}, other{0x44};
static guillotine_bind_v1 bind_wb;
static decltype(&guillotine_evmc_writeback_stats_v1) wb_stats;
static decltype(&guillotine_evmc_get_stats) tier_stats;
static guillotine_wb_stats_v1 stats(VM& vm){
    guillotine_wb_stats_v1 out{};
    CHECK(wb_stats(vm.get_raw_pointer(),&out)==1);
    return out;
}
struct Chain:MockedHost {
    VM& vm;
    bytes child,grandchild;
    std::vector<bytes32> seen;
    int loads=0, batches=0, writes=0, failAt=0;
    bool rejectLoad=false, maskFatal=false;
    evmc_revision rev=EVMC_PRAGUE;
    explicit Chain(VM& v):vm(v){
        tx_context.block_timestamp=42;
        // Required transaction-entry address warmth per MockedHost::access_account.
        // No storage slot is accessed before execution.
        access_account(me);access_account(address{0x66});
    }
    Result run(const bytes& code,const evmc_message& m) {
        auto snapshot=accounts;
        auto logs=recorded_logs;
        auto destroyed=recorded_selfdestructs;
        auto access=recorded_account_accesses;
        auto r=vm.execute(*this,rev,m,code.data(),code.size());
        if(r.status_code!=EVMC_SUCCESS){
            accounts=std::move(snapshot);
            recorded_logs=std::move(logs);
            recorded_selfdestructs=std::move(destroyed);
            recorded_account_accesses=std::move(access);
        }
        return r;
    }
    Result top(const bytes& code,int64_t gas=200000,uint32_t flags=0){
        evmc_message m{};
        m.gas=gas;m.flags=flags;m.recipient=m.code_address=me;m.sender=address{0x66};
        return run(code,m);
    }
    Result call(const evmc_message& m) noexcept override {
        seen.push_back(get_storage(me,{}));
        if(m.kind==EVMC_CREATE || m.kind==EVMC_CREATE2){
            auto r=Result{EVMC_SUCCESS,m.gas,0,nullptr,0};
            r.create_address=other;
            return r;
        }
        CHECK(m.depth<=2);
        auto r=run(m.depth==1?child:grandchild,m);
        if(maskFatal && r.status_code<0)return Result{EVMC_FAILURE,0,0,nullptr,0};
        return r;
    }
    bool selfdestruct(const address& a,const address& b) noexcept override {
        seen.push_back(get_storage(a,{}));
        return MockedHost::selfdestruct(a,b);
    }
    void emit_log(const address& a,const uint8_t* d,size_t n,const bytes32 t[],size_t l) noexcept override{
        seen.push_back(get_storage(a,{}));
        MockedHost::emit_log(a,d,n,t,l);
    }
    evmc_storage_status set_storage(const address& a,const bytes32& k,const bytes32& v) noexcept override{
        ++writes;
        return MockedHost::set_storage(a,k,v);
    }
};
static Chain& host(void* ptr){
    return *Host::from_context<Chain>(static_cast<evmc_host_context*>(ptr));
}
template<class T> static T copyword(const uint8_t* p){
    T v{};std::memcpy(v.bytes,p,sizeof(v.bytes));return v;
}
static int load(void* p,const uint8_t* addr,const uint8_t* key,uint8_t* orig,uint8_t* cur){
    auto& h=host(p);
    ++h.loads;
    if(h.rejectLoad)return -1;
    auto a=copyword<address>(addr);
    auto k=copyword<bytes32>(key);
    int prior=h.access_storage(a,k);
    auto& slot=h.accounts[a].storage[k];
    std::memcpy(orig,slot.original.bytes,32);
    std::memcpy(cur,slot.current.bytes,32);
    return prior;
}
static int apply(void* p,const uint8_t* addr,const uint8_t* records,size_t n){
    auto& h=host(p);
    CHECK(n>0 && n<=64);
    ++h.batches;
    auto a=copyword<address>(addr);
    for(size_t i=0;i<n;++i){
        auto r=records+i*96;
        auto k=copyword<bytes32>(r);
        CHECK(h.get_storage(a,k)==copyword<bytes32>(r+32));
        h.set_storage(a,k,copyword<bytes32>(r+64));
        if(h.batches==h.failAt)return 0;
    }
    return 1;
}
static VM make(const char* path,int mode){
    evmc_loader_error_code err{};
    VM vm{evmc_load_and_create(path,&err)};
    CHECK(vm && err==EVMC_LOADER_SUCCESS);
    auto raw=vm.get_raw_pointer();
    CHECK(!bind_wb(raw,load,apply));
    for(auto option:{"host_journal","jit","keccak_cache","cold_tier0","fusion"})
        CHECK(vm.set_option(option,"1")==EVMC_SET_OPTION_SUCCESS);
    CHECK(stats(vm).enabled==0);
    CHECK(!bind_wb(raw,nullptr,apply));
    CHECK(stats(vm).enabled==0);
    if(mode){
        CHECK(bind_wb(raw,load,mode==2?apply:nullptr)==1);
        CHECK(!bind_wb(raw,load,apply));
        CHECK(vm.set_option("host_journal","0")==EVMC_SET_OPTION_INVALID_VALUE);
    }
    CHECK(vm.set_option("writeback",mode?"1":"0")==EVMC_SET_OPTION_SUCCESS);
    CHECK(vm.set_option("writeback_batch",mode==2?"1":"0")==EVMC_SET_OPTION_SUCCESS);
    auto s=stats(vm);
    CHECK(s.enabled==uint64_t(mode!=0)&&s.batched==uint64_t(mode==2));
    return vm;
}
static void compare(Chain& a,Chain& b,const bytes& code,int64_t gas=200000,uint32_t flags=0){
    auto r=a.top(code,gas,flags);
    auto t=b.top(code,gas,flags);
    CHECK(r.status_code==t.status_code && r.status_code>=0);
    if(r.gas_left!=t.gas_left || r.gas_refund!=t.gas_refund){
        std::fprintf(stderr,"gas=%lld/%lld refund=%lld/%lld flags=%u loads=%d writes=%d rev=%d len=%zu code=",r.gas_left,t.gas_left,r.gas_refund,t.gas_refund,flags,b.loads,b.writes,b.rev,code.size());
        for(auto x:code)std::fprintf(stderr,"%02x",x);
        std::fprintf(stderr," child=");
        for(auto x:b.child)std::fprintf(stderr,"%02x",x);
        std::fprintf(stderr,"\n");
    }
    CHECK(r.gas_left==t.gas_left && r.gas_refund==t.gas_refund);
    CHECK(r.output_size==t.output_size && (!r.output_size|| !std::memcmp(r.output_data,t.output_data,r.output_size)));
    CHECK(a.seen==b.seen && a.recorded_logs.size()==b.recorded_logs.size());
    CHECK(a.recorded_selfdestructs==b.recorded_selfdestructs);
    CHECK(a.accounts.size()==b.accounts.size());
    for(auto& [addr,account]:a.accounts){
        CHECK(b.accounts.count(addr)==1);
        auto& other_account=b.accounts.at(addr);
        CHECK(account.storage.size()==other_account.storage.size());
        CHECK(account.transient_storage==other_account.transient_storage);
        for(auto& [key,slot]:account.storage){
            const auto& z=other_account.storage.at(key);
            CHECK(slot.current==z.current && slot.original==z.original && slot.access_status==z.access_status);
        }
    }
}
static bytes pressure(unsigned n){
    bytes code;
    for(unsigned i=0;i<n;++i){
        code+=bytes{0x60,0x02,0x61,uint8_t(i>>8),uint8_t(i),0x55};
    }
    return code+hex("5f545f5260205ff3");
}
static void suite(VM& ref,VM& vm,bool batched){
    const std::string read="5f545f5260205ff3";
    for(auto rev:{EVMC_BERLIN,EVMC_LONDON,EVMC_PRAGUE,EVMC_OSAKA})
    for(unsigned orig:{0u,1u,2u})for(unsigned cur:{0u,1u,2u})for(unsigned v:{0u,1u,2u})
    for(auto warm:{EVMC_ACCESS_COLD,EVMC_ACCESS_WARM}){
        Chain a(ref),b(vm);
        a.rev=b.rev=rev;
        a.accounts[me].storage[{}]=b.accounts[me].storage[{}]=StorageValue{bytes32{cur},bytes32{orig},warm};
        compare(a,b,hex("600"+std::to_string(v)+"60005560005460005260206000f3"));
        CHECK(b.loads==1 && b.writes==(cur!=v));
        CHECK(b.get_storage(me,{})==bytes32{v});
    }
    for(auto s:{"60015f555f5f55","60015f5560025f5560035f55","60015f555f545060025f555f5450","60015f5560025f5d5f5c505f5450"}){
        Chain a(ref),b(vm);
        compare(a,b,hex(s+read));
        CHECK(b.loads==1 && b.writes<=1);
    }
    for(int gas:{2305,2306,5000,22104,22105,22106}){
        Chain a(ref),b(vm);
        compare(a,b,hex("60015f5500"),gas);
        CHECK(b.loads==(gas>2305) && b.writes==(gas>=22105));
    }
    for(uint32_t flag:{0u,1u}){
        Chain a(ref),b(vm);
        compare(a,b,hex("60015f555f5ffd"),200000,flag);
        CHECK(b.loads==int(!flag) && !b.writes && b.accounts.empty());
    }
    for(auto op:{"5f5f5f5f60445af4","5f5f5f5f5f60445af1","5f5f5f5f5f60445af2","5f5f5f5f60445afa","60095f5f5ff5","5f5f5ff0"})
    for(auto child:{"60025f5500","60025f5560036001555f5fa05f5ffd","5f545f5260205ff3","60025f5d60025f5500"})
    for(auto end:{read,std::string("5f5ffd")}){
        Chain a(ref),b(vm);
        a.child=b.child=hex(child);
        compare(a,b,hex(std::string("60015f55")+op+"505f545060015450"+end));
        const auto call_op=hex(op).back();
        const bool logs=std::strstr(child,"a0")!=nullptr && (call_op==0xf4 || call_op==0xf2 || call_op==0xf1);
        CHECK(b.seen.size()==(logs?2:1) && b.seen[0]==bytes32{1});
        if(logs)CHECK(b.seen[1]==bytes32{2});
        if(end!=read) CHECK(b.accounts.empty());
    }
    {
        // The delegate clears a slot initially nonzero, rewrites it to the
        // transaction original, then the parent makes it dirty again.
        for(auto end:{"00","5f5ffd"}){
            Chain a(ref),b(vm);
            a.accounts[me].storage[{}]=b.accounts[me].storage[{}]=StorageValue{bytes32{7}};
            a.child=b.child=hex(std::string("60075f5560025f5d60036001555f5fa0")+end);
            compare(a,b,hex("5f5f5560015f5d5f5f5f5f60445af4505f5c5f526001545060095f5560205ff3"));
            CHECK(b.get_storage(me,{})==bytes32{9});
            CHECK(b.get_transient_storage(me,{})==bytes32{end[0]=='0'?2u:1u});
        }
    }
    {
        // A static child may observe provisional storage but cannot mutate it.
        Chain a(ref),b(vm);
        a.child=b.child=hex(read);
        compare(a,b,hex("60015f5560205f5f5f60555afa5060205ff3"));
        CHECK(b.get_storage(me,{})==bytes32{1});
    }
    for(auto s:{"60015f555f5fa000","60015f556044ff"}){
        Chain a(ref),b(vm);
        compare(a,b,hex(s));
        CHECK(b.seen.size()==1 && b.seen[0]==bytes32{1});
    }
    for(auto end:{std::string("00"),std::string("5f5ffd")}){
        Chain a(ref),b(vm);
        // A writes, calls B which reenters A. A updates the same key then B may revert.
        a.child=b.child=hex("5f5f5f5f5f60555af150"+end);
        a.grandchild=b.grandchild=hex("60025f5500");
        compare(a,b,hex("60015f555f5f5f5f5f60445af150"+read));
        CHECK(b.seen.size()==2 && b.get_storage(me,{})==bytes32{end=="00"?2u:1u});
    }
    {
        Chain a(ref),b(vm);
        compare(a,b,pressure(3073),90000000);
        CHECK(b.writes==3073 && b.loads==3073 && b.batches==(batched?49:0));
        CHECK(stats(vm).peak_slots>=3073);
    }
    {
        Chain a(ref),b(vm);
        auto code=pressure(3073);
        code.back()=0xfd;
        compare(a,b,code,90000000);
        CHECK(b.loads==3073 && b.writes==0 && b.batches==0);
        CHECK(b.accounts.empty());
    }
    {
        Chain b(vm);b.rejectLoad=true;
        auto r=b.top(hex("5f5400"));
        std::fprintf(stderr,"reject load %d accounts=%zu\n",r.status_code,b.accounts.size());
        CHECK(r.status_code<0 && b.accounts.empty());
        CHECK(b.top(hex("60015f5500")).status_code<0 && b.accounts.empty());
        b.rejectLoad=false;
        b.rev=EVMC_ISTANBUL;
        CHECK(b.top(hex("00")).status_code==EVMC_REJECTED);
    }
    if(batched){
        Chain b(vm);b.failAt=2;
        CHECK(b.top(pressure(65),3000000).status_code==EVMC_INTERNAL_ERROR);
        CHECK(b.writes==65 && b.accounts.empty());
        Chain c(vm);c.failAt=1;
        CHECK(c.top(hex("60015f555f5f5f5f5f60445af100")).status_code==EVMC_INTERNAL_ERROR);
        CHECK(c.seen.empty() && c.accounts.empty());
        for(bool mask:{true,false}){
            Chain d(vm);
            d.failAt=2;
            d.maskFatal=mask;
            d.child=hex("60025f55600360015500");
            auto r=d.top(hex("60015f555f5f5f5f5f60445af15000"));
            CHECK(r.status_code==EVMC_INTERNAL_ERROR && d.writes==2 && d.accounts.empty());
        }
    }
    // Eligible, live code. Distinct host state and calldata for each invocation.
    std::string code;
    for(unsigned i=0;i<64;++i){
        char op[16];std::snprintf(op,sizeof op,"5f3560%02x55",i);code+=op;
    }
    for(unsigned i=1;i<=4;++i){
        Chain a(ref),b(vm);
        bytes32 data{i};
        evmc_message m{};m.recipient=m.code_address=me;m.gas=2000000;
        m.input_data=data.bytes;m.input_size=32;
        auto r=a.run(hex(code+read),m);auto t=b.run(hex(code+read),m);
        CHECK(r.status_code==EVMC_SUCCESS && t.status_code==EVMC_SUCCESS);
        CHECK(r.gas_left==t.gas_left && r.gas_refund==t.gas_refund);
        CHECK(t.output_size==32 && !std::memcmp(t.output_data,data.bytes,32));
        CHECK(b.loads==64 && b.writes==64 && b.batches==int(batched));
    }
    guillotine_evmc_stats tiers{};
    CHECK(tier_stats(vm.get_raw_pointer(),&tiers));
    CHECK(tiers.jit_enabled && tiers.keccak_cache && tiers.call_threshold==2);
    CHECK(tiers.compiled && tiers.native_frames && !tiers.compile_failures);
    auto q=stats(vm);
    CHECK(q.hits && q.published && q.discarded && q.barriers && q.failures>=2);
    std::printf("batched=%u frames=%llu misses=%llu hits=%llu stores=%llu batches=%llu published=%llu barriers=%llu discarded=%llu failures_injected=%llu peak=%llu native=%llu\n",
       unsigned(batched),q.frames,q.misses,q.hits,q.stores,q.batches,q.published,q.barriers,q.discarded,q.failures,q.peak_slots,tiers.native_frames);
}
