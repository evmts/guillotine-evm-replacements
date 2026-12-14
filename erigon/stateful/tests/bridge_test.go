package stateful

import (
	bytepkg "bytes"
	"encoding/hex"
	"runtime"
	"sync"
	"testing"
)

func unhex(s string) []byte {
	v, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return v
}

var (
	nested      = unhex("5f5f5f5f5f60445af15000")
	tiny        = unhex("602a5f5260205ff3")
	storage     = unhex("602a5f555f545f5260205ff3")
	readBalance = unhex("6044315f5260205ff3")
)

type fakeHost struct {
	stack                                         HostStack
	depth, last, requests, queries, loads, stores int
	token                                         any
	fail                                          string
	leaf                                          []byte
	value                                         byte
}

func (h *fakeHost) run(depth int, code []byte) Result {
	h.depth = depth
	defer func() { h.depth-- }()
	return Execute(h, Tx{Number: 100}, Message{Stack: &h.stack, Revision: 14, Gas: 3000000, Depth: depth}, code)
}
func (h *fakeHost) Query(op int, a, b Address, k, v Word, n uint64, data []byte, topics []Word) (Word, uint64) {
	h.queries++
	if op == Balance && h.fail == "query" {
		panic(h.token)
	}
	var out Word
	out[31] = h.value
	return out, 1
}
func (h *fakeHost) Call(m Message) Result {
	h.requests++
	if h.fail == "call" && h.depth >= 3 {
		panic(h.token)
	}
	next := nested
	if h.depth+1 >= h.last {
		next = h.leaf
	}
	r := h.run(h.depth+1, next)
	r.Left = 0
	return r
}
func (h *fakeHost) ReadSlot(a Address, k Word) (Word, Word, bool, bool) {
	h.loads++
	if h.fail == "load" {
		panic(h.token)
	}
	return Word{}, Word{}, false, true
}
func (h *fakeHost) Publish(a Address, changes []Change) bool {
	h.stores++
	if h.fail == "store" {
		panic(h.token)
	}
	if len(changes) != 1 || changes[0].Value[31] != 42 {
		panic("bad write")
	}
	return h.fail != "reject"
}
func TestDeep(t *testing.T) {
	for _, depth := range []int{3, 4, 16, 63, 64, 65, 128, 1024} {
		h := &fakeHost{last: depth, leaf: tiny}
		r := h.run(0, nested)
		if r.Status != 0 || h.requests != depth || h.stack.id != 0 || len(h.stack.active) != 0 {
			t.Fatalf("depth=%d r=%+v calls=%d", depth, r, h.requests)
		}
	}
}
func TestConcurrent(t *testing.T) {
	for _, depth := range []int{3, 64} {
		var wg sync.WaitGroup
		for id := 1; id <= 24; id++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				h := &fakeHost{value: byte(id)}
				for i := 0; i < 32; i++ {
					r := h.run(depth, readBalance)
					if r.Status != 0 || len(r.Output) != 32 || r.Output[31] != byte(id) {
						t.Errorf("depth %d worker %d result=%+v", depth, id, r)
						return
					}
					r = h.run(depth, storage)
					if r.Status != 0 || len(r.Output) != 32 || r.Output[31] != 42 || h.loads != i+1 || h.stores != i+1 {
						t.Errorf("depth %d bad state on %d iteration %d: %+v", depth, id, i, r)
						return
					}
				}
			}(id)
		}
		wg.Wait()
	}
}
func TestExec(t *testing.T) {
	h := new(fakeHost)
	for i := 0; i < 128; i++ {
		code := append([]byte{}, tiny...)
		code[1] = byte(i)
		r := h.run(3, code)
		code[1] = 0
		if r.Status != 0 || r.Output[31] != byte(i) {
			t.Fatalf("stale output: %+v", r)
		}
		if i%31 == 0 {
			runtime.GC()
		}
	}
	if r := h.run(3, unhex("5f5ffd")); r.Status != 2 {
		t.Fatal(r)
	}
	if r := h.run(3, []byte{0xfe}); r.Status == 0 {
		t.Fatal(r)
	}
	if r := h.run(3, storage); r.Status != 0 || h.loads != 1 || h.stores != 1 || r.Output[31] != 42 {
		t.Fatal(r)
	}
	if r := h.run(3, unhex("60205f205f5260205ff3")); r.Status != 0 || !bytepkg.Equal(r.Output, unhex("290decd9548b62a8d60345a988386fc84ba6bc95484008f6362f93160ef3e563")) {
		t.Fatal(r)
	}
}
func TestFault(t *testing.T) {
	for _, last := range []int{5, 66} {
		for _, kind := range []string{"query", "load", "store", "reject", "call"} {
			h := &fakeHost{fail: kind, token: new(int), last: last, leaf: storage}
			if kind == "query" {
				h.leaf = readBalance
			}
			var cause any
			func() { defer func() { cause = recover() }(); h.run(0, nested) }()
			if cause == nil || kind != "reject" && cause != h.token || len(h.stack.active) != 0 || h.stack.id != 0 || h.stack.deep {
				t.Fatalf("last=%d fault %s: %v", last, kind, cause)
			}
			h.fail = ""
			if r := h.run(3, tiny); r.Status != 0 || r.Output[31] != 42 {
				t.Fatal(r)
			}
			if r := h.run(64, tiny); r.Status != 0 || r.Output[31] != 42 {
				t.Fatal(r)
			}
		}
	}
}
func TestHandleTableAndOutputBoundaries(t *testing.T) {
	// Stale and zero handles must fail closed.
	for _, bad := range []uintptr{0, (1 << handleBits) | 7} {
		var caught any
		func() { defer func() { caught = recover() }(); _ = lookupHandle(bad) }()
		if caught == nil {
			t.Fatalf("expected panic for handle %#x", bad)
		}
	}
	// Saturate all fast slots to exercise the cgo.Handle overflow fallback.
	stacks := make([]HostStack, handleSlots+64)
	ids := make([]uintptr, len(stacks))
	fallbacks := 0
	for i := range stacks {
		ids[i] = acquireHandle(&stacks[i])
		if ids[i]&handleFallback != 0 {
			fallbacks++
		}
		if lookupHandle(ids[i]) != &stacks[i] {
			t.Fatalf("handle %d mismatch", i)
		}
	}
	if fallbacks == 0 {
		t.Fatal("expected overflow fallback handles")
	}
	for i, id := range ids {
		releaseHandle(id)
		if id&handleFallback == 0 {
			var caught any
			func() { defer func() { caught = recover() }(); _ = lookupHandle(id) }()
			if caught == nil {
				t.Fatalf("released handle %d did not fail", i)
			}
		}
	}
	// Verify exact output ownership across inline boundary (0, 1, 511, 512, 513, 2048 bytes).
	h := new(fakeHost)
	var saved [][]byte
	sizes := []int{0, 1, 32, 511, 512, 513, 2048}
	for idx, sz := range sizes {
		var code []byte
		if sz == 0 {
			code = unhex("5f5ff3")
		} else {
			tag := byte(0x11 + idx)
			code = unhex(string([]byte{
				'6', '0', "0123456789abcdef"[tag>>4], "0123456789abcdef"[tag&15],
				'5', 'f', '5', '3',
				'6', '0', "0123456789abcdef"[(tag^0x5a)>>4], "0123456789abcdef"[(tag^0x5a)&15],
				'6', '1',
				"0123456789abcdef"[((sz-1)>>12)&15], "0123456789abcdef"[((sz-1)>>8)&15],
				"0123456789abcdef"[((sz-1)>>4)&15], "0123456789abcdef"[(sz-1)&15],
				'5', '3',
				'6', '1',
				"0123456789abcdef"[(sz>>12)&15], "0123456789abcdef"[(sz>>8)&15],
				"0123456789abcdef"[(sz>>4)&15], "0123456789abcdef"[sz&15],
				'5', 'f', 'f', '3',
			}))
		}
		r := h.run(0, code)
		if r.Status != 0 || len(r.Output) != sz {
			t.Fatalf("sz=%d r=%+v", sz, r)
		}
		saved = append(saved, r.Output)
	}
	runtime.GC()
	for idx, sz := range sizes {
		out := saved[idx]
		if len(out) != sz {
			t.Fatalf("saved sz=%d len=%d", sz, len(out))
		}
		if sz == 1 {
			if out[0] != byte((0x11+idx)^0x5a) {
				t.Fatalf("sz=1 got %x", out[0])
			}
		} else if sz > 1 {
			tag := byte(0x11 + idx)
			if out[0] != tag || out[sz-1] != (tag^0x5a) {
				t.Fatalf("sz=%d edges got %x/%x", sz, out[0], out[sz-1])
			}
		}
	}
}

func BenchmarkBridge(b *testing.B) {
	for _, tc := range []struct {
		name string
		d    int
		last int
		code []byte
	}{
		{"shallow", 2, 6, tiny},
		{"deep", 3, 6, tiny},
		{"deep64", 64, 6, tiny},
		{"deepBalance", 3, 6, readBalance},
		{"deepStorage", 3, 6, storage},
		{"deepHash", 3, 6, unhex("60205f205f5260205ff3")},
		{"tree", 0, 6, nested},
		{"tree12", 0, 12, nested},
	} {
		b.Run(tc.name, func(b *testing.B) {
			h := &fakeHost{last: tc.last, leaf: tiny}
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if r := h.run(tc.d, tc.code); r.Status != 0 {
					b.Fatal(r)
				}
			}
		})
	}
}
