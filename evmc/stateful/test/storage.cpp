#include "host.hpp"
int main(int argc,char** argv){
    CHECK(argc==2);
    auto lib=dlopen(argv[1],RTLD_NOW|RTLD_LOCAL);
    CHECK(lib);
    bind_wb=reinterpret_cast<guillotine_bind_v1>(dlsym(lib,"guillotine_evmc_writeback_v1"));
    wb_stats=reinterpret_cast<decltype(wb_stats)>(dlsym(lib,"guillotine_evmc_writeback_stats_v1"));
    tier_stats=reinterpret_cast<decltype(tier_stats)>(dlsym(lib,"guillotine_evmc_get_stats"));
    CHECK(bind_wb && wb_stats && tier_stats);
    auto ref=make(argv[1],0),single=make(argv[1],1),batch=make(argv[1],2);
    suite(ref,single,false);
    suite(ref,batch,true);
    CHECK(!bind_wb(ref.get_raw_pointer(),load,apply));
    std::vector<std::thread> pool;
    const auto before=stats(batch);
    for(unsigned id=1;id<=4;++id) pool.emplace_back([&,id]{
        for(unsigned i=1;i<=32;++i){
            Chain h(batch);
            h.accounts[me].storage[{}]=StorageValue{bytes32{id*100+i}};
            auto r=h.top(hex("5f546001015f555f545f5260205ff3"));
            CHECK(r.status_code==EVMC_SUCCESS && h.loads==1 && h.get_storage(me,{})==bytes32{id*100+i+1});
        }
    });
    for(auto& t:pool)t.join();
    auto after=stats(batch);
    CHECK(after.frames-before.frames==128 && after.published-before.published==128);
    guillotine_wb_stats_v1 total{};
    CHECK(wb_stats(nullptr,&total) && total.frames==after.frames+stats(single).frames);
    std::printf("PASS %u assertions\n",checks.load());
}
