package stateful

import (
	bytepkg "bytes"
	"os"
	"runtime"
	"testing"
)

type epochHost struct {
	fakeHost
	tag byte
}

func (h *epochHost) ReadSlot(a Address, k Word) (Word, Word, bool, bool) {
	if a[19] != h.tag || k != (Word{}) {
		panic("stale address or key")
	}
	h.loads++
	var v Word
	v[31] = h.tag
	return v, v, false, true
}
func TestEpochIsolation(t *testing.T) {
	var stack HostStack
	var previous []byte
	var prev byte
	// Return NUMBER, CALLDATALOAD(0), SLOAD(0), BLOBHASH(0), CALLER.
	code := unhex("435f525f356020525f546040525f496060523360805260a05ff3")
	for _, depth := range []int{3, 64} {
		for i := 1; i <= 256; i++ {
			x := byte(i%251 + 1)
			h := &epochHost{tag: x}
			data := make([]byte, 32)
			data[31] = x
			var a Address
			a[19] = x
			tx := Tx{Number: uint64(x), Hashes: []Word{{31: x}}}
			m := Message{Stack: &stack, Revision: 14, Depth: depth, Gas: 1000000, Input: data, To: a, From: a}
			r := Execute(h, tx, m, code)
			data[31] = 0
			tx.Hashes[0][31] = 0
			if r.Status != 0 || len(r.Output) != 160 || h.loads != 1 || stack.deep || stack.fault != nil || stack.id != 0 || len(stack.active) != 0 {
				t.Fatalf("depth %d epoch %d %+v loads %d", depth, i, r, h.loads)
			}
			for k := 0; k < 5; k++ {
				var expected Word
				expected[31] = x
				if !bytepkg.Equal(expected[:], r.Output[k*32:k*32+32]) {
					t.Fatalf("depth %d epoch %d word %d got %x", depth, i, k, r.Output)
				}
			}
			if previous != nil && previous[31] != prev {
				t.Fatal("output reused")
			}
			previous = r.Output
			prev = x
			if i%32 == 0 {
				runtime.GC()
			}
		}
	}
}
func TestFaultRetirement(t *testing.T) {
	if cap(idleDeep) != 1 {
		t.Skip("requires GOMAXPROCS=1")
	}
	for len(idleDeep) > 0 {
		close((<-idleDeep).jobs)
	}
	// Verify stack-guarded inline execution keeps moderate nesting off the deep pool by default.
	if os.Getenv("GUILLOTINE_DEEP_DEPTH") == "" {
		inline := &fakeHost{last: 8, leaf: tiny}
		if r := inline.run(0, nested); r.Status != 0 || inline.requests != 8 || len(idleDeep) != 0 || inline.stack.deep {
			t.Fatalf("expected inline depth 8 without deep worker: %+v idle=%d", r, len(idleDeep))
		}
	}
	// Verify fault retirement on the default deep boundary (depth 64) and under forced depth-3 override.
	for _, tc := range []struct {
		override int
		depth    int
	}{
		{0, 64},
		{3, 3},
	} {
		setDeepDepthForTest(tc.override)
		h := &fakeHost{fail: "query", token: new(int)}
		for i := 0; i < 16; i++ {
			var cause any
			func() { defer func() { cause = recover() }(); h.run(tc.depth, readBalance) }()
			if cause != h.token || len(idleDeep) != 0 || h.stack.deep || h.stack.id != 0 || h.stack.fault != nil {
				setDeepDepthForTest(0)
				t.Fatalf("override=%d depth=%d fault leaked %d", tc.override, tc.depth, i)
			}
			if r := h.run(tc.depth, tiny); r.Status != 0 || r.Output[31] != 42 || len(idleDeep) != 1 {
				setDeepDepthForTest(0)
				t.Fatalf("override=%d depth=%d worker recovery failed idle=%d", tc.override, tc.depth, len(idleDeep))
			}
		}
		for len(idleDeep) > 0 {
			close((<-idleDeep).jobs)
		}
	}
	setDeepDepthForTest(0)
}
