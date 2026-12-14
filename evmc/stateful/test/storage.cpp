#include "host.hpp"
// More simultaneous messages than the worker's idle capacity. Each level
// keeps a distinct sentinel in memory across the callback. Alternate a
// reverting leaf and force both cross-fork and same-fork reentry.
struct DeepChain final : Chain {
    using Chain::Chain;
    bool mixed = false;
    bool rollback = false;
    unsigned visited = 0;
    static constexpr int last = 12;
    Result frame(const evmc_message& m) {
        CHECK(m.depth >= 0 && m.depth <= last);
        ++visited;
        const auto saved = rev;
        if (mixed && (m.depth & 1)) rev = EVMC_OSAKA;
        auto code = hex("60005f52");
        code[1] = static_cast<uint8_t>(m.depth + 1);
        if (m.depth != last) code += hex("5f5f5f5f5f60445af150");
        const bool revert = rollback && m.depth == last;
        code += hex(revert ? "60205ffd" : "60205ff3");
        auto r = run(code, m);
        rev = saved;
        CHECK(r.status_code == (revert ? EVMC_REVERT : EVMC_SUCCESS));
        CHECK(r.output_size == 32 && r.output_data[31] == m.depth + 1);
        for (int i = 0; i < 31; ++i) CHECK(r.output_data[i] == 0);
        return r;
    }
    Result call(const evmc_message& m) noexcept override {
        CHECK(m.kind == EVMC_CALL);
        return frame(m);
    }
};

static void deep_messages(VM& vm) {
    evmc_message m{};
    m.gas = 3000000;
    m.recipient = m.code_address = me;
    m.sender = other;
    for (int round = 0; round < 16; ++round) {
        DeepChain host{vm};
        host.mixed = (round & 2) != 0;
        host.rollback = (round & 1) != 0;
        if (round >= 8) host.rev = EVMC_OSAKA;
        auto r = host.frame(m);
        CHECK(host.visited == DeepChain::last + 1);
    }
}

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
    deep_messages(batch);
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
