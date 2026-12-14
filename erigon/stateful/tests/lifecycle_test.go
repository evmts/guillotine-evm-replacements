package stateful

import (
	"runtime"
	"testing"
)

func TestPoolLifecycle(t *testing.T) {
	for len(idleDeep) > 0 {
		close((<-idleDeep).jobs)
	}
	if cap(idleDeep) != min(8, runtime.GOMAXPROCS(0)) {
		t.Fatal(cap(idleDeep))
	}
	h := &fakeHost{last: 8, leaf: tiny}
	if r := h.run(0, nested); r.Status != 0 || h.requests != 8 || len(idleDeep) != 1 || h.stack.deep {
		t.Fatal(r)
	}
	worker := <-idleDeep
	idleDeep <- worker
	for i := 0; i < 10; i++ {
		if r := h.run(3, tiny); r.Status != 0 {
			t.Fatal(r)
		}
		next := <-idleDeep
		if next != worker {
			t.Fatal("worker replaced")
		}
		idleDeep <- next
	}
	h.token = new(int)
	h.fail = "query"
	var x any
	func() { defer func() { x = recover() }(); h.run(3, readBalance) }()
	if x != h.token || len(idleDeep) != 0 || h.stack.deep {
		t.Fatal("faulted worker retained")
	}
	if _, ok := <-worker.jobs; ok {
		t.Fatal("failed worker queue open")
	}
	h.fail = ""
	if r := h.run(3, tiny); r.Status != 0 {
		t.Fatal(r)
	}
	next := <-idleDeep
	if next == worker {
		t.Fatal("faulted worker reused")
	}
	close(next.jobs)
}

// A precompile or empty ancestor need not have entered this EVMC adapter.
func TestFirstBytecodeBelowBoundary(t *testing.T) {
	h := new(fakeHost)
	for _, d := range []int{4, 16, 128, 1024} {
		r := h.run(d, tiny)
		if r.Status != 0 || r.Output[31] != 42 || h.stack.deep || h.stack.id != 0 {
			t.Fatal(d, r)
		}
	}
	var fault any
	func() { defer func() { fault = recover() }(); h.run(1025, tiny) }()
	if fault != "unrepresentable message" || h.stack.deep || h.stack.id != 0 {
		t.Fatal(fault)
	}
}
