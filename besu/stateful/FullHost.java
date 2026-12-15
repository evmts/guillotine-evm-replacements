package org.hyperledger.besu.evm;

import java.lang.ref.Reference;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.util.*;
import org.apache.tuweni.bytes.Bytes;
import org.apache.tuweni.bytes.Bytes32;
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
  private native long executeFast(long gas, long packedMeta);
  private native byte[] takeLargeOutput();
  private native byte[] executePacked(byte[] largeCode, int inlineCodeLen,
      byte[] largeInput, int inlineInputLen,
      ByteBuffer arena, int txLen, int rev, int depth,
      boolean readonly, long gas, long[] detailedFields);

  private static final int IO_CAP = 32768;
  private static final int WB_CAP = 8192;
  private static final int TX_INIT_CAP = 4096;
  private static final int INLINE_EXEC_IN_CAP = 4096;
  private static final int INLINE_CODE_CAP = 24576;
  private static final int INLINE_OUT_CAP = 16384;
  private static final int CHILD_INLINE_OUT_CAP = 512;
  private static final byte[] EMPTY = {};
  private static final byte[] ZERO64 = new byte[64];

  private static final class Scratch {
    final ByteBuffer arena;
    final ByteBuffer io;
    final ByteBuffer wb;
    final ByteBuffer tx;
    final byte[] word32 = new byte[32];
    boolean arenaBound;

    Scratch(int txCapacity) {
      arena = ByteBuffer.allocateDirect(Math.addExact(IO_CAP + WB_CAP, txCapacity));
      io = arena.slice(0, IO_CAP).order(ByteOrder.nativeOrder());
      wb = arena.slice(IO_CAP, WB_CAP).order(ByteOrder.nativeOrder());
      tx = arena.slice(IO_CAP + WB_CAP, txCapacity).order(ByteOrder.nativeOrder());
    }
  }
  private static final ThreadLocal<Scratch> SCRATCH =
      ThreadLocal.withInitial(() -> new Scratch(TX_INIT_CAP));

  private static Scratch scratchFor(MessageFrame frame) {
    Scratch current = SCRATCH.get();
    // Descendants must use the region held by the root JNI invocation.
    if (frame.getDepth() == 0) {
      int hashes = frame.getVersionedHashes().orElse(List.of()).size();
      int needed = Math.addExact(224, Math.multiplyExact(32, hashes));
      if (needed > current.tx.capacity()) {
        current = new Scratch(needed);
        SCRATCH.set(current);
      }
    }
    return current;
  }

  private final EVM evm;
  private final MessageFrame f;
  private final OperationTracer tracer;
  private final Coverage counts;
  private final int evmcRev;
  private final Scratch scratch;
  private final Address recipient;
  private final long recLo;
  private final long recHi;
  private final int recTail;

  FullHost(EVM evm, MessageFrame f, OperationTracer tracer, Coverage counts, int evmcRev) {
    this.evm = evm;
    this.f = f;
    this.tracer = tracer;
    this.counts = counts;
    this.evmcRev = evmcRev;
    this.scratch = scratchFor(f);
    this.recipient = f.getRecipientAddress();
    // FullHost is constructed immediately before run. Stage the recipient once.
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
  private static byte[] bytes(Address a) { return exact(a.getBytes()); }

  private static void putZero32(ByteBuffer buf, int off) {
    buf.putLong(off, 0L);
    buf.putLong(off + 8, 0L);
    buf.putLong(off + 16, 0L);
    buf.putLong(off + 24, 0L);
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
      return;
    }
    putWord32(buf, off, (Bytes) v);
  }

  private boolean equalsRecipient(ByteBuffer buf, int off) {
    return buf.getLong(off) == recLo
        && buf.getLong(off + 8) == recHi
        && buf.getInt(off + 16) == recTail;
  }

  private boolean equalsWord32(ByteBuffer buf, int off, UInt256 actual) {
    if (actual.isZero()) {
      return (buf.getLong(off) | buf.getLong(off + 8) | buf.getLong(off + 16) | buf.getLong(off + 24)) == 0L;
    }
    byte[] raw = exact(actual);
    int len = raw.length;
    int pad = 32 - len;
    if (pad == 0) {
      byte[] tmp = scratch.word32;
      buf.get(off, tmp, 0, 32);
      return Arrays.equals(tmp, 0, 32, raw, 0, 32);
    }
    for (int i = 0; i < pad; i++) {
      if (buf.get(off + i) != 0) return false;
    }
    for (int i = 0; i < len; i++) {
      if (buf.get(off + pad + i) != raw[i]) return false;
    }
    return true;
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

  private void applyWriteback(int count) {
    if (!Totals.timed) counts.callbacks[17]++;
    ByteBuffer wb = scratch.wb;
    if (f.isStatic() || !equalsRecipient(wb, 0) || count < 1 || count > 64)
      throw new IllegalStateException("Invalid write-back context");
    var ac = f.getWorldUpdater().getAccount(recipient);
    int off = 20;
    for (int i = 0; i < count; i++) {
      UInt256 k = UInt256.fromBytes(readBytes32(wb, off));
      if (!equalsWord32(wb, off + 32, ac.getStorageValue(k)))
        throw new IllegalStateException("Stale write-back");
      UInt256 next = UInt256.fromBytes(readBytes32(wb, off + 64));
      ac.setStorageValue(k, next);
      off += 96;
    }
  }

  private int writeTx(ByteBuffer out) {
    var block = f.getBlockValues();
    var hashes = f.getVersionedHashes().orElse(List.of());
    int total = 224 + hashes.size() * 32;
    putWord32(out, 0, f.getGasPrice().toUInt256());
    out.put(32, bytes(f.getOriginatorAddress()), 0, 20);
    out.put(52, bytes(f.getMiningBeneficiary()), 0, 20);
    out.putLong(72, block.getNumber());
    out.putLong(80, block.getTimestamp());
    out.putLong(88, block.getGasLimit());
    putWord32(out, 96, block.getMixHashOrPrevRandao());
    putWord32(out, 128, evm.getChainId().orElseThrow());
    putWord32(out, 160, block.getBaseFee().orElse(Wei.ZERO).toUInt256());
    putWord32(out, 192, f.getBlobGasPrice().toUInt256());
    int off = 224;
    for (var hash : hashes) {
      putWord32(out, off, hash.getBytes());
      off += 32;
    }
    return total;
  }

  void run() {
    if (f.getState() != State.CODE_EXECUTING || f.getPC() != 0 || f.memoryByteSize() != 0 ||
        f.getMaxStackSize() != 1024 || tracer.tracesOperations()) {
      throwUnsupportedEntry();
    }
    ByteBuffer io = scratch.io;
    io.put(20, bytes(f.getSenderAddress()), 0, 20);
    io.put(40, bytes(f.getContractAddress()), 0, 20);
    putWord32(io, 60, f.getApparentValue().toUInt256());

    Bytes inputBytes = f.getInputData();
    int inSize = inputBytes.size();
    Bytes codeBytes = f.getCode().getBytes();
    int codeLen = codeBytes.size();
    int depth = f.getDepth();

    if (Totals.timed && inSize <= INLINE_EXEC_IN_CAP && codeLen <= INLINE_CODE_CAP
        && (depth > 0 || scratch.arenaBound)) {
      int txLen = depth == 0 ? writeTx(scratch.tx) : 224;
      if (txLen == 224) {
        if (inSize > 0) io.put(92, exact(inputBytes), 0, inSize);
        if (codeLen > 0) io.put(92 + inSize, exact(codeBytes), 0, codeLen);
        long gas = f.getRemainingGas();
        long meta = (codeLen & 0xffffL)
            | ((inSize & 0xffffL) << 16)
            | ((evmcRev & 0xffL) << 32)
            | ((depth & 0xfffL) << 40)
            | (f.isStatic() ? (1L << 52) : 0L);
        long res = executeFast(gas, meta);
        Reference.reachabilityFence(scratch.arena);
        counts.evmcFrames++;
        int status = (byte) res;
        int wbPending = (int) ((res >>> 8) & 0xffL);
        int outLen = (int) (res >>> 24);
        long left = io.getLong(0);
        long refund = (res & (1L << 16)) != 0 ? io.getLong(8) : 0L;
        long cacheState = (res & (1L << 18)) != 0 ? -1L : ((res >>> 19) & 3L);
        byte[] largeOutput = (res & (1L << 17)) != 0 ? takeLargeOutput() : null;
        if (wbPending > 0) applyWriteback(wbPending);
        if (cacheState < 0) throw new IllegalStateException("Keccak cache disabled");
        if (depth == 0) counts.cacheState = cacheState;
        if (status == 0 && left >= 0 && left <= gas && outLen >= 0) {
          Bytes data;
          if (outLen == 0) {
            data = Bytes.EMPTY;
          } else if (largeOutput != null) {
            data = Bytes.wrap(largeOutput);
          } else {
            byte[] inlineOut = new byte[outLen];
            io.get(16, inlineOut, 0, outLen);
            data = Bytes.wrap(inlineOut);
          }
          f.setGasRemaining(left);
          f.setOutputData(data);
          if (refund != 0) f.incrementGasRefund(refund);
          f.setState(State.CODE_SUCCESS);
          return;
        }
        finishNonSuccess(status, left, refund, gas, outLen, largeOutput, 16);
        return;
      }
      runSlow(inputBytes, inSize, codeBytes, codeLen, depth, txLen);
      return;
    }
    int txLen = depth == 0 ? writeTx(scratch.tx) : -1;
    runSlow(inputBytes, inSize, codeBytes, codeLen, depth, txLen);
  }

  private static void throwUnsupportedEntry() {
    throw new IllegalStateException("Unsupported frame entry or operation tracer");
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
    byte[] largeOutput = executePacked(
        largeCode, inlineCodeLen,
        largeInput, inlineInputLen,
        arenaArg, txLen, evmcRev, depth, f.isStatic(), gas, detailedFields);
    Reference.reachabilityFence(scratch.arena);
    if (depth == 0) scratch.arenaBound = true;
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
    if (cacheState < 0) throw new IllegalStateException("Keccak cache disabled");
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
    if (Coverage.writebackEnabled && (op == 1 || op == 2 || op == 13))
      throw new IllegalStateException("Direct storage callback in write-back mode");
    if (op == 17) {
      applyWriteback(arg1);
      return 1L;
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
        else putWord32(io, 0, ac.getBalance().toBytes());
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
