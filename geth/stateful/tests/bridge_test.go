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
	// inputBorrower opting in receives cap==len view for CALL (incl. depth 64) and owned copy when disabled or CREATE.
	{
		// Caller writes 0x42 at mem[0], 0x99 at mem[67], CALL(0x44, input=mem[0..68]), then returns mem[0..68] (unchanged!).
		// PUSH1 0x42 PUSH0 MSTORE8 PUSH1 0x99 PUSH1 67 MSTORE8
		// PUSH0 PUSH0 PUSH1 68 PUSH0 PUSH0 PUSH1 0x44 GAS CALL POP
		// PUSH1 68 PUSH0 RETURN
		callWith68 := unhex("60425f5360996043535f5f60445f5f60445af15060445ff3")
		h := &borrowTestHost{}
		h.onCall = func(h *borrowTestHost, m Message) Result {
			if len(m.Input) != 68 || m.Input[0] != 0x42 || m.Input[67] != 0x99 {
				t.Errorf("default host bad input: len=%d", len(m.Input))
			}
			// Mutate m.Input in-place; default Host owns this slice so caller EVM memory MUST stay 0x42.
			m.Input[0] = 0xfe
			return Result{Status: 0, Left: m.Gas}
		}
		r := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 2000000, Depth: 0}, callWith68)
		if r.Status != 0 || len(r.Output) != 68 || r.Output[0] != 0x42 || r.Output[67] != 0x99 {
			t.Fatalf("default host input mutation leaked into caller memory: %x", r.Output)
		}
	}
	{
		// Opt-in inputBorrower echoing 68B calldata across inline (depth 0->1) and deep worker (depth 63->64).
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
}

type optInInputHost struct {
	borrowTestHost
	allow bool
}

func (h *optInInputHost) AllowsBorrowedInput() bool { return h.allow }

type coalesceTestHost struct {
	stack       HostStack
	slots       map[byte]byte
	events      []string
	sizeQueries int
	copyQueries int
	rejectWB    bool
	panicWB     any
	hintLen     int
	hintCode23  [23]byte
	hintState   uint8
}

func (h *coalesceTestHost) Query(op int, a, b Address, k, v Word, n uint64, data []byte, topics []Word) (Word, uint64) {
	switch op {
	case Log:
		h.events = append(h.events, "log")
	case Size:
		h.sizeQueries++
		return Word{}, uint64(h.hintLen)
	case Copy:
		h.copyQueries++
		if h.hintState == 2 && n < 23 {
			return Word{}, uint64(copy(data, h.hintCode23[n:]))
		}
		return Word{}, 0
	}
	return Word{}, 0
}

func (h *coalesceTestHost) Call(m Message) Result {
	h.events = append(h.events, "call")
	if h.hintState == 2 {
		h.hintLen = 40
		h.hintState = 0
	}
	return Result{Status: 0, Left: m.Gas}
}

func (h *coalesceTestHost) ReadSlot(a Address, k Word) (Word, Word, bool, bool) {
	var cur Word
	cur[31] = h.slots[k[31]]
	return Word{}, cur, false, true
}

func (h *coalesceTestHost) Publish(a Address, changes []Change) bool {
	h.events = append(h.events, "publish")
	if h.panicWB != nil {
		panic(h.panicWB)
	}
	if h.rejectWB {
		return false
	}
	for _, c := range changes {
		if h.slots[c.Key[31]] != c.Expected[31] {
			return false
		}
		h.slots[c.Key[31]] = c.Value[31]
	}
	return true
}

func (h *coalesceTestHost) WarmWithCodeHint(a Address) (bool, int, [23]byte, uint8) {
	return false, h.hintLen, h.hintCode23, h.hintState
}

type swallowWBHost struct {
	*coalesceTestHost
	childCode []byte
}

func (h *swallowWBHost) Call(m Message) (r Result) {
	defer func() {
		if recover() != nil {
			r = Result{Status: 0, Left: m.Gas}
		}
	}()
	return Execute(h.coalesceTestHost, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas, Depth: m.Depth}, h.childCode)
}

type siblingBorrowWBHost struct {
	stack      HostStack
	slots      map[byte]byte
	sib1, sib2 []byte
	firstByte  byte
	secondByte byte
}

func (h *siblingBorrowWBHost) Query(int, Address, Address, Word, Word, uint64, []byte, []Word) (Word, uint64) {
	return Word{}, 0
}
func (h *siblingBorrowWBHost) ReadSlot(a Address, k Word) (Word, Word, bool, bool) {
	var cur Word
	cur[31] = h.slots[k[31]]
	return Word{}, cur, false, true
}
func (h *siblingBorrowWBHost) Publish(a Address, changes []Change) bool {
	for _, c := range changes {
		h.slots[c.Key[31]] = c.Value[31]
	}
	return true
}
func (h *siblingBorrowWBHost) Call(m Message) Result {
	r1 := Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas, Depth: m.Depth, BorrowOutput: true}, h.sib1)
	r2 := Execute(h, Tx{Reuse: true}, Message{Stack: &h.stack, Revision: 14, Gas: m.Gas, Depth: m.Depth, BorrowOutput: true}, h.sib2)
	if len(r1.Output) == 32 {
		h.firstByte = r1.Output[31]
	}
	if len(r2.Output) == 32 {
		h.secondByte = r2.Output[31]
	}
	return Result{Status: 0, Left: m.Gas}
}

func TestCoalescedWritebackAndWarmHint(t *testing.T) {
	// 1. Multi-slot SSTORE with 32B RETURN across arg.out tail-pack (<=5), TLS inline (<=8), and overflow (>8).
	for _, count := range []int{1, 2, 5, 6, 12} {
		var code []byte
		for i := 0; i < count; i++ {
			code = append(code, 0x60, byte(0x10+i), 0x60, byte(i), 0x55) // PUSH1 val, PUSH1 slot, SSTORE
		}
		code = append(code, 0x60, byte(0x80+count), 0x5f, 0x52, 0x60, 0x20, 0x5f, 0xf3) // MSTORE(0, 0x80+count); RETURN(0,32)
		h := &coalesceTestHost{slots: make(map[byte]byte)}
		r := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 2000000}, code)
		if r.Status != 0 || len(r.Output) != 32 || r.Output[31] != byte(0x80+count) {
			t.Fatalf("count=%d failed: %+v out=%x", count, r, r.Output)
		}
		for i := 0; i < count; i++ {
			if got := h.slots[byte(i)]; got != byte(0x10+i) {
				t.Fatalf("count=%d slot %d got %x want %x", count, i, got, 0x10+i)
			}
		}
	}

	// 1b. Nested deferred publish rejection swallowed by adversarial Host.Call must still fail closed.
	{
		childCode := unhex("60cc5f5560425f5260205ff3")
		parentCode := unhex("5f5f5f5f5f60445af15060dd5f5500")
		var sw *coalesceTestHost
		sw = &coalesceTestHost{slots: make(map[byte]byte), rejectWB: true}
		swHost := &swallowWBHost{coalesceTestHost: sw, childCode: childCode}
		var caught any
		func() {
			defer func() { caught = recover() }()
			Execute(swHost, Tx{Number: 1}, Message{Stack: &sw.stack, Revision: 14, Gas: 2000000}, parentCode)
		}()
		if caught == nil || sw.stack.id != 0 || len(sw.stack.active) != 0 {
			t.Fatalf("swallowed child WB reject did not fail closed: caught=%v id=%d active=%d", caught, sw.stack.id, len(sw.stack.active))
		}
	}

	// 1c. Sibling borrow (no_inline=1) must not be clobbered when second sibling writes storage + returns.
	{
		sib1 := unhex("60aa5f5260205ff3")
		sib2 := unhex("60ef5f5560bb5f5260205ff3")
		parentCode := unhex("5f5f5f5f5f60445af15000")
		sh := &siblingBorrowWBHost{slots: make(map[byte]byte), sib1: sib1, sib2: sib2}
		r := Execute(sh, Tx{Number: 1}, Message{Stack: &sh.stack, Revision: 14, Gas: 2000000}, parentCode)
		if r.Status != 0 || sh.slots[0] != 0xef || sh.firstByte != 0xaa || sh.secondByte != 0xbb {
			t.Fatalf("sibling borrow+WB bad: r=%+v slots=%v b1=%x b2=%x", r, sh.slots, sh.firstByte, sh.secondByte)
		}
	}

	// 2. SSTORE before LOG0 and CALL: Publish must precede LOG/CALL; reject/panic must block LOG/CALL.
	sstoreLog := unhex("60aa5f555f5fa000")            // SSTORE(0,0xaa), LOG0(0,0), STOP
	sstoreCall := unhex("60bb5f555f5f5f5f5f60445af15000") // SSTORE(0,0xbb), CALL(0x44), STOP
	for _, tc := range []struct {
		name  string
		code  []byte
		event string
	}{
		{"log", sstoreLog, "log"},
		{"call", sstoreCall, "call"},
	} {
		h := &coalesceTestHost{slots: make(map[byte]byte)}
		r := Execute(h, Tx{Number: 1}, Message{Stack: &h.stack, Revision: 14, Gas: 2000000}, tc.code)
		if r.Status != 0 || len(h.events) != 2 || h.events[0] != "publish" || h.events[1] != tc.event {
			t.Fatalf("%s ordering bad: r=%+v events=%v", tc.name, r, h.events)
		}
		h2 := &coalesceTestHost{slots: make(map[byte]byte), rejectWB: true}
		var caught any
		func() { defer func() { caught = recover() }(); Execute(h2, Tx{Number: 1}, Message{Stack: &h2.stack, Revision: 14, Gas: 2000000}, tc.code) }()
		if caught == nil || len(h2.events) != 1 || h2.events[0] != "publish" {
			t.Fatalf("%s reject did not block barrier: caught=%v events=%v", tc.name, caught, h2.events)
		}
		tok := new(int)
		h3 := &coalesceTestHost{slots: make(map[byte]byte), panicWB: tok}
		caught = nil
		func() { defer func() { caught = recover() }(); Execute(h3, Tx{Number: 1}, Message{Stack: &h3.stack, Revision: 14, Gas: 2000000}, tc.code) }()
		if caught != tok || len(h3.events) != 1 || h3.events[0] != "publish" {
			t.Fatalf("%s panic did not block barrier: caught=%v events=%v", tc.name, caught, h3.events)
		}
	}

	// 3. RAM-only WARM code-size + 23B prefix hint hit and post-CALL invalidation.
	// EXTCODESIZE(0x44) -> mem[0..32]; EXTCODECOPY(0x44, 0, 23) -> mem[32..55];
	// CALL(0x44) (invalidates hint); EXTCODESIZE(0x44) -> mem[64..96]; RETURN(0, 96).
	codeHint := unhex("60443b5f5260175f602060443c5f5f5f5f5f60445af15060443b60405260605ff3")
	var deleg [23]byte
	deleg[0], deleg[1], deleg[2], deleg[22] = 0xef, 0x01, 0x00, 0x77
	hh := &coalesceTestHost{slots: make(map[byte]byte), hintLen: 23, hintCode23: deleg, hintState: 2}
	r := Execute(hh, Tx{Number: 1}, Message{Stack: &hh.stack, Revision: 14, Gas: 2000000}, codeHint)
	if r.Status != 0 || len(r.Output) != 96 || r.Output[31] != 23 || r.Output[32] != 0xef || r.Output[54] != 0x77 || r.Output[95] != 40 {
		t.Fatalf("warm hint output bad: %+v out=%x", r, r.Output)
	}
	// Pre-CALL EXTCODESIZE, EXTCODECOPY(0,23), and CALL's Prague resolveTarget(size+copy) all hit the hint;
	// CALL invalidates the hint and changes code size to 40 (hintState=0), so post-CALL EXTCODESIZE must query Size live.
	if hh.sizeQueries != 1 || hh.copyQueries != 0 {
		t.Fatalf("warm hint query counts bad: size=%d copy=%d (want 1, 0)", hh.sizeQueries, hh.copyQueries)
	}
	// External Host without warmCodeHinter must always invoke Size/Copy queries.
	extSizes := 0
	ext := &borrowTestHost{onQuery: func(h *borrowTestHost, op int) (Word, uint64) {
		if op == Size {
			extSizes++
		}
		return Word{}, 0
	}}
	if r2 := Execute(ext, Tx{Number: 1}, Message{Stack: &ext.stack, Revision: 14, Gas: 2000000}, unhex("60443b5000")); r2.Status != 0 || extSizes != 1 {
		t.Fatalf("external host skipped Size query: r=%+v sizes=%d", r2, extSizes)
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

// Embed the complete interface so an unexpected callback fails the test.
type slotReadHost struct {
	fullHost
	loads int
	warm  bool
	fault bool
}

func (*slotReadHost) DirectDepth() int       { return 0 }
func (*slotReadHost) AllowsDirectCall() bool { return false }
func (h *slotReadHost) ReadSlotInto(a *Address, k, original, current *Word) int32 {
	h.loads++
	if h.fault {
		panic(h)
	}
	if *a != (Address{19: 7}) || *k != (Word{31: 3}) {
		panic("wrong slot")
	}
	*original = Word{31: 1}
	*current = Word{31: 42}
	if h.warm {
		return 1
	}
	return 0
}

func TestFastStorageRead(t *testing.T) {
	var stack HostStack
	h := new(slotReadHost)
	code := unhex("6003545f5260205ff3")
	run := func() Result {
		return Execute(h, Tx{}, Message{Stack: &stack, To: Address{19: 7}, Gas: 30000, Revision: 14}, code)
	}
	h.fault = true
	func() {
		defer func() {
			if recover() != h {
				t.Fatal("lost storage panic")
			}
		}()
		run()
	}()
	h.fault = false
	cold := run()
	h.warm = true
	warm := run()
	if h.loads != 3 || cold.Status != 0 || warm.Status != 0 || len(cold.Output) != 32 || cold.Output[31] != 42 || !bytepkg.Equal(cold.Output, warm.Output) || warm.Left != cold.Left+2000 || stack.id != 0 || len(stack.active) != 0 {
		t.Fatalf("loads=%d cold=%+v warm=%+v", h.loads, cold, warm)
	}
}
