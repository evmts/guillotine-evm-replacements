package org.hyperledger.besu.evm;

import java.lang.foreign.Arena;
import java.lang.foreign.FunctionDescriptor;
import java.lang.foreign.Linker;
import java.lang.foreign.MemorySegment;
import java.lang.foreign.ValueLayout;
import java.lang.invoke.MethodHandle;
import java.lang.invoke.MethodHandles;
import java.lang.invoke.MethodType;
import java.lang.ref.Reference;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.nio.LongBuffer;
import java.util.*;
import org.apache.tuweni.bytes.AbstractBytes;
import org.apache.tuweni.bytes.Bytes;
import org.apache.tuweni.bytes.Bytes32;
import org.apache.tuweni.bytes.MutableBytes32;
import org.apache.tuweni.units.bigints.UInt256;
import org.hyperledger.besu.datatypes.*;
import org.hyperledger.besu.evm.account.*;
import org.hyperledger.besu.evm.frame.*;
import org.hyperledger.besu.evm.frame.MessageFrame.State;
import org.hyperledger.besu.evm.tracing.OperationTracer;

import static org.hyperledger.besu.evm.frame.ExceptionalHaltReason.*;

/** Synchronous direct-buffer EVMC v12 host. Every callback stays on Besu's current frame and updater. */
final class FullHost {
  static { System.load(System.getenv("BESU_JNI")); }
  static native long[] processStats();
  private static native boolean hasExecuteInto();
  private static native void bindUpcalls(long loadWbAddr, long dispatchIoAddr);
  private native long executeFast(long gas, long packedMeta);
  private native byte[] takeLargeOutput();
  private native byte[] executePacked(byte[] largeCode, int inlineCodeLen,
      byte[] largeInput, int inlineInputLen,
      ByteBuffer arena, int txLen, int rev, int depth,
      boolean readonly, long gas, long[] detailedFields);

  private static final int IO_CAP = 32768;
  private static final int WB_CAP = 8192;
  private static final int HDR0_CAP = 96;
  private static final int CODE0_CAP = 24576;
  private static final int ARENA_FIXED = IO_CAP + WB_CAP + HDR0_CAP + CODE0_CAP;
  private static final int TX_INIT_CAP = 4096;
  private static final int INLINE_EXEC_IN_CAP = 4096;
  private static final int INLINE_CODE_CAP = 24576;
  private static final int INLINE_OUT_CAP = 16384;
  private static final int CHILD_INLINE_OUT_CAP = 512;
  private static final long LOADWB_PACKED = 1L << 62;
  private static final long LOADWB_MAX_PACKED = (1L << 60) - 1L;
  private static final long FAST_LAZY_TX_BIT = 1L << 54;
  private static final boolean NATIVE_LE = ByteOrder.nativeOrder() == ByteOrder.LITTLE_ENDIAN;
  private static final byte[] EMPTY = {};
  private static final byte[] ZERO64 = new byte[64];
  private static final Bytes32[] SMALL_KEYS = new Bytes32[65];
  static {
    for (int i = 0; i <= 64; i++) {
      byte[] b = new byte[32];
      b[31] = (byte) i;
      SMALL_KEYS[i] = Bytes32.wrap(b);
    }
  }
  private static volatile boolean loadWbUpcallAttempted;
  private static volatile boolean dispatchIoUpcallAttempted;

  private static final class LoadWbUpcall {
    static final MemorySegment STUB;
    static final long ADDR;

    static {
      try {
        MethodHandle mh = MethodHandles.lookup().findStatic(
            FullHost.class, "loadWbUpcall", MethodType.methodType(long.class, long.class));
        STUB = Linker.nativeLinker().upcallStub(
            mh, FunctionDescriptor.of(ValueLayout.JAVA_LONG, ValueLayout.JAVA_LONG), Arena.global());
        ADDR = STUB.address();
      } catch (ReflectiveOperationException e) {
        throw new ExceptionInInitializerError(e);
      }
    }
  }

  private static final class DispatchIoUpcall {
    static final MemorySegment STUB;
    static final long ADDR;

    static {
      try {
        MethodHandle mh = MethodHandles.lookup().findStatic(
            FullHost.class, "dispatchIoUpcall",
            MethodType.methodType(long.class, int.class, int.class, long.class));
        STUB = Linker.nativeLinker().upcallStub(
            mh,
            FunctionDescriptor.of(ValueLayout.JAVA_LONG, ValueLayout.JAVA_INT,
                ValueLayout.JAVA_INT, ValueLayout.JAVA_LONG),
            Arena.global());
        ADDR = STUB.address();
      } catch (ReflectiveOperationException e) {
        throw new ExceptionInInitializerError(e);
      }
    }
  }

  private static void ensureLoadWbUpcall() {
    if (loadWbUpcallAttempted) return;
    synchronized (FullHost.class) {
      if (loadWbUpcallAttempted) return;
      loadWbUpcallAttempted = true;
      try {
        bindUpcalls(LoadWbUpcall.ADDR, -1L);
      } catch (Throwable ignored) {
        // Fall back transparently to JNI CallLongMethodA.
      }
    }
  }

  private static void ensureDispatchIoUpcall() {
    if (dispatchIoUpcallAttempted) return;
    synchronized (FullHost.class) {
      if (dispatchIoUpcallAttempted) return;
      dispatchIoUpcallAttempted = true;
      try {
        bindUpcalls(-1L, DispatchIoUpcall.ADDR);
      } catch (Throwable ignored) {
        // Fall back transparently to JNI CallLongMethod.
      }
    }
  }

  private static long loadWbUpcall(long smallKey) {
    FullHost h = Coverage.activeHost();
    return h != null ? h.loadWbCore(smallKey) : -1L;
  }

  private static long dispatchIoUpcall(int op, int arg1, long arg2) {
    FullHost h = Coverage.activeHost();
    if (h == null) return Long.MIN_VALUE;
    try {
      return h.dispatchIoCore(op, arg1, arg2);
    } catch (Throwable t) {
      h.pendingError = t;
      return Long.MIN_VALUE;
    }
  }

  static final class Scratch {
    final ByteBuffer arena;
    final ByteBuffer io;
    final LongBuffer iol;
    final ByteBuffer wb;
    final ByteBuffer hdr0;
    final ByteBuffer code0;
    final ByteBuffer tx;
    final byte[] word32 = new byte[32];
    final Bytes32 word32Wrap = Bytes32.wrap(word32);
    boolean arenaBound;
    boolean hdrDirty = true;
    long lazyTxBit;
    long fastMetaBase;

    Address lastRec, lastSnd, lastCtr;
    long recLo, recHi;
    int recTail;
    Wei lastVal;
    Code lastCode;

    Wei lastGasPrice, lastBlobFee;
    UInt256 lastBaseFeeUInt;
    long lastBaseFeeLong = -1L;
    long lastNumber = Long.MIN_VALUE;
    long lastTimestamp = Long.MIN_VALUE;
    long lastGasLimit = Long.MIN_VALUE;
    Address lastOrigin, lastCoinbase;
    BlockValues lastBlock;
    Bytes32 lastRandao;
    EVM lastEvm;
    int lastEvmRev;
    long lastEvmRevShift;

    Scratch(int txCapacity) {
      arena = ByteBuffer.allocateDirect(Math.addExact(ARENA_FIXED, txCapacity));
      ByteOrder order = ByteOrder.nativeOrder();
      io = arena.slice(0, IO_CAP).order(order);
      iol = io.asLongBuffer();
      wb = arena.slice(IO_CAP, WB_CAP).order(order);
      hdr0 = arena.slice(IO_CAP + WB_CAP, HDR0_CAP).order(order);
      code0 = arena.slice(IO_CAP + WB_CAP + HDR0_CAP, CODE0_CAP).order(order);
      tx = arena.slice(ARENA_FIXED, txCapacity).order(order);
    }

    void stageChanged(EVM evm, MessageFrame frame, Code codeObj, int codeLen,
        Bytes inputBytes, int inSize) {
      Address rec = frame.getRecipientAddress();
      if (rec != lastRec) {
        hdr0.put(0, bytes(rec), 0, 20);
        recLo = hdr0.getLong(0);
        recHi = hdr0.getLong(8);
        recTail = hdr0.getInt(16);
        lastRec = rec;
        hdrDirty = true;
      }
      Address snd = frame.getSenderAddress();
      if (snd != lastSnd) {
        hdr0.put(20, bytes(snd), 0, 20);
        lastSnd = snd;
        hdrDirty = true;
      }
      Address ctr = frame.getContractAddress();
      if (ctr != lastCtr) {
        hdr0.put(40, bytes(ctr), 0, 20);
        lastCtr = ctr;
        hdrDirty = true;
      }
      Wei val = frame.getApparentValue();
      if (val != lastVal) {
        putWei32(hdr0, 60, val);
        lastVal = val;
        hdrDirty = true;
      }
      if (codeLen > 0 && codeObj != lastCode) {
        code0.put(0, exact(codeObj.getBytes()), 0, codeLen);
        lastCode = codeObj;
      }
      if (inSize > 0) {
        io.put(0, exact(inputBytes), 0, inSize);
      }
      if (evm != lastEvm) {
        tx.put(128, evm.chainId32(), 0, 32);
        lastEvm = evm;
        lastEvmRev = evm.evmcRev();
        lastEvmRevShift = ((long) lastEvmRev) << 32;
        fastMetaBase = lastEvmRevShift | lazyTxBit;
      }
      if (lazyTxBit == 0L) syncTxFixed(evm, frame);
    }

    void syncTxEagerIfChanged(EVM evm, MessageFrame f) {
      if (f.getGasPrice() != lastGasPrice
          || f.getOriginatorAddress() != lastOrigin
          || f.getMiningBeneficiary() != lastCoinbase
          || f.getBlobGasPrice() != lastBlobFee) {
        syncTxFixed(evm, f);
        return;
      }
      BlockValues block = f.getBlockValues();
      if (block != lastBlock) syncBlock(block);
    }

    void syncTxFixed(EVM evm, MessageFrame f) {
      Wei gp = f.getGasPrice();
      if (gp != lastGasPrice) {
        putWei32(tx, 0, gp);
        lastGasPrice = gp;
      }
      Address orig = f.getOriginatorAddress();
      if (orig != lastOrigin) {
        tx.put(32, bytes(orig), 0, 20);
        lastOrigin = orig;
      }
      Address cb = f.getMiningBeneficiary();
      if (cb != lastCoinbase) {
        tx.put(52, bytes(cb), 0, 20);
        lastCoinbase = cb;
      }
      BlockValues block = f.getBlockValues();
      if (block != lastBlock) syncBlock(block);
      if (evm != lastEvm) {
        tx.put(128, evm.chainId32(), 0, 32);
        lastEvm = evm;
        lastEvmRev = evm.evmcRev();
        lastEvmRevShift = ((long) lastEvmRev) << 32;
        fastMetaBase = lastEvmRevShift | lazyTxBit;
      }
      Wei bgp = f.getBlobGasPrice();
      if (bgp != lastBlobFee) {
        putWei32(tx, 192, bgp);
        lastBlobFee = bgp;
      }
    }

    void syncBlock(BlockValues block) {
      long n = block.getNumber();
      if (n != lastNumber) { tx.putLong(72, n); lastNumber = n; }
      long ts = block.getTimestamp();
      if (ts != lastTimestamp) { tx.putLong(80, ts); lastTimestamp = ts; }
      long gl = block.getGasLimit();
      if (gl != lastGasLimit) { tx.putLong(88, gl); lastGasLimit = gl; }
      Bytes32 randao = block.getMixHashOrPrevRandao();
      if (randao != lastRandao) syncRandao(randao);
      Optional<Wei> optBf = block.getBaseFee();
      UInt256 bf = optBf.isPresent() ? optBf.get().toUInt256() : UInt256.ZERO;
      if (bf != lastBaseFeeUInt) syncBaseFee(bf);
      lastBlock = block;
    }

    private void syncRandao(Bytes32 randao) {
      putWord32(tx, 96, randao);
      lastRandao = ((randao instanceof Hash) || randao == Bytes32.ZERO) ? randao : null;
    }

    private void syncBaseFee(UInt256 u) {
      if (u.fitsLong()) {
        long v = u.toLong();
        if (v != lastBaseFeeLong) {
          putLongWord32(tx, 160, v);
          lastBaseFeeLong = v;
        }
      } else {
        putWord32Slow(tx, 160, u);
        lastBaseFeeLong = -1L;
      }
      lastBaseFeeUInt = u;
    }
  }

  private static Scratch ensureScratch(Coverage c, MessageFrame frame) {
    Scratch current = c.scratch;
    if (current == null) {
      current = new Scratch(TX_INIT_CAP);
      c.scratch = current;
      if (c.rootHost != null) c.rootHost.scratch = current;
    }
    if (frame.getDepth() == 0) {
      Optional<List<VersionedHash>> optHashes = frame.getVersionedHashes();
      if (optHashes.isPresent()) {
        int hashes = optHashes.get().size();
        if (hashes > 0) {
          int needed = Math.addExact(224, Math.multiplyExact(32, hashes));
          if (needed > current.tx.capacity()) {
            current = new Scratch(needed);
            c.scratch = current;
            c.rootHost = null;
            c.activeHost = null;
          }
        }
      }
    }
    return current;
  }

  private long stageRootChanged(EVM evm, MessageFrame frame, Code codeObj, int codeLen,
      Bytes inputBytes, int inSize) {
    Scratch s = this.scratch;
    s.stageChanged(evm, frame, codeObj, codeLen, inputBytes, inSize);
    this.evm = evm;
    this.evmcRev = s.lastEvmRev;
    this.recipient = s.lastRec;
    this.recLo = s.recLo;
    this.recHi = s.recHi;
    this.recTail = s.recTail;
    if (s.hdrDirty) {
      s.hdrDirty = false;
      return 1L << 53;
    }
    return 0L;
  }

  private long prepareRoot(EVM evm, MessageFrame frame, OperationTracer tracer) {
    if (frame.getState() != State.CODE_EXECUTING || frame.getPC() != 0 || frame.memoryByteSize() != 0
        || frame.getMaxStackSize() != 1024 || tracer.tracesOperations()) {
      throwUnsupportedEntry();
    }
    Scratch s = this.scratch;
    Code codeObj = frame.getCode();
    int codeLen = codeObj.getSize();
    Bytes inputBytes = frame.getInputData();
    int inSize = inputBytes == Bytes.EMPTY ? 0 : inputBytes.size();
    if (codeLen > INLINE_CODE_CAP || inSize > INLINE_EXEC_IN_CAP || !frame.getVersionedHashes().isEmpty()) {
      return -1L;
    }
    long dirtyBit = 0L;
    if (frame.getRecipientAddress() != s.lastRec
        || frame.getSenderAddress() != s.lastSnd
        || frame.getContractAddress() != s.lastCtr
        || frame.getApparentValue() != s.lastVal
        || codeObj != s.lastCode
        || inSize > 0
        || evm != s.lastEvm) {
      dirtyBit = stageRootChanged(evm, frame, codeObj, codeLen, inputBytes, inSize);
    }
    if (s.lazyTxBit == 0L) s.syncTxEagerIfChanged(evm, frame);
    this.f = frame;
    this.tracer = tracer;
    return (long) codeLen
        | ((long) inSize << 16)
        | s.fastMetaBase
        | (frame.isStatic() ? (1L << 52) : 0L)
        | dirtyBit;
  }

  static void runTimed(EVM evm, MessageFrame frame, OperationTracer tracer) {
    Coverage c = Coverage.timedCurrent();
    if (c == null || c.rootHost == null || c.active || frame.getDepth() != 0) {
      runTimedOther(evm, frame, tracer, c);
      return;
    }
    FullHost h = c.rootHost;
    long meta = h.prepareRoot(evm, frame, tracer);
    if (meta < 0L) {
      runTimedOther(evm, frame, tracer, c);
      return;
    }
    c.active = true;
    c.frames = 1L;
    c.evmcFrames = 0L;
    Totals.ThreadTotals tt = c.totals;
    try {
      long gas = frame.getRemainingGas();
      long res = h.executeFast(gas, meta);
      Reference.reachabilityFence(h.scratch.arena);
      c.evmcFrames++;
      if (res >= 0L) {
        int wbCode = (int) ((res >>> 41) & 0x7fL);
        if (wbCode != 0) h.applyWritebackFast(wbCode);
        long cs = (res >>> 48) & 3L;
        if (cs > tt.cache) tt.cache = cs;
        frame.setGasRemaining(gas - (res & 0x3ffffffL));
        frame.setOutputData(readFastOut(h.scratch, (int) ((res >>> 26) & 0x7fffL)));
        frame.setState(State.CODE_SUCCESS);
      } else {
        h.finishFastSlow(res, gas, c);
      }
      h.f = null;
      h.tracer = null;
      if (h.dirtyStorage) h.clearStorageCache();
      if (c.delegatedFrames != null || c.evmcFrames != c.frames) {
        finishTimedRootSlow(c, frame);
      } else {
        c.active = false;
        tt.record(c.frames, c.evmcFrames);
      }
    } catch (Throwable failure) {
      onTimedFailure(c, failure);
    }
  }

  private static void finishTimedRootSlow(Coverage c, MessageFrame frame) {
    if (frame.getState() == State.CODE_SUSPENDED) return;
    c.active = false;
    if (c.delegatedFrames != null) c.delegatedFrames.clear();
    if (c.evmcFrames != c.frames) Coverage.throwIncomplete();
    c.totals.record(c.frames, c.evmcFrames, c.cacheState);
  }

  private static void runTimedOther(EVM evm, MessageFrame frame, OperationTracer tracer, Coverage c) {
    if (frame.getDepth() != 0) {
      runChildTimedEntry(evm, frame, tracer);
      return;
    }
    if (c == null) {
      c = new Coverage();
      Coverage.current.set(c);
    }
    if (c.totals == null) c.totals = Totals.registerThread();
    if (c.scratch == null) c.scratch = new Scratch(TX_INIT_CAP);
    if (!c.active) {
      c.active = true;
      c.frames = 0L;
      c.evmcFrames = 0L;
      c.cacheState = 0L;
      if (c.delegatedFrames != null) c.delegatedFrames.clear();
    }
    if (frame.getPC() == 0) c.frames++;
    try {
      if (frame.getState() != State.CODE_EXECUTING || frame.getPC() != 0 || frame.memoryByteSize() != 0 ||
          frame.getMaxStackSize() != 1024 || tracer.tracesOperations()) {
        throwUnsupportedEntry();
      }
      Scratch s = ensureScratch(c, frame);
      FullHost h = c.rootHost != null ? c.rootHost : new FullHost(c);
      s.lastRec = null;
      s.hdrDirty = true;
      h.evm = evm;
      h.f = frame;
      h.tracer = tracer;
      h.counts = c;
      h.evmcRev = evm.evmcRev();
      h.recipient = frame.getRecipientAddress();
      h.scratch = s;
      ByteBuffer io = s.io;
      io.put(0, bytes(h.recipient), 0, 20);
      h.recLo = io.getLong(0);
      h.recHi = io.getLong(8);
      h.recTail = io.getInt(16);
      io.put(20, bytes(frame.getSenderAddress()), 0, 20);
      io.put(40, bytes(frame.getContractAddress()), 0, 20);
      putWei32(io, 60, frame.getApparentValue());
      int txLen = h.writeTx(s);
      Bytes inputBytes = frame.getInputData();
      Code codeObj = frame.getCode();
      h.runSlow(inputBytes, inputBytes.size(), codeObj.getBytes(), codeObj.getSize(), 0, txLen);
      h.clearFrame();
      if (s.arenaBound) {
        c.rootHost = h;
        c.activeHost = h;
        Coverage.lastTimed = c;
      }
      if (frame.getState() != State.CODE_SUSPENDED) {
        c.active = false;
        if (c.delegatedFrames != null) c.delegatedFrames.clear();
        if (c.evmcFrames != c.frames) Coverage.throwIncomplete();
        c.totals.record(c.frames, c.evmcFrames, c.cacheState);
      }
    } catch (Throwable failure) {
      onTimedFailure(c, failure);
    }
  }

  private static void onTimedFailure(Coverage c, Throwable failure) {
    if (c != null) {
      if (c.scratch != null) {
        c.scratch.lastRec = null;
        c.scratch.hdrDirty = true;
      }
      if (c.rootHost != null) c.rootHost.clearFrame();
    }
    Coverage.clearCurrent();
    Coverage.write("{\"engine\":\"failed\"}");
    if (failure instanceof RuntimeException re) throw re;
    if (failure instanceof Error err) throw err;
    throw new IllegalStateException(failure);
  }

  private static void runChildTimedEntry(EVM evm, MessageFrame frame, OperationTracer tracer) {
    Coverage c = Coverage.current.get();
    if (c == null || !c.active) throw new IllegalStateException("Root missing");
    if (frame.getPC() == 0) c.frames++;
    try {
      new FullHost(evm, frame, tracer, c, evm.evmcRev()).run();
    } catch (Throwable failure) {
      Coverage.clearCurrent();
      Coverage.write("{\"engine\":\"failed\"}");
      throw failure;
    }
  }

  private EVM evm;
  private MessageFrame f;
  private OperationTracer tracer;
  private Coverage counts;
  private int evmcRev;
  private Scratch scratch;
  private Address recipient;
  private long recLo;
  private long recHi;
  private int recTail;
  private Account readAccount;
  private MutableAccount writeAccount;
  private boolean dirtyStorage;
  private UInt256 lastKey;
  private Throwable pendingError;

  private FullHost(Coverage counts) {
    this.counts = counts;
    this.scratch = counts.scratch;
  }

  FullHost(EVM evm, MessageFrame f, OperationTracer tracer, Coverage counts, int evmcRev) {
    this.evm = evm;
    this.f = f;
    this.tracer = tracer;
    this.counts = counts;
    this.evmcRev = evmcRev;
    this.scratch = ensureScratch(counts, f);
    this.recipient = f.getRecipientAddress();
    ByteBuffer rb = scratch.io;
    rb.put(0, bytes(recipient), 0, 20);
    this.recLo = rb.getLong(0);
    this.recHi = rb.getLong(8);
    this.recTail = rb.getInt(16);
  }

  private static byte[] exact(Bytes b) {
    if (b.isEmpty()) return EMPTY;
    byte[] bytes = b.toArrayUnsafe();
    return bytes.length == b.size() ? bytes : b.toArray();
  }
  private static byte[] bytes(Address a) {
    byte[] raw = a.getBytes().toArrayUnsafe();
    return raw.length == 20 ? raw : a.getBytes().toArray();
  }

  private static void putZero32(ByteBuffer buf, int off) {
    buf.putLong(off, 0L);
    buf.putLong(off + 8, 0L);
    buf.putLong(off + 16, 0L);
    buf.putLong(off + 24, 0L);
  }

  private static void putLongWord32(ByteBuffer buf, int off, long v) {
    buf.putLong(off, 0L);
    buf.putLong(off + 8, 0L);
    buf.putLong(off + 16, 0L);
    buf.putLong(off + 24, NATIVE_LE ? Long.reverseBytes(v) : v);
  }

  private static void putWei32(ByteBuffer buf, int off, Wei w) {
    if (w == Wei.ZERO) {
      putZero32(buf, off);
      return;
    }
    putWord32(buf, off, w.toUInt256());
  }

  private static void putWord32(ByteBuffer buf, int off, Bytes v) {
    byte[] raw = exact(v);
    int len = raw.length;
    if (len > 32) throw new IllegalStateException("Word exceeds 32 bytes: " + len);
    int pad = 32 - len;
    if (pad > 0) buf.put(off, ZERO64, 0, pad);
    if (len > 0) buf.put(off + pad, raw, 0, len);
  }

  private static void putWord32(ByteBuffer buf, int off, UInt256 v) {
    if (v.isZero()) {
      putZero32(buf, off);
    } else if (v.fitsLong()) {
      putLongWord32(buf, off, v.toLong());
    } else {
      putWord32Slow(buf, off, v);
    }
  }

  private static void putWord32Slow(ByteBuffer buf, int off, UInt256 v) {
    long w0 = v.getLong(0);
    long w1 = v.getLong(8);
    long w2 = v.getLong(16);
    long w3 = v.getLong(24);
    if (NATIVE_LE) {
      w0 = Long.reverseBytes(w0);
      w1 = Long.reverseBytes(w1);
      w2 = Long.reverseBytes(w2);
      w3 = Long.reverseBytes(w3);
    }
    buf.putLong(off, w0);
    buf.putLong(off + 8, w1);
    buf.putLong(off + 16, w2);
    buf.putLong(off + 24, w3);
  }

  private boolean equalsRecipient(ByteBuffer buf, int off) {
    return buf.getLong(off) == recLo
        && buf.getLong(off + 8) == recHi
        && buf.getInt(off + 16) == recTail;
  }

  private boolean equalsWord32Slow(ByteBuffer buf, int off, UInt256 actual) {
    long w0 = buf.getLong(off);
    long w1 = buf.getLong(off + 8);
    long w2 = buf.getLong(off + 16);
    long w3 = buf.getLong(off + 24);
    if (NATIVE_LE) {
      w0 = Long.reverseBytes(w0);
      w1 = Long.reverseBytes(w1);
      w2 = Long.reverseBytes(w2);
      w3 = Long.reverseBytes(w3);
    }
    return w0 == actual.getLong(0)
        && w1 == actual.getLong(8)
        && w2 == actual.getLong(16)
        && w3 == actual.getLong(24);
  }

  private static Address readAddress(ByteBuffer buf, int off) {
    byte[] a = new byte[20];
    buf.get(off, a, 0, 20);
    return Address.wrap(Bytes.wrap(a));
  }

  private static Bytes32 readBytes32(ByteBuffer buf, int off) {
    byte[] w = new byte[32];
    buf.get(off, w, 0, 32);
    return Bytes32.wrap(w);
  }

  private boolean equalsWord32(ByteBuffer buf, int off, UInt256 actual) {
    if (actual == UInt256.ZERO || actual.isZero()) {
      return (buf.getLong(off) | buf.getLong(off + 8) | buf.getLong(off + 16) | buf.getLong(off + 24)) == 0L;
    }
    if (actual.fitsLong()) {
      long lo = NATIVE_LE ? Long.reverseBytes(buf.getLong(off + 24)) : buf.getLong(off + 24);
      return (buf.getLong(off) | buf.getLong(off + 8) | buf.getLong(off + 16)) == 0L && lo == actual.toLong();
    }
    return equalsWord32Slow(buf, off, actual);
  }

  private UInt256 readUInt256(ByteBuffer buf, int off) {
    long w0 = buf.getLong(off), w1 = buf.getLong(off + 8), w2 = buf.getLong(off + 16), w3 = buf.getLong(off + 24);
    if ((w0 | w1 | w2) == 0L) {
      long lo = NATIVE_LE ? Long.reverseBytes(w3) : w3;
      if (lo >= 0L) return UInt256.valueOf(lo);
    }
    return readUInt256Slow(buf, off);
  }

  private UInt256 readUInt256Slow(ByteBuffer buf, int off) {
    byte[] tmp = scratch.word32;
    buf.get(off, tmp, 0, 32);
    return UInt256.fromBytes(scratch.word32Wrap);
  }

  private Bytes32 loadWbKeySlow(long smallKey) {
    if (smallKey > 64L) {
      byte[] w = new byte[32];
      long v = smallKey;
      for (int i = 31; i >= 24; i--) {
        w[i] = (byte) v;
        v >>>= 8;
      }
      this.lastKey = UInt256.valueOf(smallKey);
      return Bytes32.wrap(w);
    }
    Bytes32 key32 = readBytes32(scratch.io, 0);
    this.lastKey = UInt256.fromBytes(key32);
    return key32;
  }

  private long loadWbWriteFull(UInt256 orig, UInt256 cur, boolean warm) {
    ByteBuffer io = scratch.io;
    putWord32(io, 0, orig);
    putWord32(io, 32, cur);
    return warm ? 2L : 1L;
  }

  private Account resolveWbAccount() {
    if (!f.isStatic()) {
      MutableAccount ma = f.getWorldUpdater().getAccount(recipient);
      writeAccount = ma;
      return ma;
    }
    Account ac = f.getWorldUpdater().get(recipient);
    readAccount = ac;
    return ac;
  }

  private long loadWb(long smallKey) {
    if (!loadWbUpcallAttempted) ensureLoadWbUpcall();
    return loadWbCore(smallKey);
  }

  private long loadWbCore(long smallKey) {
    try {
      if (!Totals.timed) counts.callbacks[16]++;
      dirtyStorage = true;
      Bytes32 key32;
      UInt256 k;
      if (smallKey >= 0L && smallKey <= 64L) {
        int idx = (int) smallKey;
        key32 = SMALL_KEYS[idx];
        k = UInt256.valueOf(idx);
        this.lastKey = k;
      } else {
        key32 = loadWbKeySlow(smallKey);
        k = this.lastKey;
      }
      boolean warm = f.warmUpStorage(recipient, key32);
      Account ac = writeAccount != null ? writeAccount : readAccount;
      if (ac == null) ac = resolveWbAccount();
      if (ac == null) return LOADWB_PACKED | (warm ? 1L : 0L);
      UInt256 orig = ac.getOriginalStorageValue(k);
      UInt256 cur = ac.getStorageValue(k);
      boolean origZero = orig == UInt256.ZERO || orig.isZero();
      if (cur == UInt256.ZERO) {
        if (origZero) return LOADWB_PACKED | (warm ? 1L : 0L);
      } else if ((origZero || orig == cur) && cur.fitsLong()) {
        long v = cur.toLong();
        if (v <= LOADWB_MAX_PACKED) {
          return LOADWB_PACKED | (v << 2) | (origZero ? 0L : 2L) | (warm ? 1L : 0L);
        }
      }
      return loadWbWriteFull(orig, cur, warm);
    } catch (Throwable t) {
      pendingError = t;
      return -1L;
    }
  }

  private void applyWritebackFast(int wbCode) {
    if (wbCode == 127) {
      if (f.isStatic() || lastKey == null) throw new IllegalStateException("Invalid write-back context");
      MutableAccount ac = writeAccount;
      if (ac == null) {
        ac = f.getWorldUpdater().getAccount(recipient);
        writeAccount = ac;
        dirtyStorage = true;
      }
      ac.setStorageValue(lastKey, UInt256.valueOf(scratch.iol.get(0)));
      return;
    }
    applyWriteback(wbCode);
  }

  private void applyWriteback(int count) {
    if (!Totals.timed) counts.callbacks[17]++;
    ByteBuffer wb = scratch.wb;
    if (f.isStatic() || !equalsRecipient(wb, 0) || count < 1 || count > 64)
      throw new IllegalStateException("Invalid write-back context");
    MutableAccount ac = writeAccount;
    if (ac == null) {
      ac = f.getWorldUpdater().getAccount(recipient);
      writeAccount = ac;
      dirtyStorage = true;
    }
    int off = 20;
    for (int i = 0; i < count; i++) {
      UInt256 k = readUInt256(wb, off);
      if (!equalsWord32(wb, off + 32, ac.getStorageValue(k)))
        throw new IllegalStateException("Stale write-back");
      ac.setStorageValue(k, readUInt256(wb, off + 64));
      off += 96;
    }
  }

  private int writeTx(Scratch s) {
    s.syncTxFixed(evm, f);
    Optional<List<VersionedHash>> optHashes = f.getVersionedHashes();
    if (optHashes.isEmpty()) return 224;
    List<VersionedHash> hashes = optHashes.get();
    if (hashes.isEmpty()) return 224;
    ByteBuffer out = s.tx;
    int off = 224;
    for (var hash : hashes) {
      putWord32(out, off, hash.getBytes());
      off += 32;
    }
    return off;
  }

  private void clearFrame() {
    this.f = null;
    this.tracer = null;
    if (this.dirtyStorage || this.pendingError != null) {
      clearStorageCache();
    }
  }

  private void clearStorageCache() {
    this.readAccount = null;
    this.writeAccount = null;
    this.dirtyStorage = false;
    this.lastKey = null;
    this.pendingError = null;
  }

  private void rethrowPendingError() {
    Throwable t = pendingError;
    pendingError = null;
    if (t instanceof RuntimeException re) throw re;
    if (t instanceof Error err) throw err;
    throw new IllegalStateException(t != null ? t : new IllegalStateException("Host callback failure"));
  }

  private static final class Word32 extends AbstractBytes implements Bytes32 {
    private final long w0;
    private final long w1;
    private final long w2;
    private final long w3;

    Word32(long w0, long w1, long w2, long w3) {
      this.w0 = w0;
      this.w1 = w1;
      this.w2 = w2;
      this.w3 = w3;
    }

    @Override
    public int size() {
      return 32;
    }

    @Override
    public boolean isZero() {
      return (w0 | w1 | w2 | w3) == 0L;
    }

    @Override
    public byte get(int i) {
      if ((i & ~31) != 0) throw new IndexOutOfBoundsException(i);
      long w = switch (i >>> 3) {
        case 0 -> w0;
        case 1 -> w1;
        case 2 -> w2;
        default -> w3;
      };
      return (byte) (w >>> ((i & 7) << 3));
    }

    @Override
    public byte[] toArray() {
      byte[] out = new byte[32];
      for (int i = 0; i < 8; i++) {
        int sh = i << 3;
        out[i] = (byte) (w0 >>> sh);
        out[8 + i] = (byte) (w1 >>> sh);
        out[16 + i] = (byte) (w2 >>> sh);
        out[24 + i] = (byte) (w3 >>> sh);
      }
      return out;
    }

    @Override
    public byte[] toArrayUnsafe() {
      return toArray();
    }

    @Override
    public Bytes slice(int i, int length) {
      if (i == 0 && length == 32) return this;
      return Bytes.wrap(toArray()).slice(i, length);
    }

    @Override
    public Bytes32 copy() {
      return this;
    }

    @Override
    public MutableBytes32 mutableCopy() {
      return MutableBytes32.wrap(toArray());
    }
  }

  private static Bytes readFastOutOther(Scratch s, int outLen) {
    return outLen == 0 ? Bytes.EMPTY : readInlineOut(s.io, 16, outLen);
  }

  private static Bytes readFastOut(Scratch s, int outLen) {
    if (outLen == 32 && NATIVE_LE) {
      LongBuffer iol = s.iol;
      return new Word32(iol.get(2), iol.get(3), iol.get(4), iol.get(5));
    }
    return readFastOutOther(s, outLen);
  }

  private static Bytes readInlineOut(ByteBuffer io, int off, int outLen) {
    if (outLen == 0) return Bytes.EMPTY;
    byte[] inlineOut = new byte[outLen];
    io.get(off, inlineOut, 0, outLen);
    return Bytes.wrap(inlineOut);
  }

  private void finishFastSlow(long res, long gas, Coverage rootCounts) {
    if ((res & (1L << 21)) != 0L || pendingError != null) rethrowPendingError();
    int status = (byte) res;
    int wbPending = (int) ((res >>> 8) & 0xffL);
    int outLen = (int) ((res >>> 24) & 0x7fffffffL);
    long left = scratch.io.getLong(0);
    long refund = (res & (1L << 16)) != 0 ? scratch.io.getLong(8) : 0L;
    long cacheState = (res & (1L << 18)) != 0 ? -1L : ((res >>> 19) & 3L);
    byte[] largeOutput = (res & (1L << 17)) != 0 ? takeLargeOutput() : null;
    if (wbPending > 0) applyWriteback(wbPending);
    if (rootCounts != null) {
      if (cacheState < 0) throwCacheDisabled();
      rootCounts.cacheState = cacheState;
      if (rootCounts.totals != null && cacheState > rootCounts.totals.cache) {
        rootCounts.totals.cache = cacheState;
      }
    }
    if (status == 0 && left >= 0 && left <= gas && outLen >= 0) {
      Bytes data = outLen == 0 ? Bytes.EMPTY
          : (largeOutput != null ? Bytes.wrap(largeOutput) : readInlineOut(scratch.io, 16, outLen));
      f.setGasRemaining(left);
      f.setOutputData(data);
      if (refund != 0) f.incrementGasRefund(refund);
      f.setState(State.CODE_SUCCESS);
      return;
    }
    finishNonSuccess(status, left, refund, gas, outLen, largeOutput, 16);
  }

  void run() {
    if (f.getState() != State.CODE_EXECUTING || f.getPC() != 0 || f.memoryByteSize() != 0 ||
        f.getMaxStackSize() != 1024 || tracer.tracesOperations()) {
      throwUnsupportedEntry();
    }
    ByteBuffer io = scratch.io;
    io.put(20, bytes(f.getSenderAddress()), 0, 20);
    io.put(40, bytes(f.getContractAddress()), 0, 20);
    putWei32(io, 60, f.getApparentValue());

    Bytes inputBytes = f.getInputData();
    int inSize = inputBytes.size();
    Bytes codeBytes = f.getCode().getBytes();
    int codeLen = codeBytes.size();
    int depth = f.getDepth();

    if (Totals.timed && depth > 0 && inSize <= INLINE_EXEC_IN_CAP && codeLen <= INLINE_CODE_CAP) {
      if (inSize > 0) io.put(92, exact(inputBytes), 0, inSize);
      if (codeLen > 0) io.put(92 + inSize, exact(codeBytes), 0, codeLen);
      long gas = f.getRemainingGas();
      long meta = (codeLen & 0xffffL)
          | ((inSize & 0xffffL) << 16)
          | ((evmcRev & 0xffL) << 32)
          | ((depth & 0xfffL) << 40)
          | (f.isStatic() ? (1L << 52) : 0L);
      FullHost prevHost = counts.activeHost;
      counts.activeHost = this;
      long res;
      try {
        res = executeFast(gas, meta);
      } finally {
        counts.activeHost = prevHost;
      }
      Reference.reachabilityFence(scratch.arena);
      counts.evmcFrames++;
      if (res >= 0L) {
        int wbCode = (int) ((res >>> 41) & 0x7fL);
        if (wbCode != 0) applyWritebackFast(wbCode);
        f.setGasRemaining(gas - (res & 0x3ffffffL));
        f.setOutputData(readFastOut(scratch, (int) ((res >>> 26) & 0x7fffL)));
        f.setState(State.CODE_SUCCESS);
        return;
      }
      finishFastSlow(res, gas, null);
      return;
    }
    int txLen = depth == 0 ? writeTx(scratch) : -1;
    runSlow(inputBytes, inSize, codeBytes, codeLen, depth, txLen);
  }

  private static void throwUnsupportedEntry() {
    throw new IllegalStateException("Unsupported frame entry or operation tracer");
  }

  private static void throwCacheDisabled() {
    throw new IllegalStateException("Keccak cache disabled");
  }

  private void runSlow(Bytes inputBytes, int inSize, Bytes codeBytes, int codeLen, int depth, int txLen) {
    ByteBuffer io = scratch.io;
    byte[] largeInput = null;
    int inlineInputLen;
    int inlineInOff;
    if (inSize == 0) {
      inlineInputLen = 0;
      inlineInOff = 0;
    } else if (inSize <= INLINE_EXEC_IN_CAP) {
      io.put(92, exact(inputBytes), 0, inSize);
      inlineInputLen = inSize;
      inlineInOff = inSize;
    } else {
      largeInput = exact(inputBytes);
      inlineInputLen = -1;
      inlineInOff = 0;
    }

    byte[] largeCode = null;
    int inlineCodeLen;
    if (codeLen == 0) {
      inlineCodeLen = 0;
    } else if (codeLen <= INLINE_CODE_CAP) {
      io.put(92 + inlineInOff, exact(codeBytes), 0, codeLen);
      inlineCodeLen = codeLen;
    } else {
      largeCode = exact(codeBytes);
      inlineCodeLen = -1;
    }

    long gas = f.getRemainingGas();
    long[] detailedFields = (!Totals.timed && depth == 0) ? new long[21] : null;
    ByteBuffer arenaArg = (depth == 0 && !scratch.arenaBound) ? scratch.arena : null;
    FullHost prevHost = counts.activeHost;
    counts.activeHost = this;
    byte[] largeOutput;
    try {
      largeOutput = executePacked(
          largeCode, inlineCodeLen,
          largeInput, inlineInputLen,
          arenaArg, txLen, evmcRev, depth, f.isStatic(), gas, detailedFields);
    } finally {
      counts.activeHost = prevHost;
    }
    Reference.reachabilityFence(scratch.arena);
    if (pendingError != null) rethrowPendingError();
    if (depth == 0 && !scratch.arenaBound) {
      scratch.arenaBound = true;
      scratch.lazyTxBit = hasExecuteInto() ? FAST_LAZY_TX_BIT : 0L;
      scratch.fastMetaBase = scratch.lastEvmRevShift | scratch.lazyTxBit;
    }
    counts.evmcFrames++;
    int status = (int) io.getLong(0);
    long left = io.getLong(8);
    long refund = io.getLong(16);
    long stackPtr = io.getLong(24);
    long cacheState = io.getLong(32);
    int outLen = (int) io.getLong(40);
    int wbPending = (int) io.getLong(48);
    if (detailedFields != null) {
      counts.tiers = Arrays.copyOfRange(detailedFields, 5, 11);
      counts.writeback = Arrays.copyOfRange(detailedFields, 11, 21);
    }
    if (!Totals.timed) {
      counts.minStack = Math.min(counts.minStack, stackPtr);
      counts.maxStack = Math.max(counts.maxStack, stackPtr);
      counts.maxDepth = Math.max(counts.maxDepth, depth);
    }
    if (wbPending > 0) applyWriteback(wbPending);
    if (cacheState < 0) throwCacheDisabled();
    if (depth == 0) counts.cacheState = cacheState;
    if (status == 0 && left >= 0 && left <= gas && outLen >= 0) {
      Bytes data;
      if (outLen == 0) {
        data = Bytes.EMPTY;
      } else if (largeOutput != null) {
        data = Bytes.wrap(largeOutput);
      } else {
        byte[] inlineOut = new byte[outLen];
        io.get(56, inlineOut, 0, outLen);
        data = Bytes.wrap(inlineOut);
      }
      f.setGasRemaining(left);
      f.setOutputData(data);
      if (refund != 0) f.incrementGasRefund(refund);
      f.setState(State.CODE_SUCCESS);
      return;
    }
    finishNonSuccess(status, left, refund, gas, outLen, largeOutput, 56);
  }

  private void finishNonSuccess(int status, long left, long refund, long gas, int outLen,
      byte[] largeOutput, int inlineOutOff) {
    if (left < 0 || left > gas || (status != 0 && refund != 0) || outLen < 0)
      throw new IllegalStateException("Invalid EVMC settlement status=" + status + " left=" + left + " refund=" + refund);
    if (status == 2) {
      Bytes data;
      if (outLen == 0) {
        data = Bytes.EMPTY;
      } else if (largeOutput != null) {
        data = Bytes.wrap(largeOutput);
      } else {
        byte[] inlineOut = new byte[outLen];
        scratch.io.get(inlineOutOff, inlineOut, 0, outLen);
        data = Bytes.wrap(inlineOut);
      }
      f.setGasRemaining(left);
      f.setOutputData(data);
      f.setRevertReason(data);
      f.setState(State.REVERT);
      return;
    }
    ExceptionalHaltReason reason = switch (status) {
      case 3 -> INSUFFICIENT_GAS;
      case 4, 5 -> INVALID_OPERATION;
      case 6 -> TOO_MANY_STACK_ITEMS;
      case 7 -> INSUFFICIENT_STACK_ITEMS;
      case 8 -> INVALID_JUMP_DESTINATION;
      case 9 -> INVALID_RETURN_DATA_BUFFER_ACCESS;
      case 11 -> ILLEGAL_STATE_CHANGE;
      default -> throw new IllegalStateException("Unmapped EVMC status " + status);
    };
    f.setExceptionalHaltReason(Optional.of(reason));
    f.setState(State.EXCEPTIONAL_HALT);
  }

  // EIP-2200/3529 EVMC storage status, based on transaction-original and current values.
  private int store(Address a, UInt256 key, UInt256 value) {
    var account = f.getWorldUpdater().getAccount(a);
    var current = account.getStorageValue(key);
    if (current.equals(value)) return 0;
    var original = account.getOriginalStorageValue(key);
    account.setStorageValue(key, value);
    if (original.equals(current)) return original.isZero() ? 1 : value.isZero() ? 2 : 3;
    if (original.isZero()) return value.isZero() ? 7 : 0;
    if (current.isZero()) return value.equals(original) ? 6 : 4;
    return value.isZero() ? 5 : value.equals(original) ? 8 : 0;
  }

  private boolean destroy(Address a, Address beneficiary) {
    clearStorageCache();
    var updater = f.getWorldUpdater();
    var from = updater.getAccount(a);
    var to = updater.getOrCreate(beneficiary);
    Wei amount = from.getBalance();
    from.decrementBalance(amount);
    to.incrementBalance(amount);
    boolean first = !f.getSelfDestructs().contains(a);
    if (f.wasCreatedInTransaction(a)) {
      f.addSelfDestruct(a);
      from.setBalance(Wei.ZERO);
    }
    f.addRefund(beneficiary, amount);
    return first;
  }

  private long dispatchIO(int op, int arg1, long arg2) {
    if (!dispatchIoUpcallAttempted) ensureDispatchIoUpcall();
    return dispatchIoCore(op, arg1, arg2);
  }

  private long dispatchIoCore(int op, int arg1, long arg2) {
    if (Coverage.writebackEnabled && (op == 1 || op == 2 || op == 13))
      throw new IllegalStateException("Direct storage callback in write-back mode");
    if (op == 17) {
      applyWriteback(arg1);
      return 1L;
    }
    if (op == 18) {
      scratch.syncTxFixed(evm, f);
      return 224L;
    }
    if (!Totals.timed) counts.callbacks[op]++;
    ByteBuffer io = scratch.io;
    var world = f.getWorldUpdater();
    return switch (op) {
      case 0 -> {
        var ac = world.get(readAddress(io, 0));
        yield (ac != null && !ac.isEmpty()) ? 1L : 0L;
      }
      case 1 -> {
        var ac = world.get(readAddress(io, 0));
        if (ac == null) putZero32(io, 0);
        else putWord32(io, 0, ac.getStorageValue(UInt256.fromBytes(readBytes32(io, 20))));
        yield 0L;
      }
      case 2 -> store(readAddress(io, 0), UInt256.fromBytes(readBytes32(io, 20)),
          UInt256.fromBytes(readBytes32(io, 52)));
      case 3 -> {
        var ac = world.get(readAddress(io, 0));
        if (ac == null) putZero32(io, 0);
        else putWei32(io, 0, ac.getBalance());
        yield 0L;
      }
      case 4 -> {
        var ac = world.get(readAddress(io, 0));
        yield ac == null ? 0L : ac.getCode().size();
      }
      case 5 -> {
        var ac = world.get(readAddress(io, 0));
        if (ac == null || ac.isEmpty()) putZero32(io, 0);
        else putWord32(io, 0, ac.getCodeHash().getBytes());
        yield 0L;
      }
      case 6 -> {
        var ac = world.get(readAddress(io, 0));
        var code = ac == null ? Bytes.EMPTY : ac.getCode();
        int offset = (int) arg2;
        if (offset < 0 || offset >= code.size() || arg1 <= 0) yield 0L;
        int n = Math.min(arg1, code.size() - offset);
        byte[] full = exact(code);
        io.put(0, full, offset, n);
        yield n;
      }
      case 7 -> destroy(readAddress(io, 0), readAddress(io, 20)) ? 1L : 0L;
      case 10 -> {
        long current = f.getBlockValues().getNumber();
        var lookup = f.getBlockHashLookup();
        var hash = arg2 < 0 || arg2 >= current || arg2 < current - lookup.getLookback()
            ? null : lookup.apply(f, arg2);
        if (hash == null) putZero32(io, 0);
        else putWord32(io, 0, hash.getBytes());
        yield 0L;
      }
      case 11 -> {
        int wbCount = arg1 >>> 8;
        int topicsCount = arg1 & 0xff;
        if (wbCount > 0) applyWriteback(wbCount);
        Address a = readAddress(io, 0);
        List<LogTopic> topics = topicsCount == 0 ? List.of() : new ArrayList<>(topicsCount);
        int off = 20;
        for (int i = 0; i < topicsCount; i++) {
          topics.add(LogTopic.create(readBytes32(io, off)));
          off += 32;
        }
        int dataLen = (int) arg2;
        Bytes logData = Bytes.EMPTY;
        if (dataLen > 0) {
          byte[] raw = new byte[dataLen];
          io.get(off, raw, 0, dataLen);
          logData = Bytes.wrap(raw);
        }
        f.addLog(new Log(a, logData, topics));
        yield 0L;
      }
      case 12 -> {
        Address a = readAddress(io, 0);
        boolean warm = f.warmUpAddress(a) || evm.getGasCalculator().isPrecompile(a);
        // RAM-only code-size and EIP-7702 23-byte delegation hint: never triggers DB reads.
        int hintState = 0;
        int hintLen = 0;
        var ac = world.get(a);
        if (ac == null || !ac.hasCode()) {
          hintState = 1;
          hintLen = 0;
        } else {
          Code cached = evm.peekCachedCode(ac.getCodeHash());
          if (cached != null) {
            Bytes cb = cached.getBytes();
            hintLen = cb.size();
            if (hintLen == 23) {
              io.put(8, exact(cb), 0, 23);
              hintState = 2;
            } else {
              hintState = 1;
            }
          }
        }
        yield (warm ? 1L : 0L) | ((long) hintState << 1) | ((long) hintLen << 32);
      }
      case 13 -> f.warmUpStorage(readAddress(io, 0), readBytes32(io, 20)) ? 1L : 0L;
      case 14 -> {
        putWord32(io, 0, f.getTransientStorageValue(readAddress(io, 0), readBytes32(io, 20)));
        yield 0L;
      }
      case 15 -> {
        f.setTransientStorageValue(readAddress(io, 0), readBytes32(io, 20), readBytes32(io, 52));
        yield 0L;
      }
      case 16 -> {
        this.lastKey = null;
        if (!equalsRecipient(io, 0))
          throw new IllegalStateException("Incorrect storage context");
        Bytes32 key32 = readBytes32(io, 20);
        UInt256 k = UInt256.fromBytes(key32);
        boolean warm = f.warmUpStorage(recipient, key32);
        var ac = world.get(recipient);
        if (ac == null) {
          io.put(0, ZERO64, 0, 64);
        } else {
          putWord32(io, 0, ac.getOriginalStorageValue(k));
          putWord32(io, 32, ac.getStorageValue(k));
        }
        yield warm ? 1L : 0L;
      }
      default -> throw new IllegalArgumentException("EVMC callback " + op);
    };
  }

  private void emitLogLarge(byte[] data, int topicsCount, int wbCount) {
    if (wbCount > 0) applyWriteback(wbCount);
    if (!Totals.timed) counts.callbacks[11]++;
    ByteBuffer io = scratch.io;
    Address a = readAddress(io, 0);
    List<LogTopic> topics = topicsCount == 0 ? List.of() : new ArrayList<>(topicsCount);
    int off = 20;
    for (int i = 0; i < topicsCount; i++) {
      topics.add(LogTopic.create(readBytes32(io, off)));
      off += 32;
    }
    f.addLog(new Log(a, data == null ? Bytes.EMPTY : Bytes.wrap(data), topics));
  }

  private byte[] childCall(byte[] largeInput, int inlineInputLen, long gas, int wbCount) {
    if (wbCount > 0) applyWriteback(wbCount);
    clearStorageCache();
    if (!Totals.timed) counts.callbacks[8]++;
    ByteBuffer io = scratch.io;
    // Read all metadata & input out of shared io buffer before reentering child!
    Address childRecipient = readAddress(io, 0);
    int kind = io.getInt(20);
    int flags = io.getInt(24);
    if (kind < 0 || kind > 4 || (flags & ~3) != 0)
      throw new IllegalStateException("Unsupported child");
    Address sender = readAddress(io, 28);
    Address contract = readAddress(io, 48);
    Wei value = Wei.wrap(readBytes32(io, 68));
    Bytes salt = readBytes32(io, 100);
    byte[] input;
    if (inlineInputLen >= 0) {
      if (inlineInputLen == 0) {
        input = EMPTY;
      } else {
        input = new byte[inlineInputLen];
        io.get(132, input, 0, inlineInputLen);
      }
    } else {
      input = largeInput == null ? EMPTY : largeInput;
    }

    boolean create = kind >= 3;
    Code code;
    var world = f.getWorldUpdater();
    if (create) {
      var account = world.getAccount(recipient);
      long nonce = account.getNonce();
      if (nonce == -1) {
        io.putInt(0, 2);
        io.putLong(4, gas);
        io.put(12, ZERO64, 0, 20);
        io.putInt(32, 0);
        return null;
      }
      account.incrementNonce();
      sender = recipient;
      code = new Code(Bytes.wrap(input));
      childRecipient = contract = kind == 3
          ? Address.contractAddress(sender, nonce)
          : Address.extract(org.hyperledger.besu.crypto.Hash.keccak256(Bytes.concatenate(
              Bytes.of(255), sender.getBytes(), salt, code.getCodeHash().getBytes())));
      input = EMPTY;
    } else {
      var ac = world.get(contract);
      // EVMC_DELEGATED carries the already resolved one-hop code address.
      // The storage recipient remains untouched. Never resolve a second hop.
      if ((flags & 2) != 0) counts.delegated++;
      if (ac == null || !ac.hasCode() || ((flags & 2) != 0 && evm.getGasCalculator().isPrecompile(contract)))
        code = Code.EMPTY_CODE;
      else
        code = evm.getOrCreateCachedJumpDest(ac.getCodeHash(), ac.getCode());
    }
    if (kind == 1) sender = f.getSenderAddress();
    MessageFrame child = MessageFrame.builder().parentMessageFrame(f)
        .type(create ? MessageFrame.Type.CONTRACT_CREATION : MessageFrame.Type.MESSAGE_CALL)
        .initialGas(gas).address(childRecipient).contract(contract).sender(sender)
        .inputData(Bytes.wrap(input)).value(kind == 1 ? Wei.ZERO : value)
        .apparentValue(kind == 1 ? f.getApparentValue() : value).code(code).isStatic((flags & 1) != 0)
        .completer(done -> {}).build();
    if (!Totals.timed && !create && (flags & 2) == 0 && evm.getGasCalculator().isPrecompile(contract))
      counts.precompiles++;
    if (create) counts.creates++;
    var processor = create ? evm.fullCreation : evm.fullMessage;
    if (processor == null) throw new IllegalStateException("No Besu processor for " + kind);
    if ((flags & 2) != 0) counts.addDelegated(child);
    try {
      processor.process(child, tracer);
    } finally {
      if ((flags & 2) != 0) counts.removeDelegated(child);
    }
    if (f.getMessageFrameStack().peek() != f) throw new IllegalStateException("Incomplete child");
    boolean success = child.getState() == State.COMPLETED_SUCCESS;
    if (success) {
      f.addLogs(child.getLogs());
      f.addSelfDestructs(child.getSelfDestructs());
      f.addCreates(child.getCreates());
    }
    int status = success ? 0 : child.getExceptionalHaltReason().isPresent() ? 1 : 2;
    if (status == 2) counts.reverts++;
    byte[] output = (create && success) ? EMPTY : exact(child.getOutputData());
    // Besu journals refunds in shared TxValues. The parent EVMC result only
    // adds this frame's own refund, never the same child's refund twice.
    io.putInt(0, status);
    io.putLong(4, child.getRemainingGas());
    io.put(12, bytes(childRecipient), 0, 20);
    io.putInt(32, output.length);
    if (output.length <= CHILD_INLINE_OUT_CAP) {
      if (output.length > 0) io.put(36, output, 0, output.length);
      return null;
    }
    return output;
  }
}
