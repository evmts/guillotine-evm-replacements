package stateful

/*
#cgo linux LDFLAGS: -ldl -pthread
#include "host.h"
*/
import "C"
import (
	"fmt"
	"os"
	"runtime"
	"runtime/cgo"
	"sync/atomic"
	"syscall"
	"unsafe"
)

type Address = [20]byte
type Word = [32]byte

// One handle spans the synchronous invocation tree. The caller is blocked
// during each child, including when the deep worker runs on another thread.
type HostStack struct {
	id     cgo.Handle
	active []Host
	fault  any
	deep   bool
}

func (stack *HostStack) push(h Host) cgo.Handle {
	if len(stack.active) == 0 {
		stack.id = cgo.NewHandle(stack)
	}
	stack.active = append(stack.active, h)
	return stack.id
}

func (stack *HostStack) pop() {
	n := len(stack.active) - 1
	stack.active[n] = nil
	stack.active = stack.active[:n]
	if n == 0 {
		stack.fault = nil
		stack.id.Delete()
		stack.id = 0
	}
}

type Message struct {
	Stack                 *HostStack
	Revision              int
	From, To, CodeAddress Address
	Value, Salt           Word
	Gas                   uint64
	Static, Delegated     bool
	Kind, Depth           int
	Input                 []byte
}

type Tx struct {
	Price, Random, Chain, Base, Blob Word
	Origin, Miner                    Address
	Number, Time, Limit              uint64
	Hashes                           []Word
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

func a(v Address) C.A         { return *(*C.A)(unsafe.Pointer(&v)) }
func w(v Word) C.W            { return *(*C.W)(unsafe.Pointer(&v)) }
func address(v C.A) Address   { return *(*Address)(unsafe.Pointer(&v)) }
func word(v C.W) Word         { return *(*Word)(unsafe.Pointer(&v)) }
func ptr(b []byte) *C.uint8_t { return (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(b))) }
func bytes(p *C.uint8_t, n C.size_t) []byte {
	if n > 0x7fffffff {
		panic("oversize EVMC output")
	}
	if n == 0 {
		return []byte{}
	}
	return C.GoBytes(unsafe.Pointer(p), C.int(n))
}

// Keep callbacks from unwinding through Zig and bypassing its frame cleanup.
// The first panic poisons this synchronous tree, including handled child errors.
func (stack *HostStack) guardQuery(q *C.Query) {
	if x := recover(); x != nil && stack.fault == nil {
		stack.fault = x
	}
	if stack.fault != nil {
		q.n = 0
		q.v = C.W{}
		if q.op == C.CALL {
			q.result.status_code = -1
		}
	}
}

//export goState
func goState(id C.uintptr_t, q *C.Query) {
	stack := cgo.Handle(id).Value().(*HostStack)
	defer stack.guardQuery(q)
	if stack.fault != nil {
		return
	}
	h := stack.active[len(stack.active)-1]
	if q.op == C.CALL {
		m := q.msg
		if m.gas < 0 {
			panic("negative child gas")
		}
		r := h.Call(Message{From: address(m.sender), To: address(m.recipient), CodeAddress: address(m.code_address), Value: word(m.value), Salt: word(m.create2_salt), Gas: uint64(m.gas), Kind: int(m.kind), Depth: int(m.depth), Static: m.flags&1 != 0, Delegated: m.flags&2 != 0, Input: bytes(m.input_data, m.input_size)})
		q.result.status_code = C.enum_evmc_status_code(r.Status)
		q.result.gas_left = C.int64_t(r.Left)
		q.result.gas_refund = C.int64_t(r.Refund)
		q.result.create_address = a(r.Created)
		if len(r.Output) > 0 {
			q.result.output_data = (*C.uint8_t)(C.CBytes(r.Output))
			q.result.output_size = C.size_t(len(r.Output))
		}
		return
	}
	var topics []Word
	if q.op == C.LOG {
		topics = unsafe.Slice((*Word)(unsafe.Pointer(q.topics)), int(q.n))
	}
	v, n := h.Query(int(q.op), address(q.a), address(q.b), word(q.k), word(q.v), uint64(q.n), unsafe.Slice((*byte)(unsafe.Pointer(q.data)), int(q.len)), topics)
	q.v = w(v)
	q.n = C.uint64_t(n)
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
	jobs    chan deepJob
	replies chan deepReply
}

var idleDeep = make(chan *deepWorker, min(runtime.GOMAXPROCS(0), 8))

func runDeep(j deepJob) (reply deepReply) {
	defer func() { reply.fault = recover() }()
	stack := j.msg.Stack
	stack.deep = true
	defer func() { stack.deep = false }()
	reply.result = executeNative(j.h, j.tx, j.msg, j.code)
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
		job = deepJob{}
		w.replies <- answer
		answer = deepReply{}
	}
}

func executeDeep(j deepJob) Result {
	var w *deepWorker
	select {
	case w = <-idleDeep:
	default:
		w = &deepWorker{make(chan deepJob), make(chan deepReply)}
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
	if m.Depth >= 3 {
		if m.Stack == nil {
			m.Stack = new(HostStack)
		}
		if !m.Stack.deep {
			return executeDeep(deepJob{h, t, m, code})
		}
	}
	return executeNative(h, t, m, code)
}

func executeNative(h Host, t Tx, m Message, code []byte) Result {
	if t.Number > 1<<63-1 || t.Time > 1<<63-1 || t.Limit > 1<<63-1 {
		panic("EVMC block context exceeds int64")
	}
	if m.Revision < 12 || m.Revision > 14 {
		panic("unsupported EVMC revision")
	}
	stack := m.Stack
	if stack == nil {
		stack = new(HostStack)
	}
	id := stack.push(h)
	defer stack.pop()
	if m.Gas > 1<<63-1 || m.Depth < 0 || m.Depth > 1024 {
		panic("unrepresentable message")
	}
	tx := C.Tx{price: w(t.Price), origin: a(t.Origin), miner: a(t.Miner), number: C.int64_t(t.Number), time: C.int64_t(t.Time), limit: C.int64_t(t.Limit), random: w(t.Random), chain: w(t.Chain), base: w(t.Base), blob: w(t.Blob), count: C.size_t(len(t.Hashes))}
	// Client creation owns code deposit. Execute initcode as a funded frame.
	msg := C.Msg{code_address: a(m.CodeAddress), sender: a(m.From), recipient: a(m.To), value: w(m.Value), gas: C.int64_t(m.Gas), depth: C.int32_t(m.Depth), flags: C.uint32_t(Bool(m.Static))}
	r := C.execute_host(C.uintptr_t(id), &tx, &msg, ptr(code), C.size_t(len(code)), ptr(m.Input), C.size_t(len(m.Input)), (*C.W)(unsafe.Pointer(unsafe.SliceData(t.Hashes))), C.int(m.Revision))
	if r.release != nil {
		defer C.release_host(&r)
	}
	if stack.fault != nil {
		panic(stack.fault)
	}
	if r.status_code < 0 || r.status_code > 17 || r.status_code == 15 || r.status_code == 16 || (r.output_size != 0 && r.output_data == nil) || r.gas_left < 0 || uint64(r.gas_left) > m.Gas || (r.status_code != 0 && r.gas_refund != 0) || (r.status_code != 0 && r.status_code != 2 && (r.gas_left != 0 || r.output_size != 0)) {
		panic(fmt.Sprintf("invalid EVMC result %d gas %d", r.status_code, r.gas_left))
	}
	return Result{Status: int(r.status_code), Left: uint64(r.gas_left), Refund: int64(r.gas_refund), Output: bytes(r.output_data, r.output_size)}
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

func (st *HostStack) guardStorage(status *C.int, failed C.int) {
	if x := recover(); x != nil && st.fault == nil {
		st.fault = x
	}
	if st.fault != nil {
		*status = failed
	}
}

//export goWBLoad
func goWBLoad(id C.uintptr_t, addr, key, original, current *C.uint8_t) (status C.int) {
	if addr == nil || key == nil || original == nil || current == nil {
		return -1
	}
	st := cgo.Handle(id).Value().(*HostStack)
	defer st.guardStorage(&status, -1)
	if st.fault != nil {
		return -1
	}
	o, c, warm, ok := st.active[len(st.active)-1].(writer).ReadSlot(*(*Address)(unsafe.Pointer(addr)), *(*Word)(unsafe.Pointer(key)))
	if !ok {
		return -1
	}
	*(*Word)(unsafe.Pointer(original)) = o
	*(*Word)(unsafe.Pointer(current)) = c
	return C.int(Bool(warm))
}

//export goWBApply
func goWBApply(id C.uintptr_t, addr, data *C.uint8_t, count C.size_t) (status C.int) {
	if addr == nil || data == nil || count == 0 || count > 64 || unsafe.Sizeof(Change{}) != 96 {
		return 0
	}
	records := unsafe.Slice((*Change)(unsafe.Pointer(data)), int(count))
	st := cgo.Handle(id).Value().(*HostStack)
	defer st.guardStorage(&status, 0)
	if st.fault != nil {
		return 0
	}
	return C.int(Bool(st.active[len(st.active)-1].(writer).Publish(*(*Address)(unsafe.Pointer(addr)), records)))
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

type Trace struct{ nested uint64 }

func (t *Trace) Record(depth int, gas uint64, pre, system bool, to Address, r Result) {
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
	atomic.AddUint64(&totals[i+1], t.nested)
	atomic.AddUint64(&totals[i], 1)
	t.nested = 0
}
