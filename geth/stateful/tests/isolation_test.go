package stateful

import (
	bytepkg "bytes"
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
	for i := 1; i <= 512; i++ {
		x := byte(i%251 + 1)
		h := &epochHost{tag: x}
		data := make([]byte, 32)
		data[31] = x
		var a Address
		a[19] = x
		tx := Tx{Number: uint64(x), Hashes: []Word{{31: x}}}
		m := Message{Stack: &stack, Revision: 14, Depth: 3, Gas: 1000000, Input: data, To: a, From: a}
		r := Execute(h, tx, m, code)
		data[31] = 0
		tx.Hashes[0][31] = 0
		if r.Status != 0 || len(r.Output) != 160 || h.loads != 1 || stack.deep || stack.fault != nil || stack.id != 0 || len(stack.active) != 0 {
			t.Fatalf("epoch %d %+v loads %d", i, r, h.loads)
		}
		for k := 0; k < 5; k++ {
			var expected Word
			expected[31] = x
			if !bytepkg.Equal(expected[:], r.Output[k*32:k*32+32]) {
				t.Fatalf("epoch %d word %d got %x", i, k, r.Output)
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
func TestFaultRetirement(t *testing.T) {
	if cap(idleDeep) != 1 {
		t.Skip("requires GOMAXPROCS=1")
	}
	h := &fakeHost{fail: "query", token: new(int)}
	for i := 0; i < 32; i++ {
		var cause any
		func() { defer func() { cause = recover() }(); h.run(3, readBalance) }()
		if cause != h.token || len(idleDeep) != 0 || h.stack.deep || h.stack.id != 0 || h.stack.fault != nil {
			t.Fatalf("fault leaked %d", i)
		}
		if r := h.run(3, tiny); r.Status != 0 || r.Output[31] != 42 || len(idleDeep) != 1 {
			t.Fatal("worker recovery")
		}
	}
}
