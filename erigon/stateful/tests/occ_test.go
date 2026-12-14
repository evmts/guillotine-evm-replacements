package stateful

import (
	"strings"
	"sync/atomic"
	"testing"
)

func TestOCC(t *testing.T) {
	for _, tc := range []struct {
		failure, kind string
		leaf          []byte
		last          int
	}{
		{"load", "load", storage, 5},
		{"query", "query_", readBalance, 5},
		{"store", "apply", storage, 5},
		{"call", "query_", nested, 3},
		{"load", "load", storage, 66},
		{"query", "query_", readBalance, 66},
		{"store", "apply", storage, 66},
	} {
		h := &fakeHost{fail: tc.failure, token: new(int), leaf: tc.leaf, last: tc.last}
		st := &h.stack
		var trace Trace
		trace.BeginAttempt()
		trace.Dispatch(0)
		trace.Dispatch(1)
		trees := atomic.LoadUint64(&poisonedTrees)
		frames := atomic.LoadUint64(&poisonedFrames)
		var caught any
		func() { defer func() { caught = recover() }(); h.run(0, nested) }()
		if caught != h.token || !st.Cancelled || st.id != 0 || st.fault != nil || len(st.active) != 0 || !strings.HasPrefix(st.turn.Kind, tc.kind) || len(st.turn.Frames) != tc.last+1 {
			t.Fatalf("%s %v %+v", tc.failure, caught, st)
		}
		for i, f := range st.turn.Frames {
			if f.Depth != tc.last+1-i {
				t.Fatal(st.turn)
			}
		}
		if atomic.LoadUint64(&poisonedTrees) != trees+1 || atomic.LoadUint64(&poisonedFrames) != frames+uint64(tc.last+1) {
			t.Fatal("poison counters")
		}
		st.Acknowledge(17, 3, 2, 1)
		trace.DependencyAbort(st.Cancelled)
		st.Cancelled = false
		if a := trace.EndAttempt(); a != [3]uint64{1, 1, 1} {
			t.Fatal(a)
		}
		got := canceled[len(canceled)-1]
		if got.Block != 17 || got.Tx != 3 || got.Version != 2 || got.Dependency != 1 || len(got.Frames) != tc.last+1 || st.turn.Kind != "" {
			t.Fatal(got)
		}
		trace.BeginAttempt()
		trace.Dispatch(0)
		h.fail = ""
		if r := h.run(3, tiny); r.Status != 0 || r.Output[31] != 42 || st.Cancelled {
			t.Fatal(r)
		}
		if a := trace.EndAttempt(); a != [3]uint64{1, 0, 0} {
			t.Fatal(a)
		}
	}
}
func TestOwnedResults(t *testing.T) {
	h := &fakeHost{}
	var saved [][]byte
	for i := 1; i <= 32; i++ {
		code := append([]byte{}, tiny...)
		code[1] = byte(i)
		if i%2 == 0 {
			code[len(code)-1] = 0xfd
		}
		r := h.run(3, code)
		if r.Status != 2*(1-i%2) || len(r.Output) != 32 {
			t.Fatal(r)
		}
		saved = append(saved, r.Output)
	}
	for i, v := range saved {
		if v[31] != byte(i+1) {
			t.Fatal(i, v)
		}
	}
}

// Simulate a host catching a dependency panic and returning success from CALL.
// The outer native frame still has to fail closed even if bytecode ignores CALL.
type swallow struct {
	*fakeHost
	childDepth int
}

func (h *swallow) Call(m Message) (result Result) {
	defer func() {
		if x := recover(); x != h.token {
			panic("wrong fault")
		}
		result = Result{Status: 0}
	}()
	return h.run(h.childDepth, readBalance)
}
func TestCaughtDependency(t *testing.T) {
	for _, parentDepth := range []int{3, 63} {
		h := &swallow{fakeHost: &fakeHost{token: new(int), fail: "query"}, childDepth: parentDepth + 1}
		var fault any
		func() {
			defer func() { fault = recover() }()
			Execute(h, Tx{Number: 100}, Message{Stack: &h.stack, Revision: 14, Gas: 3000000, Depth: parentDepth}, append(append([]byte{}, nested[:len(nested)-1]...), storage...))
		}()
		if fault != h.token || h.stores != 0 || h.loads != 0 || !h.stack.Cancelled || len(h.stack.turn.Frames) != 2 || h.stack.id != 0 || h.stack.deep {
			t.Fatalf("parentDepth=%d fault=%v host=%+v", parentDepth, fault, h.fakeHost)
		}
	}
}
