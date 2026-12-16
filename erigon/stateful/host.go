package stateful

/*
#cgo CFLAGS: -O3
#cgo guillotine_hash_audit CFLAGS: -DGUILLOTINE_HASH_AUDIT
#cgo linux LDFLAGS: -ldl -pthread
#include "host.h"
*/
import "C"
import (
	"fmt"
	"os"
	"runtime"
	"runtime/cgo"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

type Address = [20]byte
type Word = [32]byte

// Lock-free generational slot table replacing global cgo.Handle sync.Map on the
// hot path. Overflow falls back to cgo.Handle tagged with bit 63.
const (
	handleBits     = 10
	handleSlots    = 1 << handleBits
	handleMask     = handleSlots - 1
	handleGenMask  = (uint64(1) << (63 - handleBits)) - 1
	handleFallback = uintptr(1) << 63

	slotInUse    uint64 = 1
	slotActive   uint64 = 2
	slotGenShift        = 2
)

type handleEntry struct {
	stack atomic.Pointer[HostStack]
	_     [56]byte
}

var (
	handleTable  [handleSlots]handleEntry
	handleCursor atomic.Uint64
	handleGen    atomic.Uint64
)

func init() {
	for i := range hostStackPool {
		st := &hostStackPool[i].stack
		st.poolSlot = int32(i) + 1
		st.active = st.inlineActive[:0]
	}
	verifyFastCallABI()
}

func verifyFastCallABI() {
	var cr C.guillotine_fast_call_req_v1
	var gr FastCallCReq
	if unsafe.Sizeof(gr) != C.sizeof_guillotine_fast_call_req_v1 {
		panic("FastCallCReq size mismatch")
	}
	checkR := func(goOff, cOff uintptr, name string) {
		if goOff != cOff {
			panic("FastCallCReq offset mismatch: " + name)
		}
	}
	checkR(unsafe.Offsetof(gr.Kind), unsafe.Offsetof(cr.kind), "kind")
	checkR(unsafe.Offsetof(gr.Flags), unsafe.Offsetof(cr.flags), "flags")
	checkR(unsafe.Offsetof(gr.Depth), unsafe.Offsetof(cr.depth), "depth")
	checkR(unsafe.Offsetof(gr.PragueDelegation), unsafe.Offsetof(cr.prague_delegation), "prague_delegation")
	checkR(unsafe.Offsetof(gr.AvailableGas), unsafe.Offsetof(cr.available_gas), "available_gas")
	checkR(unsafe.Offsetof(gr.RequestedGas), unsafe.Offsetof(cr.requested_gas), "requested_gas")
	checkR(unsafe.Offsetof(gr.ColdSurcharge), unsafe.Offsetof(cr.cold_surcharge), "cold_surcharge")
	checkR(unsafe.Offsetof(gr.WarmDelegateCost), unsafe.Offsetof(cr.warm_delegate_cost), "warm_delegate_cost")
	checkR(unsafe.Offsetof(gr.ColdDelegateCost), unsafe.Offsetof(cr.cold_delegate_cost), "cold_delegate_cost")
	checkR(unsafe.Offsetof(gr.Recipient), unsafe.Offsetof(cr.recipient), "recipient")
	checkR(unsafe.Offsetof(gr.Sender), unsafe.Offsetof(cr.sender), "sender")
	checkR(unsafe.Offsetof(gr.CodeAddress), unsafe.Offsetof(cr.code_address), "code_address")
	checkR(unsafe.Offsetof(gr.Value), unsafe.Offsetof(cr.value), "value")
	checkR(unsafe.Offsetof(gr.InputData), unsafe.Offsetof(cr.input_data), "input_data")
	checkR(unsafe.Offsetof(gr.InputSize), unsafe.Offsetof(cr.input_size), "input_size")
	checkR(unsafe.Offsetof(gr.ExtraGas), unsafe.Offsetof(cr.extra_gas), "extra_gas")
	checkR(unsafe.Offsetof(gr.ForwardedGas), unsafe.Offsetof(cr.forwarded_gas), "forwarded_gas")
	checkR(unsafe.Offsetof(gr.OOG), unsafe.Offsetof(cr.oog), "oog")

	var co C.FastCallCtx
	var goOut FastCallCOut
	if unsafe.Sizeof(goOut)+C.sizeof_Res != C.sizeof_FastCallCtx {
		panic("FastCallCOut size mismatch")
	}
	checkO := func(goOff, cOff uintptr, name string) {
		if goOff != cOff {
			panic("FastCallCOut offset mismatch: " + name)
		}
	}
	checkO(unsafe.Offsetof(goOut.WbAddrPtr), unsafe.Offsetof(co.wb_addr_ptr), "wb_addr_ptr")
	checkO(unsafe.Offsetof(goOut.WbData), unsafe.Offsetof(co.wb_data), "wb_data")
	checkO(unsafe.Offsetof(goOut.CodeDst), unsafe.Offsetof(co.code_dst), "code_dst")
	checkO(unsafe.Offsetof(goOut.CodeCap), unsafe.Offsetof(co.code_cap), "code_cap")
	checkO(unsafe.Offsetof(goOut.CallOut), unsafe.Offsetof(co.call_out), "call_out")
	checkO(unsafe.Offsetof(goOut.CallOutCap), unsafe.Offsetof(co.call_out_cap), "call_out_cap")
	checkO(unsafe.Offsetof(goOut.LogRecs), unsafe.Offsetof(co.log_recs), "log_recs")
	checkO(unsafe.Offsetof(goOut.LogData), unsafe.Offsetof(co.log_data), "log_data")
	checkO(unsafe.Offsetof(goOut.LogDataLen), unsafe.Offsetof(co.log_data_len), "log_data_len")
	checkO(unsafe.Offsetof(goOut.WbCount), unsafe.Offsetof(co.wb_count), "wb_count")
	checkO(unsafe.Offsetof(goOut.PreCommits), unsafe.Offsetof(co.pre_commits), "pre_commits")
	checkO(unsafe.Offsetof(goOut.PendingCommits), unsafe.Offsetof(co.pending_commits), "pending_commits")
	checkO(unsafe.Offsetof(goOut.LogCount), unsafe.Offsetof(co.log_count), "log_count")
	checkO(unsafe.Offsetof(goOut.TryDirect), unsafe.Offsetof(co.try_direct), "try_direct")
	checkO(unsafe.Offsetof(goOut.HasHashedExec), unsafe.Offsetof(co.has_hashed_exec), "has_hashed_exec")
	checkO(unsafe.Offsetof(goOut.FcKnownWarm), unsafe.Offsetof(co.fc_known_warm), "fc_known_warm")
	checkO(unsafe.Offsetof(goOut.DirectReady), unsafe.Offsetof(co.direct_ready), "direct_ready")
	checkO(unsafe.Offsetof(goOut.DirectFlags), unsafe.Offsetof(co.direct_flags), "direct_flags")
	checkO(unsafe.Offsetof(goOut.WbFailed), unsafe.Offsetof(co.wb_failed), "wb_failed")
	checkO(unsafe.Offsetof(goOut.FcFlags), unsafe.Offsetof(co.fc_flags), "fc_flags")
	checkO(unsafe.Offsetof(goOut.HintState), unsafe.Offsetof(co.hint_state), "hint_state")
	checkO(unsafe.Offsetof(goOut.DirectCodeLen), unsafe.Offsetof(co.direct_code_len), "direct_code_len")
	checkO(unsafe.Offsetof(goOut.HintLen), unsafe.Offsetof(co.hint_len), "hint_len")
	checkO(unsafe.Offsetof(goOut.DirectCodeHash), unsafe.Offsetof(co.direct_code_hash), "direct_code_hash")
	checkO(unsafe.Offsetof(goOut.DirectValue), unsafe.Offsetof(co.direct_value), "direct_value")
	checkO(unsafe.Offsetof(goOut.DirectSender), unsafe.Offsetof(co.direct_sender), "direct_sender")
	checkO(unsafe.Offsetof(goOut.DirectRecipient), unsafe.Offsetof(co.direct_recipient), "direct_recipient")
	checkO(unsafe.Offsetof(goOut.DirectCodeAddr), unsafe.Offsetof(co.direct_code_addr), "direct_code_addr")
	checkO(unsafe.Offsetof(goOut.DirectFetchAddr), unsafe.Offsetof(co.direct_fetch_addr), "direct_fetch_addr")
	checkO(unsafe.Offsetof(goOut.FcDelegateAddr), unsafe.Offsetof(co.fc_delegate_addr), "fc_delegate_addr")
	checkO(unsafe.Offsetof(goOut.HintCode23), unsafe.Offsetof(co.hint_code23), "hint_code23")
	if unsafe.Sizeof(goOut) != unsafe.Offsetof(co.result) {
		panic("FastCallCOut result offset mismatch")
	}
}

func acquireHandle(st *HostStack) uintptr {
	if st.poolSlot > 0 {
		poolIdx := uint64(st.poolSlot - 1)
		gen := (st.slotGen + 1) & handleGenMask
		if gen == 0 {
			gen = 1
		}
		st.slotGen = gen
		atomic.StoreUint64(&hostStackPool[poolIdx].state, (gen<<slotGenShift)|slotInUse|slotActive)
		return uintptr((gen << handleBits) | poolIdx)
	}
	return acquireHandleSlow(st)
}

//go:noinline
func acquireHandleSlow(st *HostStack) uintptr {
	gen := handleGen.Add(1) & handleGenMask
	if gen == 0 {
		gen = handleGen.Add(1) & handleGenMask
		if gen == 0 {
			gen = 1
		}
	}
	st.slotGen = gen
	start := handleCursor.Add(1)
	for probe := uint64(0); probe < 32; probe++ {
		idx := (start + probe*17) & handleMask
		if idx < hostStackPoolSlots {
			idx += hostStackPoolSlots
		}
		if handleTable[idx].stack.CompareAndSwap(nil, st) {
			return uintptr((gen << handleBits) | idx)
		}
	}
	return handleFallback | uintptr(cgo.NewHandle(st))
}

func lookupHandle(id uintptr) *HostStack {
	if idx := id & handleMask; idx < hostStackPoolSlots {
		if atomic.LoadUint64(&hostStackPool[idx].state) == ((uint64(id)>>handleBits)<<slotGenShift)|slotInUse|slotActive {
			return &hostStackPool[idx].stack
		}
	}
	return lookupHandleSlow(id)
}

//go:noinline
func lookupHandleSlow(id uintptr) *HostStack {
	if id == 0 {
		panic("zero EVMC handle")
	}
	if id&handleFallback != 0 {
		return cgo.Handle(id &^ handleFallback).Value().(*HostStack)
	}
	idx := id & handleMask
	gen := uint64(id) >> handleBits
	if idx < hostStackPoolSlots {
		panic("stale EVMC handle")
	}
	st := handleTable[idx].stack.Load()
	if st == nil || st.slotGen != gen {
		panic("stale EVMC handle")
	}
	return st
}

func releaseHandle(id uintptr) {
	if id != 0 {
		if idx := id & handleMask; id&handleFallback == 0 && idx < hostStackPoolSlots {
			gen := uint64(id) >> handleBits
			atomic.StoreUint64(&hostStackPool[idx].state, (gen<<slotGenShift)|slotInUse)
			return
		}
		releaseHandleSlow(id)
	}
}

//go:noinline
func releaseHandleSlow(id uintptr) {
	if id&handleFallback != 0 {
		cgo.Handle(id &^ handleFallback).Delete()
		return
	}
	handleTable[id&handleMask].stack.Store(nil)
}

type hostExtras struct {
	h  Host
	w  writer
	wh warmCodeHinter
	ib inputBorrower
	dc directCaller
	fc fastCaller
	tp txProvider
	lb logBatcher
}

type activeEntry struct {
	fh  fullHost
	ext *hostExtras
}

func (a *activeEntry) host() Host {
	if a.fh != nil {
		return a.fh
	}
	return a.ext.h
}

func (a *activeEntry) writer() writer {
	if a.fh != nil {
		return a.fh
	}
	return a.ext.w
}

func (a *activeEntry) direct() directCaller {
	if a.fh != nil {
		return a.fh
	}
	return a.ext.dc
}

func (a *activeEntry) logs() logBatcher {
	if a.fh != nil {
		return a.fh
	}
	return a.ext.lb
}

// One handle spans the synchronous invocation tree. The caller is blocked
// during each child, including when the deep worker runs on another thread.
type HostStack struct {
	id          uintptr
	slotGen     uint64
	poolSlot    int32
	borrowDepth uint16
	borrowOwner uint16
	pinned      bool
	boundRoot   bool
	noHashed    bool
	deep        bool
	wbPhase     bool
	Cancelled   bool

	boundRootFH  fullHost
	active       []activeEntry
	inlineActive [4]activeEntry
	// The active native call is synchronous. No sibling can run concurrently.
	// A panic (including a versioned state conflict) poisons the complete tree.
	// Re-raise it in Go on each return, after native cleanup and synchronous return.
	fault  any
	hashes []Word
	outBuf *[]byte
	bigOut []byte
	pinner runtime.Pinner
	turn   cancellation
	arg    C.ExecArg
	fcReq  FastCallReq
	fcPrep FastCallPrep
}

// HostStackPoolSlots sizes both the stack pool and its paired state hosts.
const HostStackPoolSlots = 64

const hostStackPoolSlots = HostStackPoolSlots

type hostStackPoolSlot struct {
	state uint64 // bit 0 = inUse, bit 1 = handle active, bits 54..2 = generation
	_     [56]byte
	stack HostStack
}

var (
	hostStackPool       [hostStackPoolSlots]hostStackPoolSlot
	hostStackPoolCursor atomic.Uint64
)

// PooledHostStack returns the static HostStack for a pool slot (0..HostStackPoolSlots-1).
func PooledHostStack(slot int) *HostStack {
	return &hostStackPool[slot].stack
}

// BindPooledRootHost permanently associates a static pooled RootHost with its
// paired HostStack slot so depth-0 ExecuteRoot avoids per-call interface writes.
func BindPooledRootHost(slot int, fh RootHost) {
	st := &hostStackPool[slot].stack
	st.inlineActive[0] = activeEntry{fh: fh}
	st.boundRootFH = fh
	st.active = st.inlineActive[:0]
	st.boundRoot = true

}

// BindOverflowRootHost binds a heap overflow HostStack to its RootHost for one call.
func (st *HostStack) BindOverflowRootHost(fh RootHost) {
	st.inlineActive[0] = activeEntry{fh: fh}
	st.active = st.inlineActive[:0]

}

// RootSenderPtr returns a direct pointer to the sender address slot in ExecArg.
func (st *HostStack) RootSenderPtr() *Address {
	return (*Address)(unsafe.Pointer(&st.arg.sender))
}

// RootRecipientPtr returns a direct pointer to the recipient address slot in ExecArg.
func (st *HostStack) RootRecipientPtr() *Address {
	return (*Address)(unsafe.Pointer(&st.arg.recipient))
}

// RootCodeHashPtr returns a direct pointer to the code hash slot in ExecArg.
func (st *HostStack) RootCodeHashPtr() *Word {
	return (*Word)(unsafe.Pointer(&st.arg.code_hash))
}

// NoHashed reports whether the loaded EVMC library lacks hashed code execution.
func (st *HostStack) NoHashed() bool {
	return st.noHashed
}

// TryAcquireRootSlot0 claims static pool slot 0 and activates its handle in
// one atomic CAS, returning (stack, releaseState) or (nil, 0) when contended
// or on generation wraparound.
func TryAcquireRootSlot0() (*HostStack, uint64) {
	slot := &hostStackPool[0]
	if old := atomic.LoadUint64(&slot.state); old&((1<<slotGenShift)-1) == 0 && old < handleGenMask<<slotGenShift {
		next := old + (1 << slotGenShift)
		if atomic.CompareAndSwapUint64(&slot.state, old, next|slotInUse|slotActive) {
			st := &slot.stack
			st.slotGen = next >> slotGenShift
			st.id = uintptr(next << (handleBits - slotGenShift))
			return st, next
		}
	}
	return nil, 0
}

// AcquireRootHostStackSlow is the non-slot-0 / wraparound slow path for root acquisition.
//
//go:noinline
func AcquireRootHostStackSlow(hint uintptr) (*HostStack, int) {
	slot := &hostStackPool[0]
	if old := atomic.LoadUint64(&slot.state); old&slotInUse == 0 {
		nextGen := ((old >> slotGenShift) + 1) & handleGenMask
		if nextGen == 0 {
			nextGen = 1
		}
		if atomic.CompareAndSwapUint64(&slot.state, old, (nextGen<<slotGenShift)|slotInUse|slotActive) {
			st := &slot.stack
			st.slotGen = nextGen
			st.id = uintptr(nextGen << handleBits)
			return st, 0
		}
	}
	return acquireRootHostStackSlow(hint)
}

// ReleaseRootSlot0 releases clean uncancelled static pool slot 0 in one store.
func ReleaseRootSlot0(releaseState uint64) {
	st := &hostStackPool[0].stack
	if st.Cancelled || st.fault != nil {
		releaseRootHostStackSlow(st)
		return
	}
	st.id = 0
	atomic.StoreUint64(&hostStackPool[0].state, releaseState)
}

// AcquireRootHostStack claims a HostStack slot and activates its handle in one
// atomic compare-and-swap, returning the stack and pool slot index (-1 for heap).
func AcquireRootHostStack(hint uintptr) (*HostStack, int) {
	slot := &hostStackPool[0]
	if old := atomic.LoadUint64(&slot.state); old&slotInUse == 0 {
		nextGen := ((old >> slotGenShift) + 1) & handleGenMask
		if nextGen == 0 {
			nextGen = 1
		}
		if atomic.CompareAndSwapUint64(&slot.state, old, (nextGen<<slotGenShift)|slotInUse|slotActive) {
			st := &slot.stack
			st.slotGen = nextGen
			st.id = uintptr(nextGen << handleBits)
			return st, 0
		}
	}
	return acquireRootHostStackSlow(hint)
}

//go:noinline
func acquireRootHostStackSlow(hint uintptr) (*HostStack, int) {
	start := uint64(hint >> 9)
	for i := uint64(0); i < 8; i++ {
		idx := 1 + ((start + i*17) % (hostStackPoolSlots - 1))
		slot := &hostStackPool[idx]
		old := atomic.LoadUint64(&slot.state)
		if old&slotInUse == 0 {
			nextGen := ((old >> slotGenShift) + 1) & handleGenMask
			if nextGen == 0 {
				nextGen = 1
			}
			if atomic.CompareAndSwapUint64(&slot.state, old, (nextGen<<slotGenShift)|slotInUse|slotActive) {
				st := &slot.stack
				st.slotGen = nextGen
				st.id = uintptr((nextGen << handleBits) | idx)
				return st, int(idx)
			}
		}
	}
	st := new(HostStack)
	st.active = st.inlineActive[:0]
	st.id = acquireHandleSlow(st)
	return st, -1
}

// ReleaseRootHostStack deactivates the handle and returns the HostStack slot to
// the pool in a single atomic store.
func ReleaseRootHostStack(st *HostStack) {
	if st != nil && st.poolSlot == 1 && !st.Cancelled && st.fault == nil {
		gen := st.slotGen
		st.id = 0
		atomic.StoreUint64(&hostStackPool[0].state, gen<<slotGenShift)
		return
	}
	releaseRootHostStackSlow(st)
}

//go:noinline
func releaseRootHostStackSlow(st *HostStack) {
	if st == nil {
		return
	}
	if st.poolSlot > 0 {
		idx := st.poolSlot - 1
		gen := st.slotGen
		st.id = 0
		if st.Cancelled {
			st.Cancelled = false
			st.turn = cancellation{}
		}
		if st.fault != nil {
			st.fault = nil
		}
		if st.hashes != nil {
			st.hashes = nil
		}
		if st.bigOut != nil {
			st.bigOut = nil
		}
		if st.outBuf != nil {
			st.outBuf = nil
		}
		atomic.StoreUint64(&hostStackPool[idx].state, gen<<slotGenShift)
		return
	}
	if id := st.id; id != 0 {
		st.id = 0
		releaseHandleSlow(id)
	}
}

// DeactivateRootHandle invalidates the live handle while retaining pool ownership
// (used when a cancelled OCC stack stays attached until RecordDependencyAbort).
func (st *HostStack) DeactivateRootHandle() {
	id := st.id
	if id == 0 {
		return
	}
	st.id = 0
	if st.poolSlot > 0 {
		idx := st.poolSlot - 1
		atomic.StoreUint64(&hostStackPool[idx].state, (st.slotGen<<slotGenShift)|slotInUse)
		return
	}
	releaseHandleSlow(id)
}

func AcquireHostStackFor(hint uintptr) *HostStack {
	slot := &hostStackPool[0]
	old := atomic.LoadUint64(&slot.state)
	if old&slotInUse == 0 && atomic.CompareAndSwapUint64(&slot.state, old, old|slotInUse) {
		st := &slot.stack
		st.slotGen = old >> slotGenShift
		return st
	}
	return acquireHostStackSlow(hint)
}

//go:noinline
func acquireHostStackSlow(hint uintptr) *HostStack {
	start := uint64(hint >> 9)
	for i := uint64(0); i < 8; i++ {
		idx := 1 + ((start + i*17) % (hostStackPoolSlots - 1))
		slot := &hostStackPool[idx]
		old := atomic.LoadUint64(&slot.state)
		if old&slotInUse == 0 && atomic.CompareAndSwapUint64(&slot.state, old, old|slotInUse) {
			st := &slot.stack
			st.slotGen = old >> slotGenShift
			return st
		}
	}
	return new(HostStack)
}

func AcquireHostStack() *HostStack {
	return AcquireHostStackFor(uintptr(hostStackPoolCursor.Add(1)) << 9)
}

// PoolSlot returns the owned hostStackPool index (0..hostStackPoolSlots-1),
// or -1 when this HostStack was heap-allocated outside the static pool.
func (st *HostStack) PoolSlot() int {
	return int(st.poolSlot) - 1
}

// SetWBPhase records whether a fused fast-call callback is currently inside
// writeback publication so guardFastCall attributes panics accurately.
func (st *HostStack) SetWBPhase(v bool) {
	st.wbPhase = v
}

func ReleaseHostStack(st *HostStack) {
	if st == nil || st.poolSlot <= 0 {
		return
	}
	idx := st.poolSlot - 1
	gen := st.slotGen
	st.id = 0
	if st.Cancelled {
		st.Cancelled = false
		st.turn = cancellation{}
	}
	if st.fault != nil {
		st.fault = nil
	}
	if st.hashes != nil {
		st.hashes = nil
	}
	if st.bigOut != nil {
		st.bigOut = nil
	}
	if st.outBuf != nil {
		st.outBuf = nil
	}
	atomic.StoreUint64(&hostStackPool[idx].state, gen<<slotGenShift)
}

func (stack *HostStack) push(h Host) uintptr {
	curLen := len(stack.active)
	if curLen == 0 {
		stack.id = acquireHandle(stack)
		if fh, ok := h.(fullHost); ok {
			stack.inlineActive[0] = activeEntry{fh: fh}
			stack.active = stack.inlineActive[:1]
			return stack.id
		}
		stack.active = stack.inlineActive[:0]
		return stack.pushSlow(h)
	}

	prev := &stack.active[curLen-1]
	if prev.fh != nil {
		if fh, ok := h.(fullHost); ok && prev.fh == fh {
			stack.active = append(stack.active, *prev)
			return stack.id
		}
	} else if prev.ext.h == h {
		stack.active = append(stack.active, *prev)
		return stack.id
	}
	if fh, ok := h.(fullHost); ok {
		stack.active = append(stack.active, activeEntry{fh: fh})
		return stack.id
	}
	return stack.pushSlow(h)
}

//go:noinline
func (stack *HostStack) pushSlow(h Host) uintptr {
	w, _ := h.(writer)
	wh, _ := h.(warmCodeHinter)
	ib, _ := h.(inputBorrower)
	dc, _ := h.(directCaller)
	fc, _ := h.(fastCaller)
	tp, _ := h.(txProvider)
	lb, _ := h.(logBatcher)
	stack.active = append(stack.active, activeEntry{ext: &hostExtras{h: h, w: w, wh: wh, ib: ib, dc: dc, fc: fc, tp: tp, lb: lb}})
	return stack.id
}

func (stack *HostStack) pop() {
	n := len(stack.active) - 1
	e := &stack.active[n]
	e.fh = nil
	if e.ext != nil {
		e.ext = nil
	}
	stack.active = stack.active[:n]
	if n == 0 {
		if cap(stack.active) > len(stack.inlineActive) {
			clear(stack.inlineActive[:])
			stack.active = stack.inlineActive[:0]
		}
		if stack.pinned {
			stack.pinner.Unpin()
			stack.pinned = false
		}
		if stack.fault != nil {
			stack.fault = nil
		}
		if stack.hashes != nil {
			stack.hashes = nil
		}
		if stack.bigOut != nil {
			stack.bigOut = nil
		}
		if stack.outBuf != nil {
			stack.outBuf = nil
		}
		stack.borrowDepth = 0
		stack.borrowOwner = 0
		if stack.boundRoot {
			stack.inlineActive[0] = activeEntry{fh: stack.boundRootFH}

		}
		id := stack.id
		stack.id = 0
		releaseHandle(id)
	}
}

type Message struct {
	Stack                 *HostStack
	Revision              int
	From, To, CodeAddress Address
	Value, Salt           Word
	CodeHash              Word
	HasCodeHash           bool
	Gas                   uint64
	Static, Delegated     bool
	BorrowOutput          bool
	Kind, Depth           int
	Input                 []byte
	OutputBuf             *[]byte
}

type Tx struct {
	Price, Random, Chain, Base, Blob Word
	Origin, Miner                    Address
	Number, Time, Limit              uint64
	Hashes                           []Word
	Reuse                            bool
	Lazy                             bool
}

type Result struct {
	Status  int
	Left    uint64
	Refund  int64
	Output  []byte
	Created Address
}

type Host interface {
	Query(int, Address, Address, Word, Word, uint64, []byte, []Word) (Word, uint64)
	Call(Message) Result
}

const (
	Exists    = C.EXISTS
	Get       = C.GET
	Set       = C.SET
	Balance   = C.BALANCE
	Size      = C.SIZE
	Hash      = C.HASH
	Copy      = C.COPY
	Destroy   = C.DESTROY
	Blockhash = C.BLOCKHASH
	Log       = C.LOG
	Warm      = C.WARM
	Slot      = C.SLOT
	Tload     = C.TLOAD
	Tstore    = C.TSTORE
)

func Bool(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

func Storage(original, current, next Word) uint64 {
	var zero Word
	switch {
	case current == next:
		return 0
	case original == current:
		if original == zero {
			return 1
		}
		if next == zero {
			return 2
		}
		return 3
	case original == zero:
		if next == zero {
			return 7
		}
	case current == zero:
		if original == next {
			return 6
		}
		return 4
	case next == zero:
		return 5
	case original == next:
		return 8
	}
	return 0
}

var emptyBytes = []byte{}

func a(v Address) C.A       { return *(*C.A)(unsafe.Pointer(&v)) }
func w(v Word) C.W          { return *(*C.W)(unsafe.Pointer(&v)) }
func address(v C.A) Address { return *(*Address)(unsafe.Pointer(&v)) }
func word(v C.W) Word       { return *(*Word)(unsafe.Pointer(&v)) }
func ptr(b []byte) *C.uint8_t {
	if len(b) == 0 {
		return nil
	}
	return (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(b)))
}
func copyCBytes(p *C.uint8_t, n C.size_t) []byte {
	if n > 0x7fffffff {
		panic("oversize EVMC output")
	}
	if n == 0 {
		return emptyBytes
	}
	out := make([]byte, int(n))
	copy(out, unsafe.Slice((*byte)(unsafe.Pointer(p)), int(n)))
	return out
}

func borrowCBytes(p *C.uint8_t, n C.size_t) []byte {
	if n > 0x7fffffff {
		panic("oversize EVMC input")
	}
	if n == 0 {
		return emptyBytes
	}
	if p == nil {
		panic("nil EVMC input")
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(p)), int(n))
}

type inputBorrower interface {
	AllowsBorrowedInput() bool
}

type warmCodeHinter interface {
	WarmWithCodeHint(Address) (warm bool, codeSize int, code23 [23]byte, hintState uint8)
}

type DirectCallReq struct {
	To, CodeAddress Address
	Value           Word
	Gas             uint64
	Kind            int
	Static          bool
	Delegated       bool
}

type DirectCallPrep struct {
	Mode              uint8 // 0=fallback to Host.Call, 1=ready to execute in C, 2=completed empty call
	Static            bool
	HasCodeHash       bool
	AllowOmitCode     bool
	Sender, Recipient Address
	CodeAddress       Address
	FetchCodeAddr     Address
	CodeHash          Word
	Value             Word
	Code              []byte
}

type txProvider interface {
	FillTx() Tx
}

type FastCallReq struct {
	Sender, To, CodeAddress Address
	Value                   Word
	AvailableGas            uint64
	RequestedGas            uint64
	ColdSurcharge           uint64
	WarmDelegateCost        uint64
	ColdDelegateCost        uint64
	Kind                    int
	Depth                   int
	Static                  bool
	PragueDelegation        bool
	TryDirect               bool
}

// FastCallPrep is pointer-free so writing it inside pooled HostStack incurs
// zero GC write barriers; direct-call bytecode is returned separately.
type FastCallPrep struct {
	Mode              uint8
	Static            bool
	OOG               bool
	Delegated         bool
	HasDelegate       bool
	HintState         uint8
	HasCodeHash       bool
	AllowOmitCode     bool
	ExtraGas          uint64
	ForwardedGas      uint64
	HintLen           int
	Sender, Recipient Address
	CodeAddress       Address
	FetchCodeAddr     Address
	EffCodeAddr       Address
	DelegateAddr      Address
	HintCode23        [23]byte
	_                 byte
	CodeHash          Word
	Value             Word
}

type fastCaller interface {
	PrepareFastCall(*FastCallReq, *FastCallPrep) []byte
}

type DirectCreateReq struct {
	Value    Word
	Salt     Word
	Gas      uint64
	Kind     int
	InitCode []byte
}

type DirectCreatePrep struct {
	Mode              uint8 // 0=fallback to Host.Call, 1=ready to execute in C, 4=address collision (halt, 0 gas)
	Sender, Recipient Address
	Value             Word
}

type directCreator interface {
	PrepareDirectCreate(DirectCreateReq) DirectCreatePrep
	FinishDirectCreate(code []byte)
}

// RootHost is the full host interface satisfied by Erigon's *stateHost,
// allowing root execution without per-call interface type assertions.
type RootHost = fullHost

const (
	DirectFlagStatic   uint8 = C.DIRECT_FLAG_STATIC
	DirectFlagCallZero uint8 = C.DIRECT_FLAG_CALL_ZERO
	DirectFlagValZero  uint8 = C.DIRECT_FLAG_VAL_ZERO
	DirectFlagHasHash  uint8 = C.DIRECT_FLAG_HAS_HASH
	DirectFlagOmitCode uint8 = C.DIRECT_FLAG_OMIT_CODE
	DirectFlagCodeHeap uint8 = C.DIRECT_FLAG_CODE_HEAP
	DirectFlagCodePin  uint8 = C.DIRECT_FLAG_CODE_PIN

	FcFlagHasDelegate   uint8 = C.FC_FLAG_HAS_DELEGATE
	FcFlagEmptyOK       uint8 = C.FC_FLAG_EMPTY_OK
	FcFlagCallOutInline uint8 = C.FC_FLAG_CALL_OUT_INLINE
	FcFlagDelegated     uint8 = C.FC_FLAG_DELEGATED
)

// FastCallCReq mirrors C.guillotine_fast_call_req_v1 (192 bytes) for zero-copy Go access.
type FastCallCReq struct {
	Kind             int32
	Flags            uint32
	Depth            int32
	PragueDelegation uint32
	AvailableGas     uint64
	RequestedGas     uint64
	ColdSurcharge    uint64
	WarmDelegateCost uint64
	ColdDelegateCost uint64
	Recipient        Address
	Sender           Address
	CodeAddress      Address
	_                [4]byte
	Value            Word
	InputData        uintptr
	InputSize        uintptr
	ExtraGas         uint64
	ForwardedGas     uint64
	OOG              uint8
	_                [7]byte
}

// FastCallCOut mirrors C.FastCallCtx (up to result) for zero-copy Go access.
type FastCallCOut struct {
	WbAddrPtr       uintptr
	WbData          uintptr
	CodeDst         uintptr
	CodeCap         uintptr
	CallOut         uintptr
	CallOutCap      uintptr
	LogRecs         uintptr
	LogData         uintptr
	LogDataLen      uintptr
	WbCount         int32
	PreCommits      int32
	PendingCommits  int32
	LogCount        int32
	TryDirect       uint8
	HasHashedExec   uint8
	FcKnownWarm     uint8
	DirectReady     uint8
	DirectFlags     uint8
	WbFailed        uint8
	FcFlags         uint8
	HintState       uint8
	DirectCodeLen   uintptr
	HintLen         uintptr
	DirectCodeHash  Word
	DirectValue     Word
	DirectSender    Address
	DirectRecipient Address
	DirectCodeAddr  Address
	DirectFetchAddr Address
	FcDelegateAddr  Address
	HintCode23      [23]byte
	_               [5]byte
}

type fullHost interface {
	Host
	writer
	warmCodeHinter
	inputBorrower
	directCaller
	directCreator
	fastCaller
	txProvider
	logBatcher
	PublishAndPrepareFastCall(wbAddr Address, wbRecords []Change, req *FastCallReq, prep *FastCallPrep) (code []byte, wbOK bool)
	PublishAndReadSlot(wbAddr Address, wbRecords []Change, addr Address, key Word) (orig, cur Word, warm, ok bool)
	ReadSlotPtr(addr *Address, key *Word, origOut, curOut *Word) int32
	PublishPtr(addr *Address, changes []Change) bool
	PublishAndReadSlotPtr(wbAddr *Address, wbRecords []Change, addr *Address, key *Word, origOut, curOut *Word) int32
	PublishAndPrepareFastCallDirect(wbAddr *Address, wbData *Change, wbCount int32, req *FastCallCReq, out *FastCallCOut) (code []byte, wbOK bool)
}

type directCaller interface {
	AllowsDirectCall() bool
	DirectDepth() int
	PrepareDirectCall(DirectCallReq) DirectCallPrep
	CommitDirect(n int)
	RevertDirect(innerCommits int)
	UnwindDirect(baseDepth int, stack *HostStack)
}

func (st *HostStack) RecordAbortedFrame(codeLen int, gas uint64, depth int) {
	st.turn.Frames = append(st.turn.Frames, abortedFrame{codeLen, gas, depth + 1, -1, location()})
	atomic.AddUint64(&poisonedFrames, 1)
	atomic.AddUint64(&cancelledInternal, 1)
}

type LogRecord struct {
	Addr       Address
	DataOff    uint32
	DataLen    uint32
	TopicCount uint8
	_          [3]byte
	Topics     [4]Word
}

type logBatcher interface {
	PublishLogs(recs []LogRecord, data []byte)
}

//go:noinline
func (st *HostStack) flushLogsSlice(recs *C.LogRec, n int, data *C.uint8_t, dataLen int) (ok bool) {
	if n <= 0 || n > C.HOST_LOG_INLINE || recs == nil || dataLen < 0 || dataLen > C.HOST_LOG_DATA_CAP ||
		(dataLen > 0 && data == nil) || unsafe.Sizeof(LogRecord{}) != C.sizeof_LogRec {
		return false
	}
	active := &st.active[len(st.active)-1]
	fh := active.fh
	var lb logBatcher
	if fh == nil {
		lb = active.ext.lb
		if lb == nil {
			return false
		}
	}
	defer func() {
		if x := recover(); x != nil {
			st.poison(x, "query_11")
			ok = false
		}
	}()
	recSlice := unsafe.Slice((*LogRecord)(unsafe.Pointer(recs)), n)
	var dataSlice []byte
	if dataLen > 0 {
		dataSlice = unsafe.Slice((*byte)(unsafe.Pointer(data)), dataLen)
	}
	if fh != nil {
		fh.PublishLogs(recSlice, dataSlice)
	} else {
		lb.PublishLogs(recSlice, dataSlice)
	}
	return true
}

//go:noinline
func (st *HostStack) flushWBSlice(addr Address, data *C.uint8_t, n int) (ok bool) {
	if n <= 0 || n > C.HOST_WB_INLINE || data == nil || unsafe.Sizeof(Change{}) != C.HOST_WB_REC {
		return false
	}
	active := &st.active[len(st.active)-1]
	fh := active.fh
	var w writer
	if fh == nil {
		w = active.ext.w
		if w == nil {
			return false
		}
	}
	defer func() {
		if x := recover(); x != nil {
			st.poison(x, "apply")
			atomic.AddUint64(&poisonedStorage, 1)
			ok = false
		}
	}()
	records := unsafe.Slice((*Change)(unsafe.Pointer(data)), n)
	if fh != nil {
		return fh.Publish(addr, records)
	}
	return w.Publish(addr, records)
}

var poisonedTrees, poisonedFrames, poisonedStorage, cancelledInternal, cancelledOther uint64

// stdout and stderr are duped to the same private regular file. Sample
// the byte offset without writing anything or changing the file position.
type abortedFrame struct {
	Size   int
	Gas    uint64
	Depth  int
	Status int
	End    int64
}
type cancellation struct {
	Begin      int64
	Kind       string
	Frames     []abortedFrame
	Block      uint64
	Tx         int
	Version    int
	Dependency int
}

var canceled []cancellation
var ledgerMu sync.Mutex

func location() int64 {
	n, err := os.Stderr.Seek(0, 1)
	if err != nil {
		return -1
	}
	return n
}

func (st *HostStack) Acknowledge(b uint64, t, v, d int) {
	x := st.turn
	x.Block = b
	x.Tx = t
	x.Version = v
	x.Dependency = d
	ledgerMu.Lock()
	canceled = append(canceled, x)
	ledgerMu.Unlock()
	st.turn = cancellation{}
}

func (st *HostStack) poison(x any, kind string) {
	if st.fault == nil {
		st.turn = cancellation{Begin: location(), Kind: kind}
		st.fault = x
		st.Cancelled = true
		atomic.AddUint64(&poisonedTrees, 1)
	}
}

//go:noinline
func (st *HostStack) guardQueryPanic(x any, q *C.Query, prevBorrow uint16, isCall bool) {
	if x != nil {
		st.poison(x, fmt.Sprintf("query_%d", int(q.op)))
	}
	if isCall {
		if n := len(st.active); n > 0 && n <= 0xffff && st.borrowOwner == uint16(n) {
			st.borrowOwner = 0
		}
		st.borrowDepth = prevBorrow
	}
	if st.fault != nil {
		// No callback after the first fault may mutate the host. The native
		// result will be discarded. In particular COPY must never return its
		// input offset as a length after a fault.
		q.n = 0
		q.v = C.W{}
		if q.op == C.CALL || q.op == C.FAST_CALL {
			q.result.status_code = -1
			q.result.output_size = 0
			q.call_out_inline = 0
			q.direct_ready = 0
		}
	}
}

//go:noinline
func (st *HostStack) guardFastCallPanic(x any, fc *C.FastCallCtx, prevBorrow uint16) {
	wbPhase := st.wbPhase
	st.wbPhase = false
	if x != nil {
		if wbPhase {
			st.poison(x, "apply")
			atomic.AddUint64(&poisonedStorage, 1)
		} else {
			st.poison(x, "query_16")
		}
	}
	if n := len(st.active); n > 0 && n <= 0xffff && st.borrowOwner == uint16(n) {
		st.borrowOwner = 0
	}
	st.borrowDepth = prevBorrow
	if st.fault != nil {
		if wbPhase {
			fc.wb_failed = 1
		}
		fc.result = C.Res{status_code: -1}
		fc.fc_flags &^= C.FC_FLAG_CALL_OUT_INLINE
		fc.direct_ready = 0
	}
}

//go:noinline
func (stack *HostStack) fastCallAbortOrNil(req *C.guillotine_fast_call_req_v1, fc *C.FastCallCtx) {
	if stack.fault != nil {
		fc.result = C.Res{status_code: -1}
		fc.fc_flags &^= C.FC_FLAG_CALL_OUT_INLINE
		fc.direct_ready = 0
		return
	}
	panic("nil fast call request")
}

//go:noinline
func failFastCallWB(fc *C.FastCallCtx) {
	fc.wb_failed = 1
	fc.result = C.Res{status_code: -1}
}

//go:noinline
func (stack *HostStack) finishFastCallCode(fc *C.FastCallCtx, directCode []byte) {
	n := len(directCode)
	if n > 256 {
		p := unsafe.SliceData(directCode)
		stack.pinner.Pin(p)
		stack.pinned = true
		fc.code_dst = (*C.uint8_t)(unsafe.Pointer(p))
		fc.direct_flags |= C.DIRECT_FLAG_CODE_PIN
		return
	}
	var dst *C.uint8_t
	if n <= int(fc.code_cap) && fc.code_dst != nil {
		dst = fc.code_dst
	} else {
		p := C.malloc(C.size_t(n))
		if p == nil {
			panic("EVMC direct code allocation failed")
		}
		dst = (*C.uint8_t)(p)
		fc.code_dst = dst
		fc.direct_flags |= C.DIRECT_FLAG_CODE_HEAP
	}
	copy(unsafe.Slice((*byte)(unsafe.Pointer(dst)), n), directCode)
}

//go:noinline
func (stack *HostStack) finishFastCallNonDirect(fh fullHost, ext *hostExtras, req *C.guillotine_fast_call_req_v1, fc *C.FastCallCtx, prevBorrow uint16) {
	fc.result = C.Res{}
	if fc.fc_flags&C.FC_FLAG_EMPTY_OK != 0 {
		fc.result.gas_left = C.int64_t(req.forwarded_gas)
		return
	}
	effCode := *(*Address)(unsafe.Pointer(&fc.direct_code_addr))
	delegated := fc.fc_flags&C.FC_FLAG_DELEGATED != 0
	canBorrowCall := req.kind == C.EVMC_CALL || req.kind == C.EVMC_DELEGATECALL || req.kind == C.EVMC_CALLCODE
	if canBorrowCall && len(stack.active) <= 0xffff {
		stack.borrowDepth = uint16(len(stack.active))
	} else {
		stack.borrowDepth = 0
	}
	var input []byte
	if req.input_size == 0 {
		input = emptyBytes
	} else if canBorrowCall && (fh != nil && fh.AllowsBorrowedInput() || fh == nil && ext.ib != nil && ext.ib.AllowsBorrowedInput()) {
		input = borrowCBytes(req.input_data, req.input_size)
	} else {
		input = copyCBytes(req.input_data, req.input_size)
	}
	var h Host
	if fh != nil {
		h = fh
	} else {
		h = ext.h
	}
	r := h.Call(Message{
		From:        address(req.sender),
		To:          address(req.recipient),
		CodeAddress: effCode,
		Value:       word(req.value),
		Gas:         uint64(req.forwarded_gas),
		Kind:        int(req.kind),
		Depth:       int(req.depth),
		Static:      req.flags&1 != 0,
		Delegated:   delegated,
		Input:       input,
	})
	if n := len(stack.active); n > 0 && n <= 0xffff && stack.borrowOwner == uint16(n) {
		stack.borrowOwner = 0
	}
	stack.borrowDepth = prevBorrow
	if stack.fault != nil {
		fc.result = C.Res{status_code: -1}
		fc.fc_flags &^= C.FC_FLAG_CALL_OUT_INLINE
		fc.direct_ready = 0
		return
	}
	fc.result.status_code = C.enum_evmc_status_code(r.Status)
	fc.result.gas_left = C.int64_t(r.Left)
	fc.result.gas_refund = C.int64_t(r.Refund)
	fc.result.create_address = a(r.Created)
	if n := len(r.Output); n > 0 {
		fc.result.output_size = C.size_t(n)
		if n <= int(fc.call_out_cap) && fc.call_out != nil {
			copy(unsafe.Slice((*byte)(unsafe.Pointer(fc.call_out)), n), r.Output)
			fc.fc_flags |= C.FC_FLAG_CALL_OUT_INLINE
		} else {
			fc.result.output_data = (*C.uint8_t)(C.CBytes(r.Output))
		}
	}
}

//go:noinline
func (stack *HostStack) fillFastCallFromDirectPrep(fc *C.FastCallCtx, dp *DirectCallPrep) {
	n := len(dp.Code)
	var dflags uint8
	if dp.Static {
		dflags |= DirectFlagStatic
	}
	if dp.HasCodeHash {
		fc.direct_code_hash = w(dp.CodeHash)
		fc.direct_fetch_addr = a(dp.FetchCodeAddr)
		dflags |= DirectFlagHasHash
	}
	fc.direct_code_len = C.size_t(n)
	fc.direct_sender = a(dp.Sender)
	fc.direct_recipient = a(dp.Recipient)
	fc.direct_code_addr = a(dp.CodeAddress)
	fc.direct_value = w(dp.Value)
	if n > 256 && fc.has_hashed_exec != 0 && dp.HasCodeHash && dp.AllowOmitCode {
		fc.direct_flags = C.uint8_t(dflags | DirectFlagOmitCode)
	} else {
		fc.direct_flags = C.uint8_t(dflags)
		stack.finishFastCallCode(fc, dp.Code)
	}
	fc.direct_ready = 1
}

//go:noinline
func (stack *HostStack) goFastCallSlow(req *C.guillotine_fast_call_req_v1, fc *C.FastCallCtx, prevBorrow uint16) {
	active := &stack.active[len(stack.active)-1]
	fh := active.fh
	if fc.pre_commits != 0 {
		if fh != nil {
			fh.CommitDirect(int(fc.pre_commits))
		} else {
			dc := active.ext.dc
			if dc == nil {
				panic("unexpected direct commit")
			}
			dc.CommitDirect(int(fc.pre_commits))
		}
	}
	if fc.wb_count != 0 {
		cnt := int(fc.wb_count)
		if cnt <= 0 || cnt > C.HOST_WB_INLINE || fc.wb_addr_ptr == nil || fc.wb_data == nil || (fh == nil && active.ext.w == nil) || unsafe.Sizeof(Change{}) != C.HOST_WB_REC {
			failFastCallWB(fc)
			return
		}
		records := unsafe.Slice((*Change)(unsafe.Pointer(fc.wb_data)), cnt)
		wbAddr := (*Address)(unsafe.Pointer(fc.wb_addr_ptr))
		stack.wbPhase = true
		var ok bool
		if fh != nil {
			ok = fh.PublishPtr(wbAddr, records)
		} else {
			ok = active.ext.w.Publish(*wbAddr, records)
		}
		stack.wbPhase = false
		if !ok {
			failFastCallWB(fc)
			return
		}
	}
	if fc.pending_commits != 0 {
		if fh != nil {
			fh.CommitDirect(int(fc.pending_commits))
		} else {
			dc := active.ext.dc
			if dc == nil {
				panic("unexpected direct commit")
			}
			dc.CommitDirect(int(fc.pending_commits))
		}
	}
	if fc.log_count != 0 {
		if !stack.flushLogsSlice(fc.log_recs, int(fc.log_count), fc.log_data, int(fc.log_data_len)) {
			failFastCallWB(fc)
			return
		}
	}
	if fh != nil {
		creq := (*FastCallCReq)(unsafe.Pointer(req))
		cout := (*FastCallCOut)(unsafe.Pointer(fc))
		directCode, _ := fh.PublishAndPrepareFastCallDirect(nil, nil, 0, creq, cout)
		if fc.direct_ready != 0 {
			if len(directCode) != 0 {
				stack.finishFastCallCode(fc, directCode)
			}
			return
		}
		if req.oog == 0 {
			stack.finishFastCallNonDirect(fh, nil, req, fc, prevBorrow)
		}
		return
	}
	if fc.fc_known_warm != 0 {
		rem := uint64(req.available_gas)
		maxFwd := rem - rem/64
		fwd := uint64(req.requested_gas)
		if fwd > maxFwd {
			fwd = maxFwd
		}
		req.extra_gas = 0
		req.forwarded_gas = C.uint64_t(fwd)
		req.oog = 0
		if fc.try_direct != 0 && active.ext.dc != nil {
			dp := active.ext.dc.PrepareDirectCall(DirectCallReq{
				To:          address(req.recipient),
				CodeAddress: address(req.code_address),
				Value:       word(req.value),
				Gas:         fwd,
				Kind:        int(req.kind),
				Static:      req.flags&1 != 0,
			})
			if dp.Mode == 1 {
				stack.fillFastCallFromDirectPrep(fc, &dp)
				return
			}
			if dp.Mode == 2 {
				fc.fc_flags |= C.FC_FLAG_EMPTY_OK
				fc.result = C.Res{gas_left: C.int64_t(fwd)}
				return
			}
		}
		fc.direct_code_addr = req.code_address
		stack.finishFastCallNonDirect(nil, active.ext, req, fc, prevBorrow)
		return
	}
	prep := &stack.fcPrep
	*prep = FastCallPrep{}
	var directCode []byte
	if active.ext.fc != nil {
		fcReq := &stack.fcReq
		*fcReq = FastCallReq{
			Sender:           address(req.sender),
			To:               address(req.recipient),
			CodeAddress:      address(req.code_address),
			Value:            word(req.value),
			AvailableGas:     uint64(req.available_gas),
			RequestedGas:     uint64(req.requested_gas),
			ColdSurcharge:    uint64(req.cold_surcharge),
			WarmDelegateCost: uint64(req.warm_delegate_cost),
			ColdDelegateCost: uint64(req.cold_delegate_cost),
			Kind:             int(req.kind),
			Depth:            int(req.depth),
			Static:           req.flags&1 != 0,
			PragueDelegation: req.prague_delegation != 0,
			TryDirect:        fc.try_direct != 0,
		}
		directCode = active.ext.fc.PrepareFastCall(fcReq, prep)
	} else {
		fillFastCallFallback(active.ext.h, req, prep)
	}
	req.extra_gas = C.uint64_t(prep.ExtraGas)
	if prep.OOG {
		req.oog = 1
		fc.result = C.Res{status_code: C.EVMC_OUT_OF_GAS}
		return
	}
	req.forwarded_gas = C.uint64_t(prep.ForwardedGas)
	req.oog = 0
	if prep.HintState != 0 {
		fc.hint_len = C.size_t(prep.HintLen)
		fc.hint_state = C.uint8_t(prep.HintState)
		if prep.HintState == 2 {
			*(*[23]byte)(unsafe.Pointer(&fc.hint_code23[0])) = prep.HintCode23
		}
	}
	if prep.HasDelegate {
		fc.fc_flags |= C.FC_FLAG_HAS_DELEGATE
		fc.fc_delegate_addr = a(prep.DelegateAddr)
	}
	if prep.Mode == 1 {
		dp := DirectCallPrep{
			Mode:          1,
			Static:        prep.Static,
			HasCodeHash:   prep.HasCodeHash,
			AllowOmitCode: prep.AllowOmitCode,
			Sender:        prep.Sender,
			Recipient:     prep.Recipient,
			CodeAddress:   prep.CodeAddress,
			FetchCodeAddr: prep.FetchCodeAddr,
			CodeHash:      prep.CodeHash,
			Value:         prep.Value,
			Code:          directCode,
		}
		stack.fillFastCallFromDirectPrep(fc, &dp)
		return
	}
	if prep.Mode == 2 {
		fc.fc_flags |= C.FC_FLAG_EMPTY_OK
		fc.result = C.Res{gas_left: C.int64_t(prep.ForwardedGas)}
		return
	}
	fc.direct_code_addr = a(prep.EffCodeAddr)
	if prep.Delegated {
		fc.fc_flags |= C.FC_FLAG_DELEGATED
	}
	stack.finishFastCallNonDirect(nil, active.ext, req, fc, prevBorrow)
}

//go:noinline
func (stack *HostStack) topFullHostSlow() fullHost {
	return stack.active[len(stack.active)-1].fh
}

//export goFastCall
func goFastCall(id C.uintptr_t, req *C.guillotine_fast_call_req_v1, fc *C.FastCallCtx) {
	uid := uintptr(id)
	var stack *HostStack
	if idx := uid & handleMask; idx < hostStackPoolSlots &&
		atomic.LoadUint64(&hostStackPool[idx].state) == ((uint64(uid)>>handleBits)<<slotGenShift)|slotInUse|slotActive {
		stack = &hostStackPool[idx].stack
	} else {
		stack = lookupHandleSlow(uid)
	}
	prevBorrow := stack.borrowDepth
	stack.wbPhase = false
	done := false
	defer func() {
		if !done {
			stack.guardFastCallPanic(recover(), fc, prevBorrow)
		}
	}()
	if stack.fault != nil || req == nil {
		stack.fastCallAbortOrNil(req, fc)
		done = true
		return
	}
	var fh fullHost
	if len(stack.active) == 1 {
		fh = stack.active[0].fh
	} else {
		fh = stack.topFullHostSlow()
	}
	if fh != nil && (fc.pre_commits|fc.pending_commits|fc.log_count) == 0 {
		cnt := int32(fc.wb_count)
		var wbAddr *Address
		var wbData *Change
		if cnt != 0 {
			if cnt <= 0 || cnt > C.HOST_WB_INLINE || fc.wb_addr_ptr == nil || fc.wb_data == nil || unsafe.Sizeof(Change{}) != C.HOST_WB_REC {
				failFastCallWB(fc)
				done = true
				return
			}
			wbAddr = (*Address)(unsafe.Pointer(fc.wb_addr_ptr))
			wbData = (*Change)(unsafe.Pointer(fc.wb_data))
		}
		directCode, wbOK := fh.PublishAndPrepareFastCallDirect(wbAddr, wbData, cnt, (*FastCallCReq)(unsafe.Pointer(req)), (*FastCallCOut)(unsafe.Pointer(fc)))
		if !wbOK {
			failFastCallWB(fc)
			done = true
			return
		}
		if fc.direct_ready != 0 {
			if len(directCode) != 0 {
				stack.finishFastCallCode(fc, directCode)
			}
			done = true
			return
		}
		if req.oog == 0 {
			stack.finishFastCallNonDirect(fh, nil, req, fc, prevBorrow)
		}
		done = true
		return
	}
	stack.goFastCallSlow(req, fc, prevBorrow)
	done = true
}

//go:noinline
func fillFastCallFallback(h Host, req *C.guillotine_fast_call_req_v1, prep *FastCallPrep) {
	target := address(req.code_address)
	_, wn := h.Query(Warm, target, Address{}, Word{}, Word{}, 0, nil, nil)
	var extra uint64
	if wn == 0 {
		extra = uint64(req.cold_surcharge)
	}
	effCode := target
	delegated := false
	if req.prague_delegation != 0 {
		_, sz := h.Query(Size, target, Address{}, Word{}, Word{}, 0, nil, nil)
		if sz == 23 {
			var b [23]byte
			_, cn := h.Query(Copy, target, Address{}, Word{}, Word{}, 0, b[:], nil)
			if cn == 23 && b[0] == 0xef && b[1] == 0x01 && b[2] == 0x00 {
				var del Address
				copy(del[:], b[3:23])
				_, dwn := h.Query(Warm, del, Address{}, Word{}, Word{}, 0, nil, nil)
				dcost := uint64(req.cold_delegate_cost)
				if dwn != 0 {
					dcost = uint64(req.warm_delegate_cost)
				}
				if extra > ^uint64(0)-dcost {
					extra = ^uint64(0)
				} else {
					extra += dcost
				}
				prep.HasDelegate = true
				prep.DelegateAddr = del
				if del != effCode {
					delegated = true
					effCode = del
				}
			}
		}
	}
	prep.ExtraGas = extra
	if extra > uint64(req.available_gas) {
		prep.OOG = true
	} else {
		rem := uint64(req.available_gas) - extra
		maxFwd := rem - rem/64
		fwd := uint64(req.requested_gas)
		if fwd > maxFwd {
			fwd = maxFwd
		}
		prep.ForwardedGas = fwd
		prep.Delegated = delegated
		prep.EffCodeAddr = effCode
	}
}

//export goState
func goState(id C.uintptr_t, q *C.Query) {
	stack := lookupHandle(uintptr(id))
	prevBorrow := stack.borrowDepth
	isCall := q.op == C.CALL || q.op == C.FAST_CALL
	done := false
	defer func() {
		if !done {
			stack.guardQueryPanic(recover(), q, prevBorrow, isCall)
		}
	}()
	if stack.fault != nil {
		return
	}
	active := &stack.active[len(stack.active)-1]
	if q.pre_commits != 0 {
		dc := active.direct()
		if dc == nil {
			panic("unexpected direct commit")
		}
		dc.CommitDirect(int(q.pre_commits))
	}
	if q.wb_count != 0 {
		if !stack.flushWBSlice(address(q.wb_addr), q.wb_data, int(q.wb_count)) {
			q.wb_failed = 1
			if isCall {
				q.result.status_code = -1
			}
			done = stack.fault == nil
			return
		}
	}
	if q.pending_commits != 0 {
		dc := active.direct()
		if dc == nil {
			panic("unexpected direct commit")
		}
		dc.CommitDirect(int(q.pending_commits))
	}
	if q.log_count != 0 {
		if !stack.flushLogsSlice(q.log_recs, int(q.log_count), q.log_data, int(q.log_data_len)) {
			q.wb_failed = 1
			if isCall {
				q.result.status_code = -1
			}
			done = stack.fault == nil
			return
		}
	}
	h := active.host()
	if q.op == C.TXCTX {
		var tp txProvider
		if active.fh != nil {
			tp = active.fh
		} else {
			tp = active.ext.tp
		}
		if tp == nil {
			panic("unexpected lazy tx context")
		}
		t := tp.FillTx()
		if t.Number > 1<<63-1 || t.Time > 1<<63-1 || t.Limit > 1<<63-1 {
			panic("EVMC block context exceeds int64")
		}
		if q.tx_out == nil {
			panic("nil tx_out")
		}
		*q.tx_out = C.TxVal{
			price:  w(t.Price),
			origin: a(t.Origin),
			miner:  a(t.Miner),
			number: C.int64_t(t.Number),
			time:   C.int64_t(t.Time),
			limit:  C.int64_t(t.Limit),
			random: w(t.Random),
			chain:  w(t.Chain),
			base:   w(t.Base),
			blob:   w(t.Blob),
			count:  C.size_t(len(stack.hashes)),
		}
		done = true
		return
	}
	if q.op == C.CALL {
		m := q.msg
		if m.gas < 0 {
			panic("negative child gas")
		}
		if q.try_direct != 0 {
			if m.kind == C.EVMC_CREATE || m.kind == C.EVMC_CREATE2 {
				if active.fh != nil {
					var initCode []byte
					if m.input_size > 0 {
						initCode = borrowCBytes(m.input_data, m.input_size)
					}
					prep := active.fh.PrepareDirectCreate(DirectCreateReq{
						Value:    word(m.value),
						Salt:     word(m.create2_salt),
						Gas:      uint64(m.gas),
						Kind:     int(m.kind),
						InitCode: initCode,
					})
					if prep.Mode == 4 {
						q.result.status_code = C.EVMC_FAILURE
						q.result.gas_left = 0
						done = true
						return
					}
					if prep.Mode == 1 {
						q.direct_sender = a(prep.Sender)
						q.direct_recipient = a(prep.Recipient)
						q.direct_code_addr = a(prep.Recipient)
						q.direct_value = w(prep.Value)
						q.direct_ready = 1
						done = true
						return
					}
				}
			} else if dc := active.direct(); dc != nil {
				prep := dc.PrepareDirectCall(DirectCallReq{
					To:          address(m.recipient),
					CodeAddress: address(m.code_address),
					Value:       word(m.value),
					Gas:         uint64(m.gas),
					Kind:        int(m.kind),
					Static:      m.flags&1 != 0,
					Delegated:   m.flags&2 != 0,
				})
				if prep.Mode == 2 {
					q.result.status_code = 0
					q.result.gas_left = m.gas
					done = true
					return
				}
				if prep.Mode == 1 {
					n := len(prep.Code)
					if prep.HasCodeHash {
						q.direct_code_hash = w(prep.CodeHash)
						q.direct_fetch_addr = a(prep.FetchCodeAddr)
						q.direct_has_hash = 1
					}
					if n > 256 {
						if q.has_hashed_exec != 0 && prep.HasCodeHash && prep.AllowOmitCode {
							q.code_dst = nil
							q.code_pinned = 0
						} else {
							p := unsafe.SliceData(prep.Code)
							stack.pinner.Pin(p)
							stack.pinned = true

							q.code_dst = (*C.uint8_t)(unsafe.Pointer(p))
							q.code_pinned = 1
						}
					} else {
						var dst *C.uint8_t
						if n <= int(q.code_cap) && q.code_dst != nil {
							dst = q.code_dst
						} else {
							p := C.malloc(C.size_t(n))
							if p == nil {
								panic("EVMC direct code allocation failed")
							}
							dst = (*C.uint8_t)(p)
							q.code_dst = dst
							q.code_heap = 1
						}
						copy(unsafe.Slice((*byte)(unsafe.Pointer(dst)), n), prep.Code)
					}
					q.direct_code_len = C.size_t(n)
					q.direct_sender = a(prep.Sender)
					q.direct_recipient = a(prep.Recipient)
					q.direct_code_addr = a(prep.CodeAddress)
					q.direct_value = w(prep.Value)
					if prep.Static {
						q.direct_static = 1
					}
					q.direct_ready = 1
					done = true
					return
				}
			}
		}
		canBorrowCall := m.kind == C.EVMC_CALL || m.kind == C.EVMC_DELEGATECALL || m.kind == C.EVMC_CALLCODE
		if canBorrowCall && len(stack.active) <= 0xffff {
			stack.borrowDepth = uint16(len(stack.active))

		} else {
			stack.borrowDepth = 0
		}
		var input []byte
		if m.input_size == 0 {
			input = emptyBytes
		} else if (canBorrowCall || m.kind == C.EVMC_CREATE || m.kind == C.EVMC_CREATE2) &&
			(active.fh != nil && active.fh.AllowsBorrowedInput() || active.fh == nil && active.ext.ib != nil && active.ext.ib.AllowsBorrowedInput()) {
			input = borrowCBytes(m.input_data, m.input_size)
		} else {
			input = copyCBytes(m.input_data, m.input_size)
		}
		r := h.Call(Message{
			From:        address(m.sender),
			To:          address(m.recipient),
			CodeAddress: address(m.code_address),
			Value:       word(m.value),
			Salt:        word(m.create2_salt),
			Gas:         uint64(m.gas),
			Kind:        int(m.kind),
			Depth:       int(m.depth),
			Static:      m.flags&1 != 0,
			Delegated:   m.flags&2 != 0,
			Input:       input,
		})
		if n := len(stack.active); n > 0 && n <= 0xffff && stack.borrowOwner == uint16(n) {
			stack.borrowOwner = 0
		}
		stack.borrowDepth = prevBorrow
		if stack.fault != nil {
			return
		}
		q.result.status_code = C.enum_evmc_status_code(r.Status)
		q.result.gas_left = C.int64_t(r.Left)
		q.result.gas_refund = C.int64_t(r.Refund)
		q.result.create_address = a(r.Created)
		if n := len(r.Output); n > 0 {
			q.result.output_size = C.size_t(n)
			if n <= int(q.call_out_cap) && q.call_out != nil {
				copy(unsafe.Slice((*byte)(unsafe.Pointer(q.call_out)), n), r.Output)
				q.call_out_inline = 1
			} else {
				q.result.output_data = (*C.uint8_t)(C.CBytes(r.Output))
			}
		}
		done = true
		return
	}
	if q.op == C.WARM {
		var wh warmCodeHinter
		if active.fh != nil {
			wh = active.fh
		} else {
			wh = active.ext.wh
		}
		if wh != nil {
			warm, sz, code23, state := wh.WarmWithCodeHint(address(q.a))
			q.n = C.uint64_t(Bool(warm))
			if state != 0 {
				q.hint_len = C.size_t(sz)
				q.hint_state = C.uint8_t(state)
				if state == 2 {
					*(*[23]byte)(unsafe.Pointer(&q.hint_code23[0])) = code23
				}
			}
			done = true
			return
		}
	}
	var topics []Word
	if q.op == C.LOG {
		topics = unsafe.Slice((*Word)(unsafe.Pointer(q.topics)), int(q.n))
	}
	v, n := h.Query(int(q.op), address(q.a), address(q.b), word(q.k), word(q.v), uint64(q.n), unsafe.Slice((*byte)(unsafe.Pointer(q.data)), int(q.len)), topics)
	q.v = w(v)
	q.n = C.uint64_t(n)
	done = true
}

// Retain at most eight idle 128 MiB native stacks. Saturation starts another
// real worker rather than waiting while a nested host owns client state.
type deepJob struct {
	h    Host
	tx   Tx
	msg  Message
	code []byte
}
type deepReply struct {
	result Result
	fault  any
}
type deepWorker struct {
	jobs    chan *deepJob
	replies chan deepReply
}

var idleDeep = make(chan *deepWorker, min(runtime.GOMAXPROCS(0), 8))

func setDeepDepthForTest(d int) {
	C.set_deep_depth_for_test(C.int(d))
}

func runDeep(j *deepJob) (reply deepReply) {
	defer func() { reply.fault = recover() }()
	stack := j.msg.Stack
	stack.deep = true
	defer func() { stack.deep = false }()
	res, needDeep := executeNative(j.h, &j.tx, false, nil, &j.msg, j.code)
	if needDeep {
		panic("EVMC deep worker requested deep stack")
	}
	reply.result = res
	return
}

//export goDeepWorker
func goDeepWorker(raw C.uintptr_t) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	id := cgo.Handle(raw)
	w := id.Value().(*deepWorker)
	id.Delete()
	for {
		job, ok := <-w.jobs
		if !ok {
			return
		}
		answer := runDeep(job)
		*job = deepJob{}
		w.replies <- answer
		answer = deepReply{}
	}
}

//go:noinline
func executeDeep(j *deepJob) Result {
	var w *deepWorker
	select {
	case w = <-idleDeep:
	default:
		w = &deepWorker{make(chan *deepJob), make(chan deepReply, 1)}
		id := cgo.NewHandle(w)
		if rc := C.start_deep_worker(C.uintptr_t(id)); rc != 0 {
			id.Delete()
			panic(fmt.Sprintf("EVMC worker creation: %d", rc))
		}
	}
	w.jobs <- j
	answer := <-w.replies
	if answer.fault != nil {
		close(w.jobs)
		panic(answer.fault)
	}
	select {
	case idleDeep <- w:
	default:
		close(w.jobs)
	}
	return answer.result
}

func Execute(h Host, t Tx, m Message, code []byte) Result {
	res, needDeep := executeNative(h, &t, false, nil, &m, code)
	if needDeep {
		if m.Stack == nil {
			m.Stack = new(HostStack)
		}
		if m.Stack.deep {
			panic("EVMC deep worker requested deep stack")
		}
		return executeDeep(&deepJob{h: h, tx: t, msg: m, code: code})
	}
	return res
}

func ExecuteLazy(h Host, hashes []Word, reuse bool, m *Message, code []byte) Result {
	res, needDeep := executeNative(h, nil, reuse, hashes, m, code)
	if needDeep {
		return executeLazyDeep(h, hashes, reuse, m, code)
	}
	return res
}

//go:noinline
func executeLazyDeep(h Host, hashes []Word, reuse bool, m *Message, code []byte) Result {
	if m.Stack == nil {
		m.Stack = new(HostStack)
	}
	if m.Stack.deep {
		panic("EVMC deep worker requested deep stack")
	}
	return executeDeep(&deepJob{h: h, tx: Tx{Reuse: reuse, Lazy: !reuse, Hashes: hashes}, msg: *m, code: code})
}

// AbortRoot cleans up HostStack state when an ExecuteRoot call unwinds via panic.
//
//go:noinline
func (stack *HostStack) AbortRoot() {
	if n := len(stack.active); n > 0 {
		if cap(stack.active) > len(stack.inlineActive) {
			clear(stack.inlineActive[:])
			clear(stack.active)
			stack.active = stack.inlineActive[:0]
		} else {
			if n > 1 {
				clear(stack.active[1:n])
			}
			if !stack.boundRoot {
				stack.inlineActive[0] = activeEntry{}
			}
			stack.active = stack.active[:0]
		}
	}
	if stack.boundRoot {
		stack.inlineActive[0] = activeEntry{fh: stack.boundRootFH}

	}
	if stack.pinned {
		stack.pinner.Unpin()
		stack.pinned = false
	}
	if stack.fault != nil {
		stack.fault = nil
	}
	if stack.hashes != nil {
		stack.hashes = nil
	}
	if stack.bigOut != nil {
		stack.bigOut = nil
	}
	if stack.outBuf != nil {
		stack.outBuf = nil
	}
	stack.borrowDepth = 0
	stack.borrowOwner = 0
}

//go:noinline
func (stack *HostStack) cleanupRootSlow() {
	if cap(stack.active) > len(stack.inlineActive) {
		clear(stack.inlineActive[:])
		clear(stack.active)
		stack.active = stack.inlineActive[:0]
	} else {
		if n := len(stack.active); n > 1 {
			clear(stack.active[1:n])
		}
		if !stack.boundRoot {
			stack.inlineActive[0] = activeEntry{}
		}
		stack.active = stack.active[:0]
	}
	if stack.boundRoot {
		stack.inlineActive[0] = activeEntry{fh: stack.boundRootFH}

	}
	if stack.pinned {
		stack.pinner.Unpin()
		stack.pinned = false
	}
	stack.borrowDepth = 0
	stack.borrowOwner = 0
}

//go:noinline
func (stack *HostStack) executeRootNeedCode(arg *C.ExecArg, code, input []byte, outBuf *[]byte) {
	if arg.ret_flags&C.RET_FLAG_NO_HASHED_API != 0 {
		stack.noHashed = true
	}
	arg.depth = 0
	arg.kind = 0
	arg.hash_count = 0
	arg.exec_flags = C.EXEC_FLAG_VALUE_ZERO | C.EXEC_FLAG_CODE_EQ_TO | C.EXEC_FLAG_ALLOW_DIRECT | C.EXEC_FLAG_ALLOW_LOGS | C.EXEC_FLAG_LAZY_TX | C.EXEC_FLAG_HAS_HASH
	if outBuf != nil {
		stack.outBuf = outBuf
	}
	C.execute_host_full(arg, ptr(code), ptr(input), nil)
	if outBuf != nil {
		stack.outBuf = nil
	}
}

//go:noinline
func (stack *HostStack) executeRootFull(arg *C.ExecArg, code, input []byte, hashes []Word, hasCodeHash bool, outBuf *[]byte) {
	arg.depth = 0
	arg.kind = 0
	ef := uint16(C.EXEC_FLAG_VALUE_ZERO | C.EXEC_FLAG_CODE_EQ_TO | C.EXEC_FLAG_ALLOW_DIRECT | C.EXEC_FLAG_ALLOW_LOGS | C.EXEC_FLAG_LAZY_TX)
	if hasCodeHash {
		ef |= C.EXEC_FLAG_HAS_HASH
	}
	arg.exec_flags = C.uint16_t(ef)
	var hashesPtr *C.W
	arg.hash_count = C.size_t(len(hashes))
	if len(hashes) > 0 {
		stack.hashes = hashes
		hashesPtr = (*C.W)(unsafe.Pointer(unsafe.SliceData(hashes)))
	}
	if outBuf != nil {
		stack.outBuf = outBuf
	}
	C.execute_host_full(arg, ptr(code), ptr(input), hashesPtr)
	if outBuf != nil {
		stack.outBuf = nil
	}
	if len(hashes) > 0 {
		stack.hashes = nil
	}
}

//go:noinline
func allocOutBuf(outBuf *[]byte, src *C.uint8_t, n int) []byte {
	buf := make([]byte, n)
	copy(buf, unsafe.Slice((*byte)(unsafe.Pointer(src)), n))
	if outBuf != nil {
		*outBuf = buf
		return buf[:n:n]
	}
	return buf
}

//go:noinline
func (stack *HostStack) takeBigOut(outBuf *[]byte) []byte {
	out := stack.bigOut
	stack.bigOut = nil
	if outBuf != nil {
		if len(out) > 0 && unsafe.SliceData(*outBuf) == unsafe.SliceData(out) {
			return out
		}
		if buf := *outBuf; cap(buf) >= len(out) {
			buf = buf[:len(out)]
			copy(buf, out)
			*outBuf = buf
			return buf[:len(out):len(out)]
		}
		*outBuf = out
		return out[:len(out):len(out)]
	}
	return out
}

//go:noinline
func (stack *HostStack) finishRootOutputSlow(arg *C.ExecArg, status int, gasLeft int64, outSize C.size_t, outFlags uint16, outBuf *[]byte) ([]byte, any) {
	if outFlags == C.RET_FLAG_COPIED && outSize > 0 && outSize <= C.HOST_INLINE_OUT {
		n := int(outSize)
		if outBuf != nil {
			buf := *outBuf
			if cap(buf) >= n {
				if len(buf) != n {
					buf = buf[:n]
					*outBuf = buf
				}
				copy(buf, unsafe.Slice((*byte)(unsafe.Pointer(&arg.out[0])), n))
				return buf[:n:n], nil
			}
		}
		return allocOutBuf(outBuf, &arg.out[0], n), nil
	}
	if outFlags == C.RET_FLAG_BIG_OUT && outSize > 0 {
		return stack.takeBigOut(outBuf), nil
	}
	return nil, stack.prepareRootInvalid(status, gasLeft)
}

//go:noinline
func (stack *HostStack) finishRootNonZero(arg *C.ExecArg, gas uint64, status int, gasLeft, gasRefund int64, outSize C.size_t, outFlags uint16, outBuf *[]byte) ([]byte, any) {
	copied := outFlags == C.RET_FLAG_COPIED
	bigOut := outFlags == C.RET_FLAG_BIG_OUT
	directOut := outFlags == C.RET_FLAG_DIRECT_OUT
	if status < 0 || status > 17 || status == 15 || status == 16 ||
		(outFlags != 0 && !copied && !bigOut && !directOut) ||
		(outFlags == 0 && outSize != 0) ||
		(copied && (outSize == 0 || outSize > C.HOST_INLINE_OUT)) ||
		(bigOut && outSize == 0) ||
		(directOut && (outSize == 0 || outBuf == nil || outSize > C.size_t(cap(*outBuf)))) ||
		gasLeft < 0 || uint64(gasLeft) > gas ||
		(status != 0 && gasRefund != 0) ||
		(status != 0 && status != 2 && (gasLeft != 0 || outSize != 0)) {
		return nil, stack.prepareRootInvalid(status, gasLeft)
	}
	if outSize == 0 {
		return emptyBytes, nil
	}
	if directOut {
		buf := *outBuf
		n := int(outSize)
		if len(buf) != n {
			*outBuf = buf[:n]
		}
		return buf[:n:n], nil
	}
	if copied {
		n := int(outSize)
		if outBuf != nil {
			buf := *outBuf
			if cap(buf) >= n {
				if len(buf) != n {
					buf = buf[:n]
					*outBuf = buf
				}
				copy(buf, unsafe.Slice((*byte)(unsafe.Pointer(&arg.out[0])), n))
				return buf[:n:n], nil
			}
		}
		return allocOutBuf(outBuf, &arg.out[0], n), nil
	}
	return stack.takeBigOut(outBuf), nil
}

//go:noinline
func (st *HostStack) guardRootPendingPanic(x any, newStatus *int, fault *any) {
	wbPhase := st.wbPhase
	st.wbPhase = false
	if x != nil {
		if wbPhase {
			st.poison(x, "apply")
			atomic.AddUint64(&poisonedStorage, 1)
			*newStatus = -1
			*fault = nil
			return
		}
		*fault = x
	}
}

//go:noinline
func (stack *HostStack) flushRootPending(arg *C.ExecArg, status int) (newStatus int, fault any) {
	newStatus = status
	stack.wbPhase = false
	done := false
	defer func() {
		if !done {
			stack.guardRootPendingPanic(recover(), &newStatus, &fault)
		}
	}()
	fh := stack.inlineActive[0].fh
	if stack.fault == nil && newStatus == 0 && arg.pre_commits != 0 {
		pre := int(arg.pre_commits)
		arg.pre_commits = 0
		fh.CommitDirect(pre)
	}
	if stack.fault == nil && newStatus == 0 && arg.wb_count != 0 {
		off := int(arg.wb_off)
		cnt := int(arg.wb_count)
		arg.wb_count = 0
		if off < 0 || cnt <= 0 || cnt > C.HOST_WB_INLINE || off+cnt*C.HOST_WB_REC > C.HOST_INLINE_OUT || unsafe.Sizeof(Change{}) != C.HOST_WB_REC {
			newStatus = -1
		} else {
			records := unsafe.Slice((*Change)(unsafe.Pointer(&arg.out[off])), cnt)
			stack.wbPhase = true
			ok := fh.PublishPtr((*Address)(unsafe.Pointer(&arg.wb_addr)), records)
			stack.wbPhase = false
			if !ok {
				newStatus = -1
			}
		}
	}
	if stack.fault == nil && newStatus >= 0 && arg.pending_commits != 0 {
		pc := int(arg.pending_commits)
		arg.pending_commits = 0
		fh.CommitDirect(pc)
	}
	if stack.fault == nil && newStatus == 0 && arg.log_count != 0 {
		loff := int(arg.log_off)
		lcnt := int(arg.log_count)
		ldlen := int(arg.log_data_len)
		arg.log_count = 0
		hdrBytes := lcnt * int(C.sizeof_LogRec)
		var dptr *C.uint8_t
		if ldlen > 0 && loff+hdrBytes+ldlen <= C.HOST_INLINE_OUT {
			dptr = &arg.out[loff+hdrBytes]
		}
		if loff < 0 || lcnt <= 0 || lcnt > C.HOST_LOG_INLINE || ldlen < 0 || loff+hdrBytes+ldlen > C.HOST_INLINE_OUT ||
			!stack.flushLogsSlice((*C.LogRec)(unsafe.Pointer(&arg.out[loff])), lcnt, dptr, ldlen) {
			newStatus = -1
		}
	}
	done = true
	return newStatus, nil
}

//go:noinline
func (stack *HostStack) prepareRootFault(codeLen int, gas uint64, status int) any {
	fh := stack.inlineActive[0].fh
	if fh != nil && fh.DirectDepth() > 0 {
		fh.UnwindDirect(0, stack)
	}
	stack.turn.Frames = append(stack.turn.Frames, abortedFrame{codeLen, gas, 1, status, location()})
	atomic.AddUint64(&poisonedFrames, 1)
	if status == -1 {
		atomic.AddUint64(&cancelledInternal, 1)
	} else if status < 0 {
		atomic.AddUint64(&cancelledOther, 1)
	}
	return stack.fault
}

//go:noinline
func (stack *HostStack) prepareRootInvalid(status int, gasLeft int64) any {
	fh := stack.inlineActive[0].fh
	if fh != nil && fh.DirectDepth() > 0 {
		fh.UnwindDirect(0, stack)
	}
	return fmt.Sprintf("invalid EVMC result %d gas %d", status, gasLeft)
}

// RootNeedsCode checks the bridge flag independently of engine status on a cold code
// cache miss or lacks the hashed execution entry point.
func (stack *HostStack) RootNeedsCode() bool {
	return stack.arg.ret_flags&C.RET_FLAG_NEED_CODE != 0
}

func validateRoot(rev int, gas uint64) {
	if rev < 12 || rev > 14 {
		panic("unsupported EVMC revision")
	}
	if gas > 1<<63-1 {
		panic("unrepresentable message")
	}
}

// ExecuteRootFast executes a depth-0 non-static hashed root CALL with no blob
// hashes using a pre-activated HostStack whose sender, recipient, and code_hash
// have already been populated in stack.arg. Sets RootNeedsCode on
// cold cache miss without touching stack.active cleanup so ExecuteRootNeedCode
// can immediately retry with full bytecode.
func ExecuteRootFast(stack *HostStack, rev int, gas uint64, codeLen int, input []byte, outBuf *[]byte) (out []byte, left uint64, refund int64, status int, fault any) {
	validateRoot(rev, gas)
	stack.active = stack.active[:1]

	arg := &stack.arg
	arg.id = C.uintptr_t(stack.id)
	arg.gas = C.int64_t(gas)
	arg.code_len = C.size_t(codeLen)
	arg.input_len = C.size_t(len(input))
	arg.rev = C.int32_t(rev)

	// Reentrant children inherit the transaction mode even on a warm
	// code hit in a freshly acquired slot. This root has no blob hashes.
	arg.exec_flags = C.EXEC_FLAG_LAZY_TX
	arg.hash_count = 0

	var inPtr *C.uint8_t
	if len(input) > 0 {
		inPtr = (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(input)))
	}
	var outPtr *C.uint8_t
	if outBuf != nil {
		buf := *outBuf
		if c := cap(buf); c > 0 {
			op := (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(buf)))
			if inPtr == nil ||
				uintptr(unsafe.Pointer(inPtr))+uintptr(len(input)) <= uintptr(unsafe.Pointer(op)) ||
				uintptr(unsafe.Pointer(inPtr)) >= uintptr(unsafe.Pointer(op))+uintptr(c) {
				outPtr = op
				arg.out_cap = C.size_t(c)
			}
		}
	}
	C.execute_host_root(arg, inPtr, outPtr)

	rflags := uint16(arg.ret_flags)
	if rflags == C.RET_FLAG_DIRECT_OUT {
		if stack.fault == nil && arg.res_status == 0 && outBuf != nil {
			gasLeft := int64(arg.res_gas_left)
			if uint64(gasLeft) <= gas {
				buf := *outBuf
				outSize := arg.res_output_size
				if outSize > 0 && outSize <= C.size_t(cap(buf)) {
					n := int(outSize)
					if len(buf) != n {
						*outBuf = buf[:n]
					}
					if !stack.boundRoot || len(stack.active) != 1 || cap(stack.active) > len(stack.inlineActive) || stack.pinned || stack.borrowDepth != 0 {
						stack.cleanupRootSlow()
					} else {
						stack.active = stack.active[:0]
					}
					return buf[:n:n], uint64(gasLeft), int64(arg.res_gas_refund), 0, nil
				}
			}
		}
	} else if rflags == 0 {
		if stack.fault == nil && arg.res_status == 0 && arg.res_output_size == 0 {
			gasLeft := int64(arg.res_gas_left)
			if uint64(gasLeft) <= gas {
				if !stack.boundRoot || len(stack.active) != 1 || cap(stack.active) > len(stack.inlineActive) || stack.pinned || stack.borrowDepth != 0 {
					stack.cleanupRootSlow()
				} else {
					stack.active = stack.active[:0]
				}
				return emptyBytes, uint64(gasLeft), int64(arg.res_gas_refund), 0, nil
			}
		}
	}
	return stack.finishRootFastSlow(arg, rflags, gas, codeLen, outBuf)
}

//go:noinline
func (stack *HostStack) finishRootFastSlow(arg *C.ExecArg, rflags uint16, gas uint64, codeLen int, outBuf *[]byte) (out []byte, left uint64, refund int64, status int, fault any) {
	if rflags&C.RET_FLAG_NEED_CODE != 0 {
		return nil, 0, 0, 0, stack.fault
	}
	status = int(arg.res_status)
	if rflags&C.RET_FLAG_HAS_PENDING != 0 {
		var f any
		status, f = stack.flushRootPending(arg, status)
		if f != nil {
			return nil, 0, 0, status, f
		}
	}
	if stack.fault != nil {
		return nil, 0, 0, status, stack.prepareRootFault(codeLen, gas, status)
	}
	gasLeft := int64(arg.res_gas_left)
	gasRefund := int64(arg.res_gas_refund)
	outSize := arg.res_output_size
	outFlags := rflags & (C.RET_FLAG_DIRECT_OUT | C.RET_FLAG_COPIED | C.RET_FLAG_BIG_OUT)
	if status == 0 && uint64(gasLeft) <= gas {
		if outFlags == C.RET_FLAG_DIRECT_OUT && outBuf != nil {
			buf := *outBuf
			if outSize > 0 && outSize <= C.size_t(cap(buf)) {
				n := int(outSize)
				if len(buf) != n {
					*outBuf = buf[:n]
				}
				out = buf[:n:n]
			} else {
				return nil, 0, 0, status, stack.prepareRootInvalid(status, gasLeft)
			}
		} else if outFlags == 0 && outSize == 0 {
			out = emptyBytes
		} else {
			var f any
			out, f = stack.finishRootOutputSlow(arg, status, gasLeft, outSize, outFlags, outBuf)
			if f != nil {
				return nil, 0, 0, status, f
			}
		}
	} else {
		var f any
		out, f = stack.finishRootNonZero(arg, gas, status, gasLeft, gasRefund, outSize, outFlags, outBuf)
		if f != nil {
			return nil, 0, 0, status, f
		}
	}
	if !stack.boundRoot || len(stack.active) != 1 || cap(stack.active) > len(stack.inlineActive) || stack.pinned || stack.borrowDepth != 0 {
		stack.cleanupRootSlow()
	} else {
		stack.active = stack.active[:0]
	}
	return out, uint64(gasLeft), gasRefund, status, nil
}

// ExecuteRootNeedCode retries a root call after ExecuteRootFast reported a cache miss.
//
//go:noinline
func ExecuteRootNeedCode(stack *HostStack, gas uint64, input, code []byte, outBuf *[]byte) ([]byte, uint64, int64, int, any) {
	arg := &stack.arg
	stack.executeRootNeedCode(arg, code, input, outBuf)
	return stack.finishRootAfterCall(arg, gas, len(code), outBuf)
}

// ExecuteRootFull executes a depth-0 non-static root CALL when hashed fast path
// is unavailable (no code hash, blob hashes present, or library lacks hashed API).
//
//go:noinline
func ExecuteRootFull(stack *HostStack, rev int, gas uint64, input, code []byte, hasCodeHash bool, hashes []Word, outBuf *[]byte) ([]byte, uint64, int64, int, any) {
	validateRoot(rev, gas)
	stack.active = stack.active[:1]
	arg := &stack.arg
	arg.id = C.uintptr_t(stack.id)
	arg.gas = C.int64_t(gas)
	arg.code_len = C.size_t(len(code))
	arg.input_len = C.size_t(len(input))
	arg.rev = C.int32_t(rev)
	stack.executeRootFull(arg, code, input, hashes, hasCodeHash, outBuf)
	return stack.finishRootAfterCall(arg, gas, len(code), outBuf)
}

//go:noinline
func (stack *HostStack) finishRootAfterCall(arg *C.ExecArg, gas uint64, codeLen int, outBuf *[]byte) (out []byte, left uint64, refund int64, status int, fault any) {
	rflags := uint16(arg.ret_flags)
	status = int(arg.res_status)
	if rflags&C.RET_FLAG_HAS_PENDING != 0 {
		var f any
		status, f = stack.flushRootPending(arg, status)
		if f != nil {
			return nil, 0, 0, status, f
		}
	}
	if stack.fault != nil {
		return nil, 0, 0, status, stack.prepareRootFault(codeLen, gas, status)
	}
	gasLeft := int64(arg.res_gas_left)
	gasRefund := int64(arg.res_gas_refund)
	outSize := arg.res_output_size
	outFlags := rflags & (C.RET_FLAG_DIRECT_OUT | C.RET_FLAG_COPIED | C.RET_FLAG_BIG_OUT)
	if status == 0 && uint64(gasLeft) <= gas {
		if outFlags == 0 && outSize == 0 {
			out = emptyBytes
		} else {
			var f any
			out, f = stack.finishRootOutputSlow(arg, status, gasLeft, outSize, outFlags, outBuf)
			if f != nil {
				return nil, 0, 0, status, f
			}
		}
	} else {
		var f any
		out, f = stack.finishRootNonZero(arg, gas, status, gasLeft, gasRefund, outSize, outFlags, outBuf)
		if f != nil {
			return nil, 0, 0, status, f
		}
	}
	if !stack.boundRoot || len(stack.active) != 1 || cap(stack.active) > len(stack.inlineActive) || stack.pinned || stack.borrowDepth != 0 {
		stack.cleanupRootSlow()
	} else {
		stack.active = stack.active[:0]
	}
	return out, uint64(gasLeft), gasRefund, status, nil
}

func executeNative(h Host, t *Tx, reuse bool, hashes []Word, m *Message, code []byte) (Result, bool) {
	if m.Revision < 12 || m.Revision > 14 {
		panic("unsupported EVMC revision")
	}
	stack := m.Stack
	if stack == nil {
		stack = new(HostStack)
	}
	id := stack.push(h)
	defer stack.pop()
	active := &stack.active[len(stack.active)-1]
	fh := active.fh
	var dc directCaller
	baseDirect := 0
	if fh != nil {
		baseDirect = fh.DirectDepth()
	} else {
		dc = active.ext.dc
		if dc != nil {
			baseDirect = dc.DirectDepth()
		}
	}
	if m.Gas > 1<<63-1 || m.Depth < 0 || m.Depth > 1024 {
		panic("unrepresentable message")
	}
	arg := &stack.arg
	ef := uint16(arg.exec_flags) & C.EXEC_FLAG_LAZY_TX
	if t == nil {
		if !reuse || len(stack.active) == 1 {
			ef |= C.EXEC_FLAG_LAZY_TX
			arg.hash_count = C.size_t(len(hashes))
			if len(hashes) > 0 || stack.hashes != nil {
				stack.hashes = hashes
			}
		} else {
			arg.hash_count = C.size_t(len(stack.hashes))
		}
	} else if !t.Reuse || len(stack.active) == 1 {
		hasTP := active.fh != nil || active.ext.tp != nil
		if t.Lazy && hasTP {
			ef |= C.EXEC_FLAG_LAZY_TX
			arg.hash_count = C.size_t(len(t.Hashes))
			stack.hashes = t.Hashes
		} else {
			if t.Number > 1<<63-1 || t.Time > 1<<63-1 || t.Limit > 1<<63-1 {
				panic("EVMC block context exceeds int64")
			}
			ef &^= C.EXEC_FLAG_LAZY_TX
			arg.tx = C.TxVal{
				price:  w(t.Price),
				origin: a(t.Origin),
				miner:  a(t.Miner),
				number: C.int64_t(t.Number),
				time:   C.int64_t(t.Time),
				limit:  C.int64_t(t.Limit),
				random: w(t.Random),
				chain:  w(t.Chain),
				base:   w(t.Base),
				blob:   w(t.Blob),
				count:  C.size_t(len(t.Hashes)),
			}
			arg.hash_count = C.size_t(len(t.Hashes))
			stack.hashes = t.Hashes
		}
	}
	// Client creation owns code deposit. Execute initcode as a funded frame.
	arg.id = C.uintptr_t(id)
	arg.gas = C.int64_t(m.Gas)
	arg.code_len = C.size_t(len(code))
	arg.input_len = C.size_t(len(m.Input))
	arg.rev = C.int32_t(m.Revision)
	arg.depth = C.int32_t(m.Depth)
	arg.kind = 0
	arg.recipient = a(m.To)
	arg.sender = a(m.From)
	if m.CodeAddress == m.To {
		ef |= C.EXEC_FLAG_CODE_EQ_TO
	} else {
		arg.code_address = a(m.CodeAddress)
	}
	if m.Value == (Word{}) {
		ef |= C.EXEC_FLAG_VALUE_ZERO
	} else {
		arg.value = w(m.Value)
	}
	if m.Static {
		ef |= C.EXEC_FLAG_STATIC
	}
	if m.HasCodeHash {
		ef |= C.EXEC_FLAG_HAS_HASH
		arg.code_hash = w(m.CodeHash)
	}
	if fh != nil {
		if fh.AllowsDirectCall() {
			ef |= C.EXEC_FLAG_ALLOW_DIRECT | C.EXEC_FLAG_ALLOW_LOGS
		}
	} else if dc != nil && dc.AllowsDirectCall() {
		ef |= C.EXEC_FLAG_ALLOW_DIRECT
		if active.ext.lb != nil {
			ef |= C.EXEC_FLAG_ALLOW_LOGS
		}
	}
	if stack.borrowOwner != 0 {
		ef |= C.EXEC_FLAG_NO_INLINE
	}
	var inPtr *C.uint8_t
	if len(m.Input) > 0 {
		// A suspended parent may still read its inline calldata.
		if len(stack.active) == 1 && len(m.Input) <= C.HOST_INLINE_IN {
			copy(unsafe.Slice((*byte)(unsafe.Pointer(&arg.in[0])), len(m.Input)), m.Input)
			ef |= C.EXEC_FLAG_IN_INLINE
		} else {
			inPtr = ptr(m.Input)
		}
	}
	arg.exec_flags = C.uint16_t(ef)
	var hashesPtr *C.W
	if len(stack.hashes) > 0 {
		hashesPtr = (*C.W)(unsafe.Pointer(unsafe.SliceData(stack.hashes)))
	}
	prevOutBuf := stack.outBuf
	stack.outBuf = m.OutputBuf
	C.execute_host_full(arg, ptr(code), inPtr, hashesPtr)
	stack.outBuf = prevOutBuf

	status := int(arg.res_status)
	if arg.ret_flags&C.RET_FLAG_NEED_DEEP_STACK != 0 {
		return Result{}, true
	}
	rflags := uint16(arg.ret_flags)
	if rflags&C.RET_FLAG_HAS_PENDING != 0 {
		if stack.fault == nil && status == 0 && arg.pre_commits != 0 {
			pre := int(arg.pre_commits)
			arg.pre_commits = 0
			if fh != nil {
				fh.CommitDirect(pre)
			} else {
				if dc == nil {
					panic("unexpected direct commit")
				}
				dc.CommitDirect(pre)
			}
		}
		if stack.fault == nil && status == 0 && arg.wb_count != 0 {
			off := int(arg.wb_off)
			cnt := int(arg.wb_count)
			arg.wb_count = 0
			if off < 0 || cnt <= 0 || cnt > C.HOST_WB_INLINE || off+cnt*C.HOST_WB_REC > C.HOST_INLINE_OUT ||
				!stack.flushWBSlice(address(arg.wb_addr), &arg.out[off], cnt) {
				status = -1
				if stack.fault == nil && len(stack.active) > 1 {
					stack.poison(fmt.Sprintf("invalid EVMC result -1 gas %d", int64(arg.res_gas_left)), "apply")
					atomic.AddUint64(&poisonedStorage, 1)
				}
			}
		}
		if stack.fault == nil && status >= 0 && arg.pending_commits != 0 {
			pc := int(arg.pending_commits)
			arg.pending_commits = 0
			if fh != nil {
				fh.CommitDirect(pc)
			} else {
				if dc == nil {
					panic("unexpected direct commit")
				}
				dc.CommitDirect(pc)
			}
		}
		if stack.fault == nil && status == 0 && arg.log_count != 0 {
			loff := int(arg.log_off)
			lcnt := int(arg.log_count)
			ldlen := int(arg.log_data_len)
			arg.log_count = 0
			hdrBytes := lcnt * int(C.sizeof_LogRec)
			var dptr *C.uint8_t
			if ldlen > 0 && loff+hdrBytes+ldlen <= C.HOST_INLINE_OUT {
				dptr = &arg.out[loff+hdrBytes]
			}
			if loff < 0 || lcnt <= 0 || lcnt > C.HOST_LOG_INLINE || ldlen < 0 || loff+hdrBytes+ldlen > C.HOST_INLINE_OUT ||
				!stack.flushLogsSlice((*C.LogRec)(unsafe.Pointer(&arg.out[loff])), lcnt, dptr, ldlen) {
				status = -1
				if stack.fault == nil && len(stack.active) > 1 {
					stack.poison(fmt.Sprintf("invalid EVMC result -1 gas %d", int64(arg.res_gas_left)), "query_11")
				}
			}
		}
	}
	copied := rflags&C.RET_FLAG_COPIED != 0
	bigOut := rflags&C.RET_FLAG_BIG_OUT != 0
	if stack.fault != nil {
		if fh != nil {
			if fh.DirectDepth() > baseDirect {
				fh.UnwindDirect(baseDirect, stack)
			}
		} else if dc != nil && dc.DirectDepth() > baseDirect {
			dc.UnwindDirect(baseDirect, stack)
		}
		stack.bigOut = nil
		stack.turn.Frames = append(stack.turn.Frames, abortedFrame{len(code), m.Gas, m.Depth + 1, status, location()})
		atomic.AddUint64(&poisonedFrames, 1)
		if status == -1 {
			atomic.AddUint64(&cancelledInternal, 1)
		} else if status < 0 {
			atomic.AddUint64(&cancelledOther, 1)
		}
		panic(stack.fault)
	}
	gasLeft := int64(arg.res_gas_left)
	gasRefund := int64(arg.res_gas_refund)
	outSize := arg.res_output_size
	if status < 0 || status > 17 || status == 15 || status == 16 ||
		(!copied && !bigOut && outSize != 0) ||
		(copied && (outSize == 0 || outSize > C.HOST_INLINE_OUT)) ||
		gasLeft < 0 || uint64(gasLeft) > m.Gas ||
		(status != 0 && gasRefund != 0) ||
		(status != 0 && status != 2 && (gasLeft != 0 || outSize != 0)) {
		if fh != nil {
			if fh.DirectDepth() > baseDirect {
				fh.UnwindDirect(baseDirect, stack)
			}
		} else if dc != nil && dc.DirectDepth() > baseDirect {
			dc.UnwindDirect(baseDirect, stack)
		}
		stack.bigOut = nil
		panic(fmt.Sprintf("invalid EVMC result %d gas %d", status, gasLeft))
	}
	var out []byte
	if outSize == 0 {
		out = emptyBytes
	} else if copied {
		n := int(outSize)
		if m.BorrowOutput && len(stack.active) > 1 && len(stack.active)-1 <= 0xffff &&
			stack.borrowDepth == uint16(len(stack.active)-1) && stack.borrowOwner == 0 {
			stack.borrowOwner = uint16(len(stack.active) - 1)
			out = unsafe.Slice((*byte)(unsafe.Pointer(&arg.out[0])), n)
		} else if m.OutputBuf != nil {
			buf := *m.OutputBuf
			if cap(buf) >= n {
				if len(buf) != n {
					buf = buf[:n]
					*m.OutputBuf = buf
				}
				copy(buf, unsafe.Slice((*byte)(unsafe.Pointer(&arg.out[0])), n))
				out = buf[:n:n]
			} else {
				buf = make([]byte, n)
				copy(buf, unsafe.Slice((*byte)(unsafe.Pointer(&arg.out[0])), n))
				*m.OutputBuf = buf
				out = buf[:n:n]
			}
		} else {
			out = make([]byte, n)
			copy(out, unsafe.Slice((*byte)(unsafe.Pointer(&arg.out[0])), n))
		}
	} else {
		out = stack.bigOut
		stack.bigOut = nil
	}
	return Result{Status: status, Left: uint64(gasLeft), Refund: gasRefund, Output: out}, false
}

var Replacement = func() bool {
	switch os.Getenv("BENCH_MODE") {
	case "stock":
		return false
	case "guillotine":
		return true
	default:
		panic("set BENCH_MODE")
	}
}()

type Change struct{ Key, Expected, Value Word }
type writer interface {
	ReadSlot(Address, Word) (original, current Word, warm, ok bool)
	Publish(Address, []Change) bool
}

//go:noinline
func (st *HostStack) guardStoragePanic(x any, status *C.int, failed C.int, kind string) {
	if x != nil {
		st.poison(x, kind)
	}
	if st.fault != nil {
		atomic.AddUint64(&poisonedStorage, 1)
		*status = failed
	}
}

func (st *HostStack) guardStorage(status *C.int, failed C.int, kind string) {
	if x := recover(); x != nil {
		st.poison(x, kind)
	}
	if st.fault != nil {
		atomic.AddUint64(&poisonedStorage, 1)
		*status = failed
	}
}

func (st *HostStack) guardDirect(status *C.int, kind string) {
	if x := recover(); x != nil {
		st.poison(x, kind)
	}
	if st.fault != nil {
		*status = 0
	}
}

//go:noinline
func (stack *HostStack) goWBLoadExtFast(addr, key, original, current *C.uint8_t) C.int {
	active := &stack.active[len(stack.active)-1]
	o, c, warm, ok := active.ext.w.ReadSlot(*(*Address)(unsafe.Pointer(addr)), *(*Word)(unsafe.Pointer(key)))
	if !ok {
		return -1
	}
	*(*Word)(unsafe.Pointer(original)) = o
	*(*Word)(unsafe.Pointer(current)) = c
	return C.int(Bool(warm))
}

//export goWBLoadFast
func goWBLoadFast(id C.uintptr_t, addr, key, original, current *C.uint8_t) (status C.int) {
	if addr == nil || key == nil || original == nil || current == nil {
		return -1
	}
	uid := uintptr(id)
	var stack *HostStack
	if idx := uid & handleMask; idx < hostStackPoolSlots &&
		atomic.LoadUint64(&hostStackPool[idx].state) == ((uint64(uid)>>handleBits)<<slotGenShift)|slotInUse|slotActive {
		stack = &hostStackPool[idx].stack
	} else {
		stack = lookupHandleSlow(uid)
	}
	if stack.fault != nil {
		atomic.AddUint64(&poisonedStorage, 1)
		return -1
	}
	done := false
	defer func() {
		if !done {
			stack.guardStoragePanic(recover(), &status, -1, "load")
		}
	}()
	var fh fullHost
	if len(stack.active) == 1 {
		fh = stack.active[0].fh
	} else {
		fh = stack.topFullHostSlow()
	}
	if fh != nil {
		status = C.int(fh.ReadSlotPtr(
			(*Address)(unsafe.Pointer(addr)),
			(*Word)(unsafe.Pointer(key)),
			(*Word)(unsafe.Pointer(original)),
			(*Word)(unsafe.Pointer(current)),
		))
	} else {
		status = stack.goWBLoadExtFast(addr, key, original, current)
	}
	done = true
	return status
}

//export goWBLoad
func goWBLoad(id C.uintptr_t, addr, key, original, current, wbAddr, wbData *C.uint8_t, wbCount, preCommits, pendingCommits C.int) (status C.int) {
	if addr == nil || key == nil || original == nil || current == nil {
		return -1
	}
	stack := lookupHandle(uintptr(id))
	if stack.fault != nil {
		atomic.AddUint64(&poisonedStorage, 1)
		return -1
	}
	done := false
	defer func() {
		if !done {
			stack.guardStoragePanic(recover(), &status, -1, "load")
		}
	}()
	active := &stack.active[len(stack.active)-1]
	fh := active.fh
	if fh != nil {
		addrPtr := (*Address)(unsafe.Pointer(addr))
		keyPtr := (*Word)(unsafe.Pointer(key))
		origPtr := (*Word)(unsafe.Pointer(original))
		curPtr := (*Word)(unsafe.Pointer(current))
		if preCommits == 0 && pendingCommits == 0 {
			if wbCount == 0 {
				status = C.int(fh.ReadSlotPtr(addrPtr, keyPtr, origPtr, curPtr))
				done = true
				return status
			}
			if wbAddr == nil || wbData == nil || wbCount < 0 || wbCount > C.HOST_WB_INLINE || unsafe.Sizeof(Change{}) != C.HOST_WB_REC {
				done = true
				return -1
			}
			records := unsafe.Slice((*Change)(unsafe.Pointer(wbData)), int(wbCount))
			status = C.int(fh.PublishAndReadSlotPtr((*Address)(unsafe.Pointer(wbAddr)), records, addrPtr, keyPtr, origPtr, curPtr))
			done = true
			return status
		}
		if preCommits != 0 {
			fh.CommitDirect(int(preCommits))
		}
		if wbCount != 0 {
			if wbAddr == nil || wbData == nil || wbCount < 0 || wbCount > C.HOST_WB_INLINE || unsafe.Sizeof(Change{}) != C.HOST_WB_REC {
				done = true
				return -1
			}
			records := unsafe.Slice((*Change)(unsafe.Pointer(wbData)), int(wbCount))
			if !fh.PublishPtr((*Address)(unsafe.Pointer(wbAddr)), records) {
				done = true
				return -1
			}
		}
		if pendingCommits != 0 {
			fh.CommitDirect(int(pendingCommits))
		}
		status = C.int(fh.ReadSlotPtr(addrPtr, keyPtr, origPtr, curPtr))
		done = true
		return status
	}
	if preCommits != 0 {
		dc := active.ext.dc
		if dc == nil {
			panic("unexpected direct commit")
		}
		dc.CommitDirect(int(preCommits))
	}
	if wbCount != 0 {
		if wbAddr == nil || wbData == nil || wbCount < 0 || wbCount > C.HOST_WB_INLINE || unsafe.Sizeof(Change{}) != C.HOST_WB_REC {
			done = true
			return -1
		}
		records := unsafe.Slice((*Change)(unsafe.Pointer(wbData)), int(wbCount))
		if !active.ext.w.Publish(*(*Address)(unsafe.Pointer(wbAddr)), records) {
			done = true
			return -1
		}
	}
	if pendingCommits != 0 {
		dc := active.ext.dc
		if dc == nil {
			panic("unexpected direct commit")
		}
		dc.CommitDirect(int(pendingCommits))
	}
	o, c, warm, ok := active.ext.w.ReadSlot(*(*Address)(unsafe.Pointer(addr)), *(*Word)(unsafe.Pointer(key)))
	if !ok {
		done = true
		return -1
	}
	*(*Word)(unsafe.Pointer(original)) = o
	*(*Word)(unsafe.Pointer(current)) = c
	done = true
	return C.int(Bool(warm))
}

//export goWBApply
func goWBApply(id C.uintptr_t, addr, data *C.uint8_t, count C.size_t, preCommits, pendingCommits C.int) (status C.int) {
	if count == 0 && preCommits == 0 && pendingCommits == 0 {
		return 0
	}
	stack := lookupHandle(uintptr(id))
	defer stack.guardStorage(&status, 0, "apply")
	if stack.fault != nil {
		return 0
	}
	active := &stack.active[len(stack.active)-1]
	fh := active.fh
	if fh != nil {
		if preCommits != 0 {
			fh.CommitDirect(int(preCommits))
		}
		if count != 0 {
			if addr == nil || data == nil || count > 64 || unsafe.Sizeof(Change{}) != 96 {
				return 0
			}
			records := unsafe.Slice((*Change)(unsafe.Pointer(data)), int(count))
			if !fh.PublishPtr((*Address)(unsafe.Pointer(addr)), records) {
				return 0
			}
		}
		if pendingCommits != 0 {
			fh.CommitDirect(int(pendingCommits))
		}
		return 1
	}
	if preCommits != 0 {
		dc := active.ext.dc
		if dc == nil {
			panic("unexpected direct commit")
		}
		dc.CommitDirect(int(preCommits))
	}
	if count != 0 {
		if addr == nil || data == nil || count > 64 || unsafe.Sizeof(Change{}) != 96 {
			return 0
		}
		records := unsafe.Slice((*Change)(unsafe.Pointer(data)), int(count))
		if !active.ext.w.Publish(*(*Address)(unsafe.Pointer(addr)), records) {
			return 0
		}
	}
	if pendingCommits != 0 {
		dc := active.ext.dc
		if dc == nil {
			panic("unexpected direct commit")
		}
		dc.CommitDirect(int(pendingCommits))
	}
	return 1
}

//export goLogBatch
func goLogBatch(id C.uintptr_t, recs *C.LogRec, count C.int, data *C.uint8_t, dataLen C.size_t) (ok C.int) {
	stack := lookupHandle(uintptr(id))
	defer stack.guardDirect(&ok, "query_11")
	if stack.fault != nil {
		return 0
	}
	if !stack.flushLogsSlice(recs, int(count), data, int(dataLen)) {
		return 0
	}
	return 1
}

//export goDirectRevert
func goDirectRevert(id C.uintptr_t, innerCommits C.int) (ok C.int) {
	stack := lookupHandle(uintptr(id))
	defer stack.guardDirect(&ok, "query_9")
	if stack.fault != nil {
		return 0
	}
	active := &stack.active[len(stack.active)-1]
	if active.fh != nil {
		active.fh.RevertDirect(int(innerCommits))
		return 1
	}
	dc := active.ext.dc
	if dc == nil {
		panic("unexpected direct revert")
	}
	dc.RevertDirect(int(innerCommits))
	return 1
}

//go:noinline
func (st *HostStack) guardCreateCommitPanic(x any, ok *C.int) {
	wbPhase := st.wbPhase
	st.wbPhase = false
	if x != nil {
		if wbPhase {
			st.poison(x, "apply")
			atomic.AddUint64(&poisonedStorage, 1)
		} else {
			st.poison(x, "query_9")
		}
	}
	if st.fault != nil {
		*ok = 0
	}
}

//export goDirectCreateCommit
func goDirectCreateCommit(id C.uintptr_t, wbAddr, wbData *C.uint8_t, wbCount, preCommits, pendingCommits C.int, code *C.uint8_t, codeLen C.size_t) (ok C.int) {
	stack := lookupHandle(uintptr(id))
	if stack.fault != nil {
		return 0
	}
	stack.wbPhase = false
	done := false
	defer func() {
		if !done {
			stack.guardCreateCommitPanic(recover(), &ok)
		}
	}()
	active := &stack.active[len(stack.active)-1]
	if active.fh == nil {
		panic("unexpected direct create commit")
	}
	if preCommits != 0 {
		active.fh.CommitDirect(int(preCommits))
	}
	if wbCount != 0 {
		if wbAddr == nil || wbData == nil || wbCount < 0 || wbCount > C.HOST_WB_INLINE || unsafe.Sizeof(Change{}) != C.HOST_WB_REC {
			done = true
			return 0
		}
		stack.wbPhase = true
		if !active.fh.PublishPtr((*Address)(unsafe.Pointer(wbAddr)), unsafe.Slice((*Change)(unsafe.Pointer(wbData)), int(wbCount))) {
			stack.wbPhase = false
			done = true
			return 0
		}
		stack.wbPhase = false
	}
	if pendingCommits != 0 {
		active.fh.CommitDirect(int(pendingCommits))
	}
	var deployed []byte
	if codeLen > 0 {
		if code == nil || codeLen > 0x7fffffff {
			done = true
			return 0
		}
		deployed = unsafe.Slice((*byte)(unsafe.Pointer(code)), int(codeLen))
	}
	active.fh.FinishDirectCreate(deployed)
	done = true
	return 1
}

//export goBigOutput
func goBigOutput(id C.uintptr_t, data *C.uint8_t, n C.size_t) (ok C.int) {
	if data == nil || n == 0 || n > 0x7fffffff {
		return 0
	}
	var stack *HostStack
	defer func() {
		if x := recover(); x != nil {
			if stack != nil {
				stack.poison(x, "output")
			}
			ok = 0
		}
	}()
	stack = lookupHandle(uintptr(id))
	if stack.fault != nil {
		return 0
	}
	sz := int(n)
	src := unsafe.Slice((*byte)(unsafe.Pointer(data)), sz)
	if dst := stack.outBuf; dst != nil {
		buf := *dst
		if cap(buf) >= sz {
			buf = buf[:sz]
		} else {
			buf = make([]byte, sz)
		}
		copy(buf, src)
		*dst = buf
		stack.bigOut = buf[:sz:sz]
	} else {
		out := make([]byte, sz)
		copy(out, src)
		stack.bigOut = out
	}
	return 1
}

//export goDirectInvalid
func goDirectInvalid(id C.uintptr_t, status C.int, gasLeft C.int64_t) {
	stack := lookupHandle(uintptr(id))
	stack.poison(fmt.Sprintf("invalid EVMC result %d gas %d", int(status), int64(gasLeft)), "query_9")
}

// Two banks of three groups (primary, speculative, system), each with
// aligned uint64 totals for completed root and nested bytecode frames.
var totals = func() *[12]uint64 {
	p := os.Getenv("COVERAGE")
	if p == "" {
		return new([12]uint64)
	}
	f, err := os.OpenFile(p, os.O_RDWR, 0600)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	b, err := syscall.Mmap(int(f.Fd()), 0, 96, syscall.PROT_WRITE|syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		panic(err)
	}
	return (*[12]uint64)(unsafe.Pointer(&b[0]))
}()

const (
	traceInAttemptBit uint32 = 1 << 31
	traceAbortMask    uint32 = 0x7fff
	traceRootShift           = 15
	traceRootMask     uint32 = 0xffff
)

// Trace packs frame accounting into 8 bytes so vm.EVM stays in its 480-byte size class.
type Trace struct {
	nested uint32 // nested frame count (both serial and inside an OCC attempt)
	meta   uint32 // bit 31 = inAttempt, bits 30..15 = root frames, bits 14..0 = dependency aborts
}

var occ [6]uint64
var conflicts, acknowledged, publishedAborts, unscopedAborts uint64

func (t *Trace) DependencyAbort(fault bool) {
	atomic.AddUint64(&conflicts, 1)
	if t.meta&traceInAttemptBit == 0 {
		atomic.AddUint64(&unscopedAborts, 1)
	}
	if fault {
		atomic.AddUint64(&acknowledged, 1)
	}
	if t.meta&traceAbortMask < traceAbortMask {
		t.meta++
	}
}

func (t *Trace) BeginAttempt() { t.nested = 0; t.meta = traceInAttemptBit }
func (t *Trace) Dispatch(depth int) {
	if t.meta&traceInAttemptBit != 0 {
		if depth > 0 {
			t.nested++
		} else {
			t.meta += 1 << traceRootShift
		}
	}
}
func (t *Trace) EndAttempt() [3]uint64 {
	m := t.meta
	a0 := uint64((m >> traceRootShift) & traceRootMask)
	a1 := uint64(t.nested)
	a2 := uint64(m & traceAbortMask)
	t.nested = 0
	t.meta = 0
	i := 0
	if Replacement {
		i = 6
	}
	atomic.AddUint64(&totals[i], a0)
	atomic.AddUint64(&totals[i+1], a1)
	atomic.AddUint64(&occ[0], 1)
	atomic.AddUint64(&occ[1], a0)
	atomic.AddUint64(&occ[2], a1)
	return [3]uint64{a0, a1, a2}
}
func PublishAttempt(a [3]uint64) {
	if a[2] != 0 {
		atomic.AddUint64(&publishedAborts, a[2])
	}
	atomic.AddUint64(&occ[3], 1)
	atomic.AddUint64(&occ[4], a[0])
	atomic.AddUint64(&occ[5], a[1])
}

func (t *Trace) RecordNested(n uint64) {
	if t.meta&traceInAttemptBit != 0 {
		return
	}
	t.nested += uint32(n)
}

var totalsRootGuillotine = &totals[6]

func (t *Trace) TryRecordRootGuillotine() bool {
	if t.meta&traceInAttemptBit != 0 {
		return true
	}
	if t.nested == 0 {
		atomic.AddUint64(totalsRootGuillotine, 1)
		return true
	}
	return false
}

//go:noinline
func (t *Trace) RecordRootGuillotineSlow(system bool) {
	if t.meta&traceInAttemptBit != 0 {
		return
	}
	i := 6
	if system {
		i = 10
	}
	if nested := uint64(t.nested); nested != 0 {
		atomic.AddUint64(&totals[i+1], nested)
		t.nested = 0
	}
	atomic.AddUint64(&totals[i], 1)
}

func (t *Trace) RecordFrame(depth int, pre, system bool) {
	if t.meta&traceInAttemptBit != 0 {
		return
	}
	if depth > 0 {
		t.nested++
		return
	}
	i := 0
	if Replacement {
		i = 6
	}
	if system {
		i += 4
	} else if pre {
		i += 2
	}
	nested := uint64(t.nested)
	if nested != 0 {
		atomic.AddUint64(&totals[i+1], nested)
		t.nested = 0
	}
	atomic.AddUint64(&totals[i], 1)
}

func (t *Trace) Record(depth int, gas uint64, pre, system bool, to Address, r Result) {
	t.RecordFrame(depth, pre, system)
}
