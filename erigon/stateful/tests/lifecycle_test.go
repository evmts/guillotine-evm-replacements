package stateful

import (
	"os"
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
	// Stack-guarded inline execution keeps moderate nesting off the deep pool by default.
	if os.Getenv("GUILLOTINE_DEEP_DEPTH") == "" {
		for _, d := range []int{8, 32} {
			h := &fakeHost{last: d, leaf: tiny}
			if r := h.run(0, nested); r.Status != 0 || h.requests != d || len(idleDeep) != 0 || h.stack.deep {
				t.Fatalf("expected inline depth %d without deep worker: %+v idle=%d", d, r, len(idleDeep))
			}
		}
	}
	// Verify worker reuse, fault retirement, and replacement at both the default depth-64
	// boundary and the forced depth-3 override.
	for _, tc := range []struct {
		override int
		last     int
		depth    int
	}{
		{0, 65, 64},
		{3, 8, 3},
	} {
		setDeepDepthForTest(tc.override)
		h := &fakeHost{last: tc.last, leaf: tiny}
		if r := h.run(0, nested); r.Status != 0 || h.requests != tc.last || len(idleDeep) != 1 || h.stack.deep {
			setDeepDepthForTest(0)
			t.Fatalf("override=%d last=%d: %+v idle=%d", tc.override, tc.last, r, len(idleDeep))
		}
		worker := <-idleDeep
		idleDeep <- worker
		for i := 0; i < 10; i++ {
			if r := h.run(tc.depth, tiny); r.Status != 0 {
				setDeepDepthForTest(0)
				t.Fatal(r)
			}
			next := <-idleDeep
			if next != worker {
				setDeepDepthForTest(0)
				t.Fatal("worker replaced")
			}
			idleDeep <- next
		}
		h.token = new(int)
		h.fail = "query"
		var x any
		func() { defer func() { x = recover() }(); h.run(tc.depth, readBalance) }()
		if x != h.token || len(idleDeep) != 0 || h.stack.deep {
			setDeepDepthForTest(0)
			t.Fatal("faulted worker retained")
		}
		if _, ok := <-worker.jobs; ok {
			setDeepDepthForTest(0)
			t.Fatal("failed worker queue open")
		}
		h.fail = ""
		if r := h.run(tc.depth, tiny); r.Status != 0 {
			setDeepDepthForTest(0)
			t.Fatal(r)
		}
		next := <-idleDeep
		if next == worker {
			setDeepDepthForTest(0)
			t.Fatal("faulted worker reused")
		}
		close(next.jobs)
	}
	setDeepDepthForTest(0)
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

// Growing active copies pointers out of inlineActive. Releasing the new
// slice alone leaves the original host references in the reusable stack.
func TestHostStackSpillRelease(t *testing.T) {
	for _, method := range []string{"pop", "abort", "cleanup"} {
		t.Run(method, func(t *testing.T) {
			var stack HostStack
			for i := 0; i <= len(stack.inlineActive); i++ {
				stack.push(&fakeHost{})
			}
			if cap(stack.active) <= len(stack.inlineActive) {
				t.Fatal("expected spill")
			}
			switch method {
			case "pop":
				for len(stack.active) > 0 {
					stack.pop()
				}
			case "abort":
				defer releaseHandle(stack.id)
				stack.AbortRoot()
			case "cleanup":
				defer releaseHandle(stack.id)
				stack.cleanupRootSlow()
			}
			if len(stack.active) != 0 || cap(stack.active) != len(stack.inlineActive) {
				t.Fatal("stack still active")
			}
			for i, e := range stack.inlineActive {
				if e.fh != nil || e.ext != nil {
					t.Fatalf("retained slot %d", i)
				}
			}
		})
	}
}
