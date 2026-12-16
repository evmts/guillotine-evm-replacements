//go:build linux || darwin

package stateful

/*
#define _GNU_SOURCE
#include <dlfcn.h>
#include <string.h>
#include <stdlib.h>
#include "tier2.h"
#include "writeback.h"
static int collect_go_stats(uint64_t *out){
 const char *path=getenv("GUILLOTINE_EVMC_LIB");
 if(!path||!*path)return -1;
 void *lib=dlopen(path,RTLD_LOCAL|RTLD_NOLOAD|RTLD_NOW);
 if(!lib)return 0;
 bool (*get)(struct evmc_vm*,struct guillotine_evmc_stats*)=dlsym(lib,"guillotine_evmc_get_stats");
 int (*wb)(struct evmc_vm*,struct guillotine_wb_stats_v1*)=dlsym(lib,"guillotine_evmc_writeback_stats_v1");
 uint64_t (*tier1)(void)=dlsym(lib,"guillotine_evmc_tier1_entries_v1");
 struct guillotine_evmc_stats a={0};
 struct guillotine_wb_stats_v1 b={0};
 if(!get||!wb||!tier1||!get(NULL,&a)||wb(NULL,&b)!=1||sizeof a!=80||sizeof b!=96){dlclose(lib);return -1;}
 memcpy(out,&a,sizeof a);memcpy(out+10,&b,sizeof b);out[22]=tier1();dlclose(lib);return 1;
}
*/
import "C"
import (
	"errors"
	"sync/atomic"
)

// ExecutionStats snapshots counters after all frames have returned. The legacy
// tier1_entries field counts direct dispatches on the calling thread only.
// RTLD_NOLOAD prevents a stock run from loading the replacement during the check.
func ExecutionStats() (map[string]any, error) {
	var data [23]C.uint64_t
	active := int(C.collect_go_stats(&data[0]))
	if active < 0 || (active == 1) != Replacement {
		return nil, errors.New("unexpected engine mapping or stats failure")
	}
	m := map[string]any{"replacement": Replacement}
	for i, name := range []string{"jit_supported", "jit_enabled_total_sentinel", "keccak_cache", "threshold", "native", "compiled", "interpreted", "compile_failures", "unhashed", "contention", "enabled_total", "batched_total", "wb_frames", "misses", "hits", "stores", "batches", "published", "barriers", "discarded", "failures", "peak_slots", "tier1_entries"} {
		m[name] = uint64(data[i])
	}
	var frames [12]uint64
	for i := range frames {
		frames[i] = atomic.LoadUint64(&totals[i])
	}
	m["frames"] = frames
	return m, nil
}
