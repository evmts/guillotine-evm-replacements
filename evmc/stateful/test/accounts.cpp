#include "host.hpp"
static const address third{0x77};
static const std::string call44="5f5f5f5f5f60445af150";
struct Probe : Chain {
    enum Action { credit, nested, undo, create, delegate, remove, static_read } action;
    mutable int balance_reads=0;
    int callbacks=0;
    bool leave_absent=false;
    mutable int after_exists=0;
    bool account_exists(const address& addr) const noexcept override {
        if(callbacks==1 && addr==third) ++after_exists;
        return MockedHost::account_exists(addr);
    }
    Probe(VM& v,Action a,evmc_revision rev_):Chain(v),action(a){
        rev=rev_;
        accounts[me].set_balance(0);
        accounts[other].set_balance(100);
        accounts[other].code=hex("00");
        if(action==remove){accounts[third].set_balance(19);accounts[third].code=hex("602a00");accounts[third].codehash=bytes32{83};}
    }
    uint256be get_balance(const address& addr) const noexcept override{
        if(addr==me||addr==third) ++balance_reads;
        return MockedHost::get_balance(addr);
    }
    Result call(const evmc_message& m) noexcept override{
        ++callbacks;
        if(address{m.recipient}==third && m.depth==1){
            CHECK(bytes32{m.value}==bytes32{1});
            accounts[me].set_balance(40);
            accounts[third].set_balance(leave_absent?1:18);
            return Result{EVMC_SUCCESS,m.gas,0,nullptr,0};
        }
        if((action==nested||action==undo)&&m.depth==1){
            // Execute a real child in the same VM. An inner host call changes
            // accounts. Chain::run reverts that change if this child reverts.
            const auto program=hex("60773150"+call44+"6077315f5260205f"+(action==undo?"fd":"f3"));
            auto r=run(program,m);
            CHECK(r.status_code==(action==undo?EVMC_REVERT:EVMC_SUCCESS));
            CHECK(r.output_size==32);
            child_seen=r.output_data[31];
            return r;
        }
        CHECK(m.depth==((action==nested||action==undo)?2:1));
        if(action==delegate)CHECK(m.kind==EVMC_DELEGATECALL && address{m.recipient}==me);
        if(action==static_read)CHECK(m.flags&EVMC_STATIC);
        if(action==create)CHECK(m.kind==EVMC_CREATE2);
        Result r{EVMC_SUCCESS,m.gas,0,nullptr,0};
        if(action==static_read)return r;
        if(action==remove){accounts.erase(third);accounts[me].set_balance(19);return r;}
        // Abstract a successful withdrawal or state-changing nested transaction.
        accounts[other].set_balance(leave_absent?59:42);
        accounts[me].set_balance(41);
        if(!leave_absent)accounts[third].set_balance(17);
        if(action==create){
            accounts[third].code=hex("602a00");
            accounts[third].codehash=bytes32{83}; // MockedHost marker, independent of code.
            r.create_address=third;
        }
        return r;
    }
    unsigned child_seen=0;
};
static int exercise(VM& vm, int mode,bool legacy,evmc_revision rev,bool jit){
    int stale=0;
    const std::string before="47506077315060773b5060773f50";
    // Read SELFBALANCE, an unrelated BALANCE and all three EXTCODE observations.
    const std::string after="475f5260773160205260773b60405260773f60605260035f608060773c60a05ff3";
    for(auto op:{Probe::credit,Probe::nested,Probe::undo,Probe::create,Probe::delegate,Probe::remove,Probe::static_read}){
        const std::string invoke=op==Probe::delegate?"5f5f5f5f60445af450":op==Probe::create?"5f5f5f5ff550":op==Probe::static_read?"5f5f5f5f60445afa50":call44;
        Probe h(vm,op,rev);
        auto r=h.top(hex(before+invoke+after),2000000);
        CHECK(r.status_code==EVMC_SUCCESS && r.output_size==160 && r.gas_refund==0);
        CHECK(h.callbacks==((op==Probe::nested||op==Probe::undo)?2:1));
        const bool rolled=op==Probe::undo||op==Probe::static_read;
        unsigned self=rolled?0:op==Probe::remove?19:41, external=rolled||op==Probe::remove?0:17;
        bool wrong=r.output_data[31]!=self||r.output_data[63]!=external||((op==Probe::nested||op==Probe::undo)&&h.child_seen!=17);
        stale+=int(wrong);
        CHECK(r.output_data[95]==(op==Probe::create?3:0));
        CHECK(r.output_data[127]==(op==Probe::create?83:0));
        CHECK(r.output_data[128]==(op==Probe::create?0x60:0));
        CHECK(h.accounts.at(me).balance==bytes32{self});
        CHECK(h.accounts.count(third)==(external!=0));
        if(op==Probe::credit)std::printf("rev=%d jit=%d wb=%d self=%u third=%u reads=%d gas=%lld\n",rev,jit,mode,r.output_data[31],r.output_data[63],h.balance_reads,(long long)(2000000-r.gas_left));
        if(!legacy)CHECK(!wrong);
        // A failing enclosing frame must undo the successful child's changes.
        Probe parent(vm,Probe::credit,rev);
        auto rejected=parent.top(hex(before+call44+"5f5ffd"));
        CHECK(rejected.status_code==EVMC_REVERT && !parent.accounts.count(third) && parent.accounts.at(me).balance==bytes32{});
    }
    // The second value-bearing CALL must price the current recipient,
    // including a formerly missing third account created by the first child.
    int64_t gas[2]{};
    for(int missing=0;missing<=1;missing++){
        Probe h(vm,Probe::credit,rev);
        h.leave_absent=missing;
        auto r=h.top(hex(before+call44+"5f5f5f5f600160775af15f5260205ff3"));
        CHECK(r.status_code==EVMC_SUCCESS && r.output_size==32 && r.output_data[31]==1);
        CHECK(h.callbacks==2 && h.after_exists>0);
        gas[missing]=r.gas_left;
    }
    CHECK(gas[0]-gas[1]==25000);
    // The first invocation burns production self gas through real memory
    // expansion. No admission overrides. Extra constant pairs make the body
    // large enough for the ordinary 256-byte size floor.
    if(jit && rev==EVMC_OSAKA){
        std::string body="5f620a000052";
        for(int j=0;j<128;j++)body+="5f50";
        auto code=hex(body+before+call44+after);
        guillotine_evmc_stats initial{},end{};
        CHECK(tier_stats && tier_stats(vm.get_raw_pointer(),&initial));
        for(int i=0;i<4;i++){
            Probe h(vm,Probe::credit,rev);
            auto r=h.top(code,3000000);
            CHECK(r.status_code==EVMC_SUCCESS && r.output_size==160 && h.callbacks==1);
            if(!legacy)CHECK(r.output_data[31]==41 && r.output_data[63]==17);
            if(i==3)std::printf("hot self=%u third=%u gas=%lld ",r.output_data[31],r.output_data[63],(long long)(3000000-r.gas_left));
        }
        CHECK(tier_stats(vm.get_raw_pointer(),&end));
        std::printf("compiled=%llu native=%llu\n",(unsigned long long)(end.compiled-initial.compiled),(unsigned long long)(end.native_frames-initial.native_frames));
        if(!legacy)CHECK(end.compiled>initial.compiled && end.native_frames>initial.native_frames);
    }
    return stale;
}
int main(int argc, char** argv) {
    std::setvbuf(stdout,nullptr,_IONBF,0);
    CHECK(argc==3);
    const std::string profile=argv[2];
    const bool adaptive=profile!="interpreter";
    const bool writeback=profile=="writeback";
    auto lib=dlopen(argv[1],RTLD_NOW|RTLD_LOCAL);
    CHECK(lib);
    bind_wb=reinterpret_cast<guillotine_bind_v1>(dlsym(lib,"guillotine_evmc_writeback_v1"));
    wb_stats=reinterpret_cast<decltype(wb_stats)>(dlsym(lib,"guillotine_evmc_writeback_stats_v1"));
    tier_stats=reinterpret_cast<decltype(tier_stats)>(dlsym(lib,"guillotine_evmc_get_stats"));
    CHECK(bool(tier_stats)==adaptive);
    CHECK(bool(bind_wb)==writeback && bool(wb_stats)==writeback);
    int groups=0;
    // -1 is unbound without host_journal, 0 is unbound with host_journal.
    for(int mode=-1;mode<=(writeback?2:0);mode++) for(bool jit:{false,true}){
        if(jit && !adaptive)continue;
        evmc_loader_error_code error{};
        VM vm{evmc_load_and_create(argv[1],&error)};
        CHECK(vm && error==EVMC_LOADER_SUCCESS);
        CHECK(vm.set_option("host_journal",mode<0?"0":"1")==EVMC_SET_OPTION_SUCCESS);
        CHECK(vm.set_option("jit",jit?"1":"0")==EVMC_SET_OPTION_SUCCESS);
        CHECK(vm.set_option("fusion","1")==EVMC_SET_OPTION_SUCCESS);
        CHECK(vm.set_option("keccak_cache","1")==EVMC_SET_OPTION_SUCCESS);
        if(mode>0)CHECK(bind_wb(vm.get_raw_pointer(),load,mode==2?apply:nullptr)==1);
        if(adaptive){
            guillotine_evmc_stats s{};
            CHECK(tier_stats(vm.get_raw_pointer(),&s) && s.jit_enabled==jit && s.keccak_cache);
        }
        for(auto rev:{EVMC_PRAGUE,EVMC_OSAKA}){
            CHECK(exercise(vm,mode,false,rev,jit)==0);
            ++groups;
        }
    }
    CHECK(groups==(writeback?16:adaptive?8:4));
    std::printf("PASS %s groups=%d stale_cases=0 checks=%u\n",argv[2],groups,checks.load());
}
