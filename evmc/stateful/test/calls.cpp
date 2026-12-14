#include "host.hpp"
#include <chrono>
#include <ctime>
int main(int argc,char** argv){
    CHECK(argc==6);
    const int len=std::stoi(argv[2]), count=std::stoi(argv[3]),cycle=std::stoi(argv[4]);
    const bool storage=std::stoi(argv[5]);
    void* lib=dlopen(argv[1],RTLD_LOCAL|RTLD_NOW);
    CHECK(lib);
    bind_wb=reinterpret_cast<guillotine_bind_v1>(dlsym(lib,"guillotine_evmc_writeback_v1"));
    wb_stats=reinterpret_cast<decltype(wb_stats)>(dlsym(lib,"guillotine_evmc_writeback_stats_v1"));
    tier_stats=reinterpret_cast<decltype(tier_stats)>(dlsym(lib,"guillotine_evmc_get_stats"));
    CHECK(bind_wb && tier_stats && wb_stats);
    auto vm=make(argv[1],2);
    auto raw=vm.get_raw_pointer();
    guillotine_evmc_stats t{};
    CHECK(tier_stats(raw,&t)&&t.jit_enabled==1&&t.keccak_cache==1&&t.call_threshold==2&&!t.compiled&&!t.native_frames);
    Chain host(vm);
    evmc_message m{};m.gas=3000000;m.recipient=me;m.sender=other;m.code_address=me;
    bytes32 arg{1};m.input_data=arg.bytes;m.input_size=32;
    bytes code;
    if(storage)for(int i=0;i<64;i++){
        auto op=hex("5f35600055");op[3]=i;code+=op;
    }
    const auto immediate=code.size()+1;
    code+=hex("6100015f5260205ff3");
    CHECK(len>=int(code.size()));
    code.resize(len,0);
    // Unreachable deterministic metadata. Only its digest changes dispatch identity.
    uint32_t state=0x712a4;
    for(size_t j=immediate+8;j<code.size();++j){state=state*1664525+1013904223;code[j]=state>>24;}
    uint64_t gas=0,signature=0;
    const auto cpu=std::clock();
    auto start=std::chrono::steady_clock::now();
    for(int i=0;i<count;i++){
        auto id=1+i%cycle;
        code[immediate]=id>>8;code[immediate+1]=id;
        auto r=vm.execute(host,EVMC_OSAKA,m,code.data(),code.size());
        if(r.status_code!=EVMC_SUCCESS||r.output_size!=32||r.output_data[30]!=(id>>8)||r.output_data[31]!=(id&255)){
            std::fprintf(stderr,"FAIL at %d status=%d length=%zu\n",i,r.status_code,r.output_size);return 1;
        }
        gas+=m.gas-r.gas_left;
        signature=signature*31+uint64_t(r.gas_left)+13*uint64_t(r.gas_refund)+id;
    }
    const auto elapsed=std::chrono::duration_cast<std::chrono::nanoseconds>(std::chrono::steady_clock::now()-start).count();
    const auto cpuNs=1.e9*(std::clock()-cpu)/CLOCKS_PER_SEC;
    CHECK(tier_stats(raw,&t)&&t.compile_failures==0&&t.native_frames+t.interpreted_frames==uint64_t(count));
    const auto w=stats(vm);
    CHECK(w.frames==uint64_t(count)&&w.failures==0&&w.stores==uint64_t(count)*(storage?64:0));
    if(storage){
        CHECK(t.native_frames>0);
        for(unsigned i=0;i<64;i++)CHECK(host.get_storage(me,bytes32{i})==arg);
    }
    std::printf("{\"wall_ns\":%.1f,\"cpu_ns\":%.1f,\"native\":%llu,\"compiled\":%llu,\"gas\":%llu,\"signature\":%llu,\"batches\":%llu,\"published\":%llu,\"misses\":%llu}\n",double(elapsed)/count,cpuNs/count,(unsigned long long)t.native_frames,(unsigned long long)t.compiled,(unsigned long long)gas,(unsigned long long)signature,(unsigned long long)w.batches,(unsigned long long)w.published,(unsigned long long)w.misses);
}
