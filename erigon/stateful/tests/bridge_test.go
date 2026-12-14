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

func makeReturnCode(tag byte, sz int, revert bool) []byte {
	if sz == 0 {
		if revert {
			return unhex("5f5ffd")
		}
		return unhex("5f5ff3")
	}
	endOp := byte('3')
	if revert {
		endOp = 'd'
	}
	return unhex(string([]byte{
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
		'5', 'f', 'f', endOp,
	}))
}

type borrowTestHost struct {
	stack    HostStack
	onCall   func(h *borrowTestHost, m Message) Result
	onQuery  func(h *borrowTestHost, op int) (Word, uint64)
}

func (h *borrowTestHost) Query(op int, a, b Address, k, v Word, n uint64, data []byte, topics []Word) (Word, uint64) {
	if h.onQuery != nil {
		return h.onQuery(h, op)
	}
	return Word{}, 1
}

func (h *borrowTestHost) Call(m Message) Result {
	if h.onCall != nil {
		return h.onCall(h, m)
	}
	return Result{}
}

func TestBorrowOutputOwnershipAndAliasing(t *testing.T) {
	callAndRet := unhex("5f5f5f5f5f60445af1503d5f5f3e3d5ff3")
	echoCalldata := unhex("365f5f37365ff3")
	createThenCall := unhex("5f5f5ff0505f5f5f5f5f60445af1503d5f5f3e3d5ff3")
	balThenRet := unhex("6044315060775f5360205ff3")

	// 1. Root calls (including Depth 0 and Depth 64) with BorrowOutput: true must ALWAYS own their output.
	for _, rootDepth := range []int{0, 64} {
		h := &borrowTestHost{}
		r1 := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 1000000, Depth: rootDepth, BorrowOutput: true}, makeReturnCode(0x11, 32, false))
		r2 := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 1000000, Depth: rootDepth, BorrowOutput: true}, makeReturnCode(0x22, 32, true))
		runtime.GC()
		if r1.Status != 0 || len(r1.Output) != 32 || r1.Output[0] != 0x11 || r1.Output[31] != (0x11^0x5a) {
			t.Fatalf("root depth=%d r1 clobbered: %+v", rootDepth, r1)
		}
		if r2.Status != 2 || len(r2.Output) != 32 || r2.Output[0] != 0x22 || r2.Output[31] != (0x22^0x5a) {
			t.Fatalf("root depth=%d r2 bad: %+v", rootDepth, r2)
		}
		if h.stack.borrowDepth != 0 || h.stack.borrowOwner != 0 {
			t.Fatalf("root depth=%d leaked borrow state: depth=%d owner=%d", rootDepth, h.stack.borrowDepth, h.stack.borrowOwner)
		}
	}

	// 2. Multireturn aliasing + aliased m2.Input + grandchild + >512B + cap==len + append isolation,
	// tested both inline (depth 0->1) and crossing the deep-worker boundary (depth 63->64).
	for _, parentDepth := range []int{0, 63} {
		for _, returnFirst := range []bool{true, false} {
			h := &borrowTestHost{}
			h.onCall = func(h *borrowTestHost, m Message) Result {
				if m.Depth == parentDepth+2 {
					// Grandchild inside second sibling call while r1 is still borrowed.
					return Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas, Depth: m.Depth, BorrowOutput: true}, makeReturnCode(0xcc, 64, false))
				}
				// Child 1 borrows stack.arg.out (32B, tag 0xaa).
				r1 := Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas / 4, Depth: m.Depth, BorrowOutput: true}, makeReturnCode(0xaa, 32, false))
				if len(r1.Output) != 32 || cap(r1.Output) != 32 {
					t.Errorf("depth=%d r1 bad len/cap: %d/%d", parentDepth, len(r1.Output), cap(r1.Output))
				}
				if h.stack.borrowOwner != uint16(len(h.stack.active)) {
					t.Errorf("depth=%d expected borrowOwner=%d got %d", parentDepth, len(h.stack.active), h.stack.borrowOwner)
				}
				// Appending to borrowed r1.Output must reallocate instead of writing into stack.arg.out[32].
				appended := append(r1.Output, 0xee)
				if appended[32] != 0xee || r1.Output[0] != 0xaa {
					t.Errorf("append corrupted r1")
				}
				// Child 2 takes r1.Output directly as m2.Input (aliased input!) and echoes it back; must NOT clobber r1.Output.
				rEcho := Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas / 4, Depth: m.Depth, BorrowOutput: true, Input: r1.Output}, echoCalldata)
				if !bytepkg.Equal(rEcho.Output, r1.Output) {
					t.Errorf("depth=%d echo mismatch: got %x want %x", parentDepth, rEcho.Output, r1.Output)
				}
				// Child 3 returns different 32B (0xbb) while r1 is still alive.
				r2 := Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas / 4, Depth: m.Depth, BorrowOutput: true}, makeReturnCode(0xbb, 32, false))
				// Child 4 returns >512B (600B, tag 0xdd).
				rBig := Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas / 4, Depth: m.Depth, BorrowOutput: true}, makeReturnCode(0xdd, 600, false))
				// Child 5 makes a nested grandchild CALL (depth+2) returning 64B (0xcc).
				rGrand := Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas / 4, Depth: m.Depth, BorrowOutput: true}, callAndRet)
				// Verify every single output stayed isolated and uncorrupted!
				if r1.Output[0] != 0xaa || r1.Output[31] != (0xaa^0x5a) {
					t.Errorf("depth=%d r1 clobbered after sibling/grandchild calls: %x", parentDepth, r1.Output)
				}
				if r2.Output[0] != 0xbb || r2.Output[31] != (0xbb^0x5a) {
					t.Errorf("depth=%d r2 bad: %x", parentDepth, r2.Output)
				}
				if len(rBig.Output) != 600 || rBig.Output[0] != 0xdd || rBig.Output[599] != (0xdd^0x5a) {
					t.Errorf("depth=%d rBig bad len=%d", parentDepth, len(rBig.Output))
				}
				if len(rGrand.Output) != 64 || rGrand.Output[0] != 0xcc || rGrand.Output[63] != (0xcc^0x5a) {
					t.Errorf("depth=%d rGrand bad: %x", parentDepth, rGrand.Output)
				}
				if returnFirst {
					return r1
				}
				return r2
			}
			r := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 4000000, Depth: parentDepth}, callAndRet)
			wantTag := byte(0xbb)
			if returnFirst {
				wantTag = 0xaa
			}
			if r.Status != 0 || len(r.Output) != 32 || r.Output[0] != wantTag || r.Output[31] != (wantTag^0x5a) {
				t.Fatalf("parentDepth=%d returnFirst=%v bad parent output: %+v", parentDepth, returnFirst, r)
			}
			if h.stack.borrowDepth != 0 || h.stack.borrowOwner != 0 || len(h.stack.active) != 0 {
				t.Fatalf("parentDepth=%d leaked borrow state: depth=%d owner=%d", parentDepth, h.stack.borrowDepth, h.stack.borrowOwner)
			}
		}
	}

	// 3. Default BorrowOutput: false preserves owned slices across sibling calls.
	{
		h := &borrowTestHost{}
		var retained []byte
		h.onCall = func(h *borrowTestHost, m Message) Result {
			r1 := Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas / 2, Depth: m.Depth}, makeReturnCode(0x31, 48, false))
			if h.stack.borrowOwner != 0 {
				t.Errorf("BorrowOutput=false unexpectedly borrowed: owner=%d", h.stack.borrowOwner)
			}
			retained = r1.Output
			r2 := Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas / 2, Depth: m.Depth}, makeReturnCode(0x32, 48, false))
			return r2
		}
		r := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 2000000, Depth: 0}, callAndRet)
		if r.Status != 0 || len(r.Output) != 48 || r.Output[0] != 0x32 {
			t.Fatalf("default owned r=%+v", r)
		}
		// Run another execution on same HostStack to overwrite stack.arg.out.
		_ = Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 1000000, Depth: 0}, makeReturnCode(0x99, 48, false))
		if len(retained) != 48 || retained[0] != 0x31 || retained[47] != (0x31^0x5a) {
			t.Fatalf("BorrowOutput=false slice clobbered: %x", retained)
		}
	}

	// 4. EVMC_CREATE never borrows even if BorrowOutput: true, while inner EVMC_CALL inside initcode can borrow.
	{
		h := &borrowTestHost{}
		var deployed []byte
		h.onCall = func(h *borrowTestHost, m Message) Result {
			if m.Kind == 3 { // EVMC_CREATE
				r := Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas, Depth: m.Depth, BorrowOutput: true}, callAndRet)
				if h.stack.borrowOwner != 0 {
					t.Errorf("CREATE unexpectedly set borrowOwner=%d", h.stack.borrowOwner)
				}
				deployed = r.Output
				return Result{Status: r.Status, Left: r.Left}
			}
			// Inner CALL (either inside CREATE initcode or after CREATE in parent)
			tag := byte(0x55)
			if len(h.stack.active) == 1 {
				tag = 0x66
			}
			r := Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas, Depth: m.Depth, BorrowOutput: true}, makeReturnCode(tag, 40, false))
			if h.stack.borrowOwner != uint16(len(h.stack.active)) {
				t.Errorf("inner CALL depth=%d expected borrowOwner=%d got %d", len(h.stack.active), len(h.stack.active), h.stack.borrowOwner)
			}
			return r
		}
		r := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 4000000, Depth: 0}, createThenCall)
		if r.Status != 0 || len(r.Output) != 40 || r.Output[0] != 0x66 {
			t.Fatalf("createThenCall parent r=%+v", r)
		}
		if len(deployed) != 40 || deployed[0] != 0x55 || deployed[39] != (0x55^0x5a) {
			t.Fatalf("CREATE output aliased/clobbered by subsequent CALL: %x", deployed)
		}
	}

	// 5. Re-entrant Execute inside non-CALL Host.Query must never borrow.
	{
		h := &borrowTestHost{}
		var queryOut []byte
		h.onQuery = func(h *borrowTestHost, op int) (Word, uint64) {
			if op == Balance && queryOut == nil {
				r := Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: 500000, Depth: 1, BorrowOutput: true}, makeReturnCode(0x44, 32, false))
				if h.stack.borrowOwner != 0 {
					t.Errorf("re-entrant Query Execute borrowed: owner=%d", h.stack.borrowOwner)
				}
				queryOut = r.Output
			}
			return Word{}, 1
		}
		r := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 2000000, Depth: 0}, balThenRet)
		if r.Status != 0 || len(r.Output) != 32 || r.Output[0] != 0x77 {
			t.Fatalf("balThenRet r=%+v", r)
		}
		if len(queryOut) != 32 || queryOut[0] != 0x44 || queryOut[31] != (0x44^0x5a) {
			t.Fatalf("re-entrant Query output clobbered: %x", queryOut)
		}
	}

	// 6. Panic after borrow and panic inside second child leave HostStack borrow state clean.
	{
		token := new(int)
		h := &borrowTestHost{}
		h.onCall = func(h *borrowTestHost, m Message) Result {
			_ = Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas / 2, Depth: m.Depth, BorrowOutput: true}, makeReturnCode(0x71, 32, false))
			panic(token)
		}
		var caught any
		func() {
			defer func() { caught = recover() }()
			Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 2000000, Depth: 0}, callAndRet)
		}()
		if caught != token || h.stack.borrowDepth != 0 || h.stack.borrowOwner != 0 || len(h.stack.active) != 0 || h.stack.id != 0 {
			t.Fatalf("panic cleanup failed: caught=%v depth=%d owner=%d active=%d id=%d", caught, h.stack.borrowDepth, h.stack.borrowOwner, len(h.stack.active), h.stack.id)
		}
		// Reuse HostStack after panic: must succeed cleanly.
		h.onCall = func(h *borrowTestHost, m Message) Result {
			return Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas, Depth: m.Depth, BorrowOutput: true}, makeReturnCode(0x72, 32, false))
		}
		r := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 2000000, Depth: 0}, callAndRet)
		if r.Status != 0 || len(r.Output) != 32 || r.Output[0] != 0x72 || h.stack.borrowDepth != 0 || h.stack.borrowOwner != 0 {
			t.Fatalf("post-panic reuse failed: %+v", r)
		}
	}

	// 7. Nested REVERT (<= 512B and > 512B) returns exact bytes to caller without aliasing.
	for _, sz := range []int{1, 32, 512, 513} {
		h := &borrowTestHost{}
		h.onCall = func(h *borrowTestHost, m Message) Result {
			return Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas, Depth: m.Depth, BorrowOutput: true}, makeReturnCode(0x88, sz, true))
		}
		r := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 2000000, Depth: 0}, callAndRet)
		if r.Status != 0 || len(r.Output) != sz {
			t.Fatalf("nested revert sz=%d bad r=%+v", sz, r)
		}
		if sz == 1 && r.Output[0] != (0x88^0x5a) {
			t.Fatalf("nested revert sz=1 got %x", r.Output[0])
		} else if sz > 1 && (r.Output[0] != 0x88 || r.Output[sz-1] != (0x88^0x5a)) {
			t.Fatalf("nested revert sz=%d bad edges %x/%x", sz, r.Output[0], r.Output[sz-1])
		}
	}

	// 8. Opt-in borrowed input: default Host receives owned copy (mutating m.Input must NOT corrupt caller memory);
	// inputBorrower opting in receives cap==len view for CALL (incl. depth 64) and owned copy when disabled.
	{
		callWith68 := unhex("60425f5360996043535f5f60445f5f60445af15060445ff3")
		h := &borrowTestHost{}
		h.onCall = func(h *borrowTestHost, m Message) Result {
			if len(m.Input) != 68 || m.Input[0] != 0x42 || m.Input[67] != 0x99 {
				t.Errorf("default host bad input: len=%d", len(m.Input))
			}
			m.Input[0] = 0xfe
			return Result{Status: 0, Left: m.Gas}
		}
		r := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 2000000, Depth: 0}, callWith68)
		if r.Status != 0 || len(r.Output) != 68 || r.Output[0] != 0x42 || r.Output[67] != 0x99 {
			t.Fatalf("default host input mutation leaked into caller memory: %x", r.Output)
		}
	}
	{
		callEcho68 := unhex("60425f5360996043535f5f60445f5f60445af1503d5f5f3e3d5ff3")
		for _, parentDepth := range []int{0, 63} {
			for _, allow := range []bool{true, false} {
				bh := &optInInputHost{allow: allow}
				bh.onCall = func(h *borrowTestHost, m Message) Result {
					if len(m.Input) != 68 || cap(m.Input) != 68 || m.Input[0] != 0x42 || m.Input[67] != 0x99 {
						t.Errorf("optIn allow=%v depth=%d bad input len=%d cap=%d", allow, parentDepth, len(m.Input), cap(m.Input))
					}
					return Execute(bh, Tx{Reuse: true}, Message{Stack: &bh.stack, Revision: 14, Gas: m.Gas, Depth: m.Depth, BorrowOutput: true, Input: m.Input}, echoCalldata)
				}
				r := Execute(bh, Tx{Number: 1}, Message{Stack: &bh.stack, Revision: 14, Gas: 2000000, Depth: parentDepth}, callEcho68)
				if r.Status != 0 || len(r.Output) != 68 || r.Output[0] != 0x42 || r.Output[67] != 0x99 {
					t.Fatalf("optIn allow=%v depth=%d echo failed: %+v", allow, parentDepth, r)
				}
			}
		}
	}

	// 9. Opt-in root OutputBuf reuse (both inline <=512B and big >512B) clips cap==len and reuses backing storage.
	{
		h := &borrowTestHost{}
		var reusable []byte
		r1 := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 2000000, Depth: 0, OutputBuf: &reusable}, makeReturnCode(0x21, 64, false))
		if r1.Status != 0 || len(r1.Output) != 64 || cap(r1.Output) != 64 || r1.Output[0] != 0x21 || r1.Output[63] != (0x21^0x5a) {
			t.Fatalf("OutputBuf small bad: %+v cap=%d", r1, cap(r1.Output))
		}
		r2 := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 2000000, Depth: 0, OutputBuf: &reusable}, makeReturnCode(0x22, 600, false))
		if r2.Status != 0 || len(r2.Output) != 600 || cap(r2.Output) != 600 || r2.Output[0] != 0x22 || r2.Output[599] != (0x22^0x5a) {
			t.Fatalf("OutputBuf big bad: len=%d cap=%d", len(r2.Output), cap(r2.Output))
		}
		// Subsequent small return reuses the 600B+ backing array without allocating.
		ptrBefore := &reusable[:1][0]
		r3 := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 2000000, Depth: 0, OutputBuf: &reusable}, makeReturnCode(0x23, 32, false))
		if r3.Status != 0 || len(r3.Output) != 32 || cap(r3.Output) != 32 || &r3.Output[0] != ptrBefore || r3.Output[0] != 0x23 || r3.Output[31] != (0x23^0x5a) {
			t.Fatalf("OutputBuf did not reuse backing array cleanly: len=%d cap=%d", len(r3.Output), cap(r3.Output))
		}
	}
}

type optInInputHost struct {
	borrowTestHost
	allow bool
}

func (h *optInInputHost) AllowsBorrowedInput() bool { return h.allow }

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
