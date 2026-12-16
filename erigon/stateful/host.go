package stateful

/*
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

func acquireHandle(st *HostStack) uintptr {
	if st.poolSlot > 0 {
		poolIdx := uint64(st.poolSlot - 1)
		slot := &hostStackPool[poolIdx]
		gen := (slot.gen + 1) & handleGenMask
		if gen == 0 {
			gen = 1
		}
		slot.gen = gen
		atomic.StoreUint64(&slot.activeGen, gen)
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
	if id != 0 && id&handleFallback == 0 {
		if idx := id & handleMask; idx < hostStackPoolSlots {
			slot := &hostStackPool[idx]
			if atomic.LoadUint64(&slot.activeGen) == uint64(id)>>handleBits {
				return &slot.stack
			}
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
			atomic.StoreUint64(&hostStackPool[idx].activeGen, 0)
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
	id           uintptr
	slotGen      uint64
	poolSlot     int32
	active       []activeEntry
	inlineActive [4]activeEntry
	arg          C.ExecArg
	fcReq        FastCallReq
	fcPrep       FastCallPrep
	hashes       []Word
	pinner       runtime.Pinner
	pinned       bool
	deep         bool
	wbPhase      bool
	borrowDepth  uint16
	borrowOwner  uint16
	// The active native call is synchronous. No sibling can run concurrently.
	// A panic (including a versioned state conflict) poisons the complete tree.
	// Re-raise it in Go on each return, after native cleanup and synchronous return.
	fault     any
	Cancelled bool
	turn      cancellation
}

// HostStackPoolSlots sizes both the stack pool and its paired state hosts.
const HostStackPoolSlots = 64

const hostStackPoolSlots = HostStackPoolSlots

type hostStackPoolSlot struct {
	inUse     uint32
	_         [4]byte
	activeGen uint64
	gen       uint64
	_         [40]byte
	stack     HostStack
}

var (
	hostStackPool       [hostStackPoolSlots]hostStackPoolSlot
	hostStackPoolCursor atomic.Uint64
)

func AcquireHostStackFor(hint uintptr) *HostStack {
	if atomic.LoadUint32(&hostStackPool[0].inUse) == 0 && atomic.CompareAndSwapUint32(&hostStackPool[0].inUse, 0, 1) {
		st := &hostStackPool[0].stack
		st.poolSlot = 1
		return st
	}
	return acquireHostStackSlow(hint)
}

//go:noinline
func acquireHostStackSlow(hint uintptr) *HostStack {
	start := uint64(hint >> 9)
	for i := uint64(0); i < 8; i++ {
		idx := 1 + ((start + i*17) % (hostStackPoolSlots - 1))
		if atomic.LoadUint32(&hostStackPool[idx].inUse) == 0 && atomic.CompareAndSwapUint32(&hostStackPool[idx].inUse, 0, 1) {
			st := &hostStackPool[idx].stack
			st.poolSlot = int32(idx) + 1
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
	st.poolSlot = 0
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
	atomic.StoreUint32(&hostStackPool[idx].inUse, 0)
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
		stack.borrowDepth = 0
		stack.borrowOwner = 0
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

func a(v Address) C.A         { return *(*C.A)(unsafe.Pointer(&v)) }
func w(v Word) C.W            { return *(*C.W)(unsafe.Pointer(&v)) }
func address(v C.A) Address   { return *(*Address)(unsafe.Pointer(&v)) }
func word(v C.W) Word         { return *(*Word)(unsafe.Pointer(&v)) }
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
		fc.call_out_inline = 0
		fc.direct_ready = 0
	}
}

//export goFastCall
func goFastCall(id C.uintptr_t, req *C.guillotine_fast_call_req_v1, fc *C.FastCallCtx) {
	stack := lookupHandle(uintptr(id))
	prevBorrow := stack.borrowDepth
	stack.wbPhase = false
	done := false
	defer func() {
		if !done {
			stack.guardFastCallPanic(recover(), fc, prevBorrow)
		}
	}()
	if stack.fault != nil {
		fc.result = C.Res{status_code: -1}
		fc.call_out_inline = 0
		fc.direct_ready = 0
		done = true
		return
	}
	if req == nil {
		panic("nil fast call request")
	}
	active := &stack.active[len(stack.active)-1]
	fh := active.fh
	prep := &stack.fcPrep
	var directCode []byte
	if fh != nil && fc.pre_commits == 0 && fc.pending_commits == 0 && fc.log_count == 0 {
		var wbRecords []Change
		var wbAddr Address
		if fc.wb_count != 0 {
			cnt := int(fc.wb_count)
			if cnt <= 0 || cnt > C.HOST_WB_INLINE || fc.wb_data == nil || unsafe.Sizeof(Change{}) != C.HOST_WB_REC {
				fc.wb_failed = 1
				fc.result = C.Res{status_code: -1}
				done = true
				return
			}
			wbAddr = address(fc.wb_addr)
			wbRecords = unsafe.Slice((*Change)(unsafe.Pointer(fc.wb_data)), cnt)
		}
		fcReq := &stack.fcReq
		fcReq.To = address(req.recipient)
		fcReq.CodeAddress = address(req.code_address)
		fcReq.Value = word(req.value)
		fcReq.AvailableGas = uint64(req.available_gas)
		fcReq.RequestedGas = uint64(req.requested_gas)
		fcReq.ColdSurcharge = uint64(req.cold_surcharge)
		fcReq.WarmDelegateCost = uint64(req.warm_delegate_cost)
		fcReq.ColdDelegateCost = uint64(req.cold_delegate_cost)
		fcReq.Kind = int(req.kind)
		fcReq.Static = req.flags&1 != 0
		fcReq.PragueDelegation = req.prague_delegation != 0
		fcReq.TryDirect = fc.try_direct != 0
		var wbOK bool
		directCode, wbOK = fh.PublishAndPrepareFastCall(wbAddr, wbRecords, fcReq, prep)
		if !wbOK {
			fc.wb_failed = 1
			fc.result = C.Res{status_code: -1}
			done = true
			return
		}
	} else {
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
			if cnt <= 0 || cnt > C.HOST_WB_INLINE || fc.wb_data == nil || (fh == nil && active.ext.w == nil) || unsafe.Sizeof(Change{}) != C.HOST_WB_REC {
				fc.wb_failed = 1
				fc.result = C.Res{status_code: -1}
				done = true
				return
			}
			records := unsafe.Slice((*Change)(unsafe.Pointer(fc.wb_data)), cnt)
			stack.wbPhase = true
			var ok bool
			if fh != nil {
				ok = fh.Publish(address(fc.wb_addr), records)
			} else {
				ok = active.ext.w.Publish(address(fc.wb_addr), records)
			}
			stack.wbPhase = false
			if !ok {
				fc.wb_failed = 1
				fc.result = C.Res{status_code: -1}
				done = true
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
				fc.wb_failed = 1
				fc.result = C.Res{status_code: -1}
				done = true
				return
			}
		}
		if fh != nil {
			fcReq := &stack.fcReq
			fcReq.To = address(req.recipient)
			fcReq.CodeAddress = address(req.code_address)
			fcReq.Value = word(req.value)
			fcReq.AvailableGas = uint64(req.available_gas)
			fcReq.RequestedGas = uint64(req.requested_gas)
			fcReq.ColdSurcharge = uint64(req.cold_surcharge)
			fcReq.WarmDelegateCost = uint64(req.warm_delegate_cost)
			fcReq.ColdDelegateCost = uint64(req.cold_delegate_cost)
			fcReq.Kind = int(req.kind)
			fcReq.Static = req.flags&1 != 0
			fcReq.PragueDelegation = req.prague_delegation != 0
			fcReq.TryDirect = fc.try_direct != 0
			directCode = fh.PrepareFastCall(fcReq, prep)
		} else {
			*prep = FastCallPrep{}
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
		}
	}
	req.extra_gas = C.uint64_t(prep.ExtraGas)
	if prep.OOG {
		req.oog = 1
		fc.result = C.Res{status_code: C.EVMC_OUT_OF_GAS}
		done = true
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
		fc.fc_has_delegate = 1
		fc.fc_delegate_addr = a(prep.DelegateAddr)
	}
	if prep.Mode == 1 {
		n := len(directCode)
		if prep.HasCodeHash {
			fc.direct_code_hash = w(prep.CodeHash)
			fc.direct_fetch_addr = a(prep.FetchCodeAddr)
			fc.direct_has_hash = 1
		}
		if n > 256 {
			if fc.has_hashed_exec != 0 && prep.HasCodeHash && prep.AllowOmitCode {
				fc.code_dst = nil
				fc.code_pinned = 0
			} else {
				p := unsafe.SliceData(directCode)
				stack.pinner.Pin(p)
				stack.pinned = true
				fc.code_dst = (*C.uint8_t)(unsafe.Pointer(p))
				fc.code_pinned = 1
			}
		} else {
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
				fc.code_heap = 1
			}
			copy(unsafe.Slice((*byte)(unsafe.Pointer(dst)), n), directCode)
		}
		fc.direct_code_len = C.size_t(n)
		fc.direct_sender = a(prep.Sender)
		fc.direct_recipient = a(prep.Recipient)
		fc.direct_code_addr = a(prep.CodeAddress)
		fc.direct_value = w(prep.Value)
		if prep.Static {
			fc.direct_static = 1
		}
		fc.direct_ready = 1
		done = true
		return
	}
	fc.result = C.Res{}
	if prep.Mode == 2 {
		fc.fc_empty_ok = 1
		fc.result.gas_left = C.int64_t(prep.ForwardedGas)
		done = true
		return
	}
	canBorrowCall := req.kind == C.EVMC_CALL || req.kind == C.EVMC_DELEGATECALL || req.kind == C.EVMC_CALLCODE
	if canBorrowCall && len(stack.active) <= 0xffff {
		stack.borrowDepth = uint16(len(stack.active))
	} else {
		stack.borrowDepth = 0
	}
	var input []byte
	if req.input_size == 0 {
		input = emptyBytes
	} else if canBorrowCall && (fh != nil && fh.AllowsBorrowedInput() || fh == nil && active.ext.ib != nil && active.ext.ib.AllowsBorrowedInput()) {
		input = borrowCBytes(req.input_data, req.input_size)
	} else {
		input = copyCBytes(req.input_data, req.input_size)
	}
	r := active.host().Call(Message{
		From:        address(req.sender),
		To:          address(req.recipient),
		CodeAddress: prep.EffCodeAddr,
		Value:       word(req.value),
		Gas:         prep.ForwardedGas,
		Kind:        int(req.kind),
		Depth:       int(req.depth),
		Static:      req.flags&1 != 0,
		Delegated:   prep.Delegated,
		Input:       input,
	})
	if n := len(stack.active); n > 0 && n <= 0xffff && stack.borrowOwner == uint16(n) {
		stack.borrowOwner = 0
	}
	stack.borrowDepth = prevBorrow
	if stack.fault != nil {
		fc.result = C.Res{status_code: -1}
		fc.call_out_inline = 0
		fc.direct_ready = 0
		done = true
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
			fc.call_out_inline = 1
		} else {
			fc.result.output_data = (*C.uint8_t)(C.CBytes(r.Output))
		}
	}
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

//go:noinline
func releaseOnly(r C.Res) {
	C.release_host(&r)
}

//go:noinline
func takeBigOutput(r C.Res, dst *[]byte) []byte {
	if r.release != nil {
		defer C.release_host(&r)
	}
	if dst != nil && r.output_size > 0 && r.output_size <= 0x7fffffff {
		n := int(r.output_size)
		buf := append((*dst)[:0], unsafe.Slice((*byte)(unsafe.Pointer(r.output_data)), n)...)
		*dst = buf
		return buf[:n:n]
	}
	return copyCBytes(r.output_data, r.output_size)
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
	if t == nil {
		if !reuse || len(stack.active) == 1 {
			stack.arg.lazy_tx = 1
			stack.arg.hash_count = C.size_t(len(hashes))
			if len(hashes) > 0 || stack.hashes != nil {
				stack.hashes = hashes
			}
		}
	} else if !t.Reuse || len(stack.active) == 1 {
		hasTP := active.fh != nil || active.ext.tp != nil
		if t.Lazy && hasTP {
			stack.arg.lazy_tx = 1
			stack.arg.hash_count = C.size_t(len(t.Hashes))
			stack.hashes = t.Hashes
		} else {
			if t.Number > 1<<63-1 || t.Time > 1<<63-1 || t.Limit > 1<<63-1 {
				panic("EVMC block context exceeds int64")
			}
			stack.arg.lazy_tx = 0
			stack.arg.tx = C.TxVal{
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
			stack.arg.hash_count = C.size_t(len(t.Hashes))
			stack.hashes = t.Hashes
		}
	}
	// Client creation owns code deposit. Execute initcode as a funded frame.
	stack.arg.msg = C.MsgVal{
		code_address: a(m.CodeAddress),
		sender:       a(m.From),
		recipient:    a(m.To),
		value:        w(m.Value),
		gas:          C.int64_t(m.Gas),
		depth:        C.int32_t(m.Depth),
		flags:        C.uint32_t(Bool(m.Static)),
	}
	stack.arg.copied = 0
	stack.arg.wb_count = 0
	stack.arg.log_count = 0
	stack.arg.log_data_len = 0
	stack.arg.pre_commits = 0
	stack.arg.pending_commits = 0
	if m.HasCodeHash {
		stack.arg.has_code_hash = 1
		stack.arg.code_hash = w(m.CodeHash)
	} else {
		stack.arg.has_code_hash = 0
	}
	if fh != nil {
		if fh.AllowsDirectCall() {
			stack.arg.allow_direct = 1
			stack.arg.allow_logs = 1
		} else {
			stack.arg.allow_direct = 0
			stack.arg.allow_logs = 0
		}
	} else if dc != nil && dc.AllowsDirectCall() {
		stack.arg.allow_direct = 1
		if active.ext.lb != nil {
			stack.arg.allow_logs = 1
		} else {
			stack.arg.allow_logs = 0
		}
	} else {
		stack.arg.allow_direct = 0
		stack.arg.allow_logs = 0
	}
	if stack.borrowOwner != 0 {
		stack.arg.no_inline = 1
	} else {
		stack.arg.no_inline = 0
	}
	var hashesPtr *C.W
	if len(stack.hashes) > 0 {
		hashesPtr = (*C.W)(unsafe.Pointer(unsafe.SliceData(stack.hashes)))
	}
	r := C.execute_host(C.uintptr_t(id), &stack.arg, ptr(code), C.size_t(len(code)), ptr(m.Input), C.size_t(len(m.Input)), hashesPtr, C.int(m.Revision))
	if r.status_code == C.EVMC_NEED_DEEP_STACK {
		return Result{}, true
	}
	if stack.fault == nil && r.status_code == 0 && stack.arg.pre_commits != 0 {
		pre := int(stack.arg.pre_commits)
		stack.arg.pre_commits = 0
		if fh != nil {
			fh.CommitDirect(pre)
		} else {
			if dc == nil {
				panic("unexpected direct commit")
			}
			dc.CommitDirect(pre)
		}
	}
	if stack.fault == nil && r.status_code == 0 && stack.arg.wb_count != 0 {
		off := int(stack.arg.wb_off)
		cnt := int(stack.arg.wb_count)
		stack.arg.wb_count = 0
		if off < 0 || cnt <= 0 || cnt > C.HOST_WB_INLINE || off+cnt*C.HOST_WB_REC > C.HOST_INLINE_OUT ||
			!stack.flushWBSlice(address(stack.arg.wb_addr), &stack.arg.out[off], cnt) {
			r.status_code = -1
			if stack.fault == nil && len(stack.active) > 1 {
				stack.poison(fmt.Sprintf("invalid EVMC result -1 gas %d", r.gas_left), "apply")
				atomic.AddUint64(&poisonedStorage, 1)
			}
		}
	}
	if stack.fault == nil && r.status_code >= 0 && stack.arg.pending_commits != 0 {
		pc := int(stack.arg.pending_commits)
		stack.arg.pending_commits = 0
		if fh != nil {
			fh.CommitDirect(pc)
		} else {
			if dc == nil {
				panic("unexpected direct commit")
			}
			dc.CommitDirect(pc)
		}
	}
	if stack.fault == nil && r.status_code == 0 && stack.arg.log_count != 0 {
		loff := int(stack.arg.log_off)
		lcnt := int(stack.arg.log_count)
		ldlen := int(stack.arg.log_data_len)
		stack.arg.log_count = 0
		hdrBytes := lcnt * int(C.sizeof_LogRec)
		var dptr *C.uint8_t
		if ldlen > 0 && loff+hdrBytes+ldlen <= C.HOST_INLINE_OUT {
			dptr = &stack.arg.out[loff+hdrBytes]
		}
		if loff < 0 || lcnt <= 0 || lcnt > C.HOST_LOG_INLINE || ldlen < 0 || loff+hdrBytes+ldlen > C.HOST_INLINE_OUT ||
			!stack.flushLogsSlice((*C.LogRec)(unsafe.Pointer(&stack.arg.out[loff])), lcnt, dptr, ldlen) {
			r.status_code = -1
			if stack.fault == nil && len(stack.active) > 1 {
				stack.poison(fmt.Sprintf("invalid EVMC result -1 gas %d", r.gas_left), "query_11")
			}
		}
	}
	copied := stack.arg.copied != 0
	if stack.fault != nil {
		if fh != nil {
			if fh.DirectDepth() > baseDirect {
				fh.UnwindDirect(baseDirect, stack)
			}
		} else if dc != nil && dc.DirectDepth() > baseDirect {
			dc.UnwindDirect(baseDirect, stack)
		}
		if r.release != nil {
			releaseOnly(r)
		}
		stack.turn.Frames = append(stack.turn.Frames, abortedFrame{len(code), m.Gas, m.Depth + 1, int(r.status_code), location()})
		atomic.AddUint64(&poisonedFrames, 1)
		if r.status_code == -1 {
			atomic.AddUint64(&cancelledInternal, 1)
		} else if r.status_code < 0 {
			atomic.AddUint64(&cancelledOther, 1)
		}
		panic(stack.fault)
	}
	if r.status_code < 0 || r.status_code > 17 || r.status_code == 15 || r.status_code == 16 ||
		(!copied && r.output_size != 0 && r.output_data == nil) ||
		(copied && (r.output_size == 0 || r.output_size > C.HOST_INLINE_OUT)) ||
		r.gas_left < 0 || uint64(r.gas_left) > m.Gas ||
		(r.status_code != 0 && r.gas_refund != 0) ||
		(r.status_code != 0 && r.status_code != 2 && (r.gas_left != 0 || r.output_size != 0)) {
		if fh != nil {
			if fh.DirectDepth() > baseDirect {
				fh.UnwindDirect(baseDirect, stack)
			}
		} else if dc != nil && dc.DirectDepth() > baseDirect {
			dc.UnwindDirect(baseDirect, stack)
		}
		if r.release != nil {
			releaseOnly(r)
		}
		panic(fmt.Sprintf("invalid EVMC result %d gas %d", r.status_code, r.gas_left))
	}
	var out []byte
	if r.output_size == 0 {
		if r.release != nil {
			releaseOnly(r)
		}
		out = emptyBytes
	} else if copied {
		n := int(r.output_size)
		if m.BorrowOutput && len(stack.active) > 1 && len(stack.active)-1 <= 0xffff &&
			stack.borrowDepth == uint16(len(stack.active)-1) && stack.borrowOwner == 0 {
			stack.borrowOwner = uint16(len(stack.active) - 1)
			out = unsafe.Slice((*byte)(unsafe.Pointer(&stack.arg.out[0])), n)
		} else if m.OutputBuf != nil {
			buf := append((*m.OutputBuf)[:0], unsafe.Slice((*byte)(unsafe.Pointer(&stack.arg.out[0])), n)...)
			*m.OutputBuf = buf
			out = buf[:n:n]
		} else {
			out = make([]byte, n)
			copy(out, unsafe.Slice((*byte)(unsafe.Pointer(&stack.arg.out[0])), n))
		}
	} else {
		out = takeBigOutput(r, m.OutputBuf)
	}
	return Result{Status: int(r.status_code), Left: uint64(r.gas_left), Refund: int64(r.gas_refund), Output: out}, false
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
		if preCommits == 0 && pendingCommits == 0 {
			if wbCount == 0 {
				o, c, warm, ok := fh.ReadSlot(*(*Address)(unsafe.Pointer(addr)), *(*Word)(unsafe.Pointer(key)))
				if !ok {
					done = true
					return -1
				}
				*(*Word)(unsafe.Pointer(original)) = o
				*(*Word)(unsafe.Pointer(current)) = c
				done = true
				return C.int(Bool(warm))
			}
			if wbAddr == nil || wbData == nil || wbCount < 0 || wbCount > C.HOST_WB_INLINE || unsafe.Sizeof(Change{}) != C.HOST_WB_REC {
				done = true
				return -1
			}
			records := unsafe.Slice((*Change)(unsafe.Pointer(wbData)), int(wbCount))
			o, c, warm, ok := fh.PublishAndReadSlot(*(*Address)(unsafe.Pointer(wbAddr)), records, *(*Address)(unsafe.Pointer(addr)), *(*Word)(unsafe.Pointer(key)))
			if !ok {
				done = true
				return -1
			}
			*(*Word)(unsafe.Pointer(original)) = o
			*(*Word)(unsafe.Pointer(current)) = c
			done = true
			return C.int(Bool(warm))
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
			if !fh.Publish(*(*Address)(unsafe.Pointer(wbAddr)), records) {
				done = true
				return -1
			}
		}
		if pendingCommits != 0 {
			fh.CommitDirect(int(pendingCommits))
		}
		o, c, warm, ok := fh.ReadSlot(*(*Address)(unsafe.Pointer(addr)), *(*Word)(unsafe.Pointer(key)))
		if !ok {
			done = true
			return -1
		}
		*(*Word)(unsafe.Pointer(original)) = o
		*(*Word)(unsafe.Pointer(current)) = c
		done = true
		return C.int(Bool(warm))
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
			if !fh.Publish(*(*Address)(unsafe.Pointer(addr)), records) {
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
		if !active.fh.Publish(*(*Address)(unsafe.Pointer(wbAddr)), unsafe.Slice((*Change)(unsafe.Pointer(wbData)), int(wbCount))) {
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
