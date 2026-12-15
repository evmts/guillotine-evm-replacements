package org.hyperledger.besu.evm;
import java.util.*;
import java.nio.file.*;
import java.io.*;
import org.hyperledger.besu.evm.frame.*;
import org.hyperledger.besu.datatypes.Address;

/** One record per root. Count all descendant entries, including system calls. */
final class Coverage {
  static final boolean replace="guillotine".equals(System.getenv("BESU_ENGINE"));
  static final ThreadLocal<Coverage> current=new ThreadLocal<>();
  static Coverage lastTimed;
  static Coverage timedCurrent() {
    Coverage c = lastTimed;
    return (c != null && c.owner == Thread.currentThread()) ? c : current.get();
  }
  static FullHost activeHost() {
    Coverage c = lastTimed;
    return (c != null && c.owner == Thread.currentThread()) ? c.activeHost : activeHostSlow();
  }
  private static FullHost activeHostSlow() {
    Coverage c = current.get();
    return c != null ? c.activeHost : null;
  }
  static final Address SYSTEM=Address.fromHexString("0xfffffffffffffffffffffffffffffffffffffffe");
  final Thread owner=Thread.currentThread();
  final long[] callbacks=Totals.timed?null:new long[18];
  long gas, evmcFrames, frames, creates, precompiles, reverts;
  Set<MessageFrame> delegatedFrames;
  boolean active;
  long[] tiers, writeback;
  Totals.ThreadTotals totals;
  FullHost.Scratch scratch;
  FullHost rootHost;
  FullHost activeHost;
  static final boolean writebackEnabled=replace && !"0".equals(System.getenv("GUILLOTINE_WRITEBACK"));
  static final boolean jit=replace && !"0".equals(System.getenv("GUILLOTINE_JIT"));
  static String stats(long[] values) {
    return ",\"writebackEnabled\":"+writebackEnabled+",\"jit\":"+jit+",\"fusion\":"+replace+",\"threshold\":"+(replace?2:0)+
           ",\"tiers\":"+Arrays.toString(values);
  }
  long cacheState;
  long minStack=Long.MAX_VALUE, maxStack, maxDepth, delegated;

  void addDelegated(MessageFrame frame) {
    if (delegatedFrames==null) delegatedFrames=Collections.newSetFromMap(new IdentityHashMap<>());
    delegatedFrames.add(frame);
  }
  void removeDelegated(MessageFrame frame) {
    if (delegatedFrames!=null) delegatedFrames.remove(frame);
  }
  boolean isDelegated(MessageFrame frame) {
    return delegatedFrames!=null && delegatedFrames.contains(frame);
  }
  static void clearCurrent() {
    if (Totals.timed) {
      Coverage c=current.get();
      if (c!=null) {
        c.active=false;
        c.activeHost=c.rootHost;
        if (c.delegatedFrames!=null) c.delegatedFrames.clear();
      }
    } else {
      current.remove();
    }
  }
  static Coverage enter(MessageFrame frame) {
    Coverage c=current.get();
    if (c==null || !c.active) {
      if (frame.getDepth()!=0) throw new IllegalStateException("Root missing");
      if (c==null) {
        c=new Coverage();
        current.set(c);
      } else {
        c.evmcFrames=0;
        c.frames=0;
        c.creates=0;
        c.precompiles=0;
        c.reverts=0;
        c.cacheState=0;
        c.delegated=0;
        if (c.delegatedFrames!=null) c.delegatedFrames.clear();
      }
      c.active=true;
      c.gas=frame.getRemainingGas();
    }
    if (frame.getPC()==0) c.frames++;
    return c;
  }
  static synchronized void write(String line) {
    String path=System.getenv("COVERAGE");
    if (path==null) return;
    try {
      Files.writeString(Path.of(path),line+"\n",
          StandardOpenOption.CREATE,StandardOpenOption.APPEND);
    } catch(IOException e){throw new UncheckedIOException(e);}
  }
  static void throwIncomplete() {
    throw new IllegalStateException("Incomplete EVMC coverage");
  }
  void exit(MessageFrame frame,EvmSpecVersion fork) {
    if (frame.getDepth()!=0 || frame.getState()==MessageFrame.State.CODE_SUSPENDED) return;
    if (Totals.timed) {
      active=false;
      if (delegatedFrames!=null) delegatedFrames.clear();
      if (replace && evmcFrames!=frames) throwIncomplete();
      Totals.add(this);
      return;
    }
    exitAudit(frame,fork);
  }
  private void exitAudit(MessageFrame frame,EvmSpecVersion fork) {
    current.remove();
    if (replace && evmcFrames!=frames) throwIncomplete();
    boolean halt=frame.getState()==MessageFrame.State.EXCEPTIONAL_HALT;
    String status=halt?frame.getExceptionalHaltReason().orElseThrow().toString():frame.getState().name();
    if (frame.getExceptionalHaltReason().orElse(null)==ExceptionalHaltReason.INSUFFICIENT_GAS) status="out_of_gas";
    write("{\"engine\":\""+(replace?"guillotine":"stock")+"\",\"fork\":\""+fork.name()+
      "\",\"system\":"+SYSTEM.equals(frame.getSenderAddress())+",\"to\":\""+frame.getContractAddress().toHexString()+
      "\",\"gas\":"+gas+",\"left\":"+(halt?0:frame.getRemainingGas())+",\"status\":\""+status+
      "\",\"output\":\""+(halt?"0x":frame.getOutputData().toHexString())+"\",\"frames\":"+frames+
      ",\"evmcFrames\":"+evmcFrames+",\"callbacks\":"+Arrays.toString(callbacks)+
      ",\"creates\":"+creates+",\"precompiles\":"+precompiles+",\"reverts\":"+reverts+
      stats(tiers)+",\"writeback\":"+Arrays.toString(writeback)+",\"keccakCache\":"+replace+",\"cacheState\":"+cacheState+
      ",\"maxDepth\":"+maxDepth+",\"stackSpan\":"+(evmcFrames==0?0:maxStack-minStack)+
      ",\"delegated\":"+delegated+",\"hostJournal\":"+replace+
      ",\"refund\":"+frame.getGasRefund()+",\"thread\":\""+Thread.currentThread().getName()+"\"}");
  }
}
