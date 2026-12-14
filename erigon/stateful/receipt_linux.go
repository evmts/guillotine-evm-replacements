// Linux benchmark build only. SIGUSR2 is sent after the driver has stopped.
// RTLD_NOLOAD ensures no library can be activated by a receipt request.
package stateful

/*
#define _GNU_SOURCE
#include <dlfcn.h>
#include <string.h>
#include <stdlib.h>
#include "tier2.h"
#include "writeback.h"
static int collect_go_stats(uint64_t *out){
 void *lib=dlopen(getenv("GUILLOTINE_EVMC_LIB"),RTLD_LOCAL|RTLD_NOLOAD|RTLD_NOW);
 if(!lib)return 0;
 bool (*get)(struct evmc_vm*,struct guillotine_evmc_stats*)=dlsym(lib,"guillotine_evmc_get_stats");
 int (*wb)(struct evmc_vm*,struct guillotine_wb_stats_v1*)=dlsym(lib,"guillotine_evmc_writeback_stats_v1");
 uint64_t (*tier1)(void)=dlsym(lib,"guillotine_evmc_tier1_entries_v1");
 struct guillotine_evmc_stats a={0};
 struct guillotine_wb_stats_v1 b={0};
 if(!get||!wb||!tier1||!get(NULL,&a)||wb(NULL,&b)!=1||sizeof a!=80||sizeof b!=96)return -1;
 memcpy(out,&a,sizeof a);memcpy(out+10,&b,sizeof b);out[22]=tier1();dlclose(lib);return 1;
}
*/
import "C"
import (
	"encoding/json"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
)

func init() {
	p := os.Getenv("FINAL_RECEIPT")
	if p == "" {
		return
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGUSR2)
	go func() {
		<-sig
		var data [23]C.uint64_t
		active := int(C.collect_go_stats(&data[0]))
		if active < 0 || (active == 1) != Replacement {
			panic("unexpected engine mapping or stats failure")
		}
		m := map[string]any{"replacement": Replacement}
		for i, name := range []string{"jit_supported", "jit_enabled_total_sentinel", "keccak_cache", "threshold", "native", "compiled", "interpreted", "compile_failures", "unhashed", "contention", "enabled_total", "batched_total", "wb_frames", "misses", "hits", "stores", "batches", "published", "barriers", "discarded", "failures", "peak_slots", "tier1_entries"} {
			m[name] = uint64(data[i])
		}
		var frames [12]uint64
		for i := range frames {
			frames[i] = atomic.LoadUint64(&totals[i])
		}
		ledgerMu.Lock()
		m["occ_cancellations"] = append([]cancellation(nil), canceled...)
		ledgerMu.Unlock()
		m["frames"] = frames
		m["cancelled_internal"] = atomic.LoadUint64(&cancelledInternal)
		m["cancelled_other"] = atomic.LoadUint64(&cancelledOther)
		m["occ_dependencies"] = atomic.LoadUint64(&conflicts)
		m["occ_host_acknowledged"] = atomic.LoadUint64(&acknowledged)
		m["occ_published_aborts"] = atomic.LoadUint64(&publishedAborts)
		m["occ_unscoped_aborts"] = atomic.LoadUint64(&unscopedAborts)
		m["poisoned_trees"] = atomic.LoadUint64(&poisonedTrees)
		m["poisoned_frames"] = atomic.LoadUint64(&poisonedFrames)
		m["poisoned_storage"] = atomic.LoadUint64(&poisonedStorage)
		for i, k := range []string{"attempted_txs", "attempted_user", "attempted_nested", "published_txs", "published_user", "published_nested"} {
			m[k] = atomic.LoadUint64(&occ[i])
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			panic(err)
		}
		if json.NewEncoder(f).Encode(m) != nil || f.Close() != nil {
			panic("receipt")
		}
	}()
}
