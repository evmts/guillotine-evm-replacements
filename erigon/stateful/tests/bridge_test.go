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
	for _, depth := range []int{3, 4, 16, 128, 1024} {
		h := &fakeHost{last: depth, leaf: tiny}
		r := h.run(0, nested)
		if r.Status != 0 || h.requests != depth || h.stack.id != 0 || len(h.stack.active) != 0 {
			t.Fatalf("depth=%d r=%+v calls=%d", depth, r, h.requests)
		}
	}
}
func TestConcurrent(t *testing.T) {
	var wg sync.WaitGroup
	for id := 1; id <= 24; id++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			h := &fakeHost{value: byte(id)}
			for i := 0; i < 64; i++ {
				r := h.run(3, readBalance)
				if r.Status != 0 || len(r.Output) != 32 || r.Output[31] != byte(id) {
					t.Errorf("worker %d result=%+v", id, r)
					return
				}
				r = h.run(3, storage)
				if r.Status != 0 || len(r.Output) != 32 || r.Output[31] != 42 || h.loads != i+1 || h.stores != i+1 {
					t.Errorf("bad state on %d iteration %d: %+v", id, i, r)
					return
				}
			}
		}(id)
	}
	wg.Wait()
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
	for _, kind := range []string{"query", "load", "store", "reject", "call"} {
		h := &fakeHost{fail: kind, token: new(int), last: 5, leaf: storage}
		if kind == "query" {
			h.leaf = readBalance
		}
		var cause any
		func() { defer func() { cause = recover() }(); h.run(0, nested) }()
		if cause == nil || kind != "reject" && cause != h.token || len(h.stack.active) != 0 || h.stack.id != 0 {
			t.Fatalf("fault %s: %v", kind, cause)
		}
		h.fail = ""
		if r := h.run(3, tiny); r.Status != 0 || r.Output[31] != 42 {
			t.Fatal(r)
		}
	}
}
func BenchmarkBridge(b *testing.B) {
	for _, tc := range []struct {
		name string
		d    int
		code []byte
	}{
		{"shallow", 2, tiny}, {"deep", 3, tiny}, {"deepBalance", 3, readBalance}, {"deepStorage", 3, storage}, {"deepHash", 3, unhex("60205f205f5260205ff3")}, {"tree", 0, nested},
	} {
		b.Run(tc.name, func(b *testing.B) {
			h := &fakeHost{last: 6, leaf: tiny}
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if r := h.run(tc.d, tc.code); r.Status != 0 {
					b.Fatal(r)
				}
			}
		})
	}
}
