package org.hyperledger.besu.evm;

import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardOpenOption;
import java.util.concurrent.atomic.LongAdder;

/** Only aggregate counters in timed mode. Persist after the last measured request. */
final class Totals {
  static final String path=System.getenv("BESU_TOTALS");
  static final boolean timed=path!=null;
  private static final LongAdder frames=new LongAdder();
  private static final LongAdder evmcFrames=new LongAdder();
  private static final java.util.concurrent.atomic.AtomicLong cache=new java.util.concurrent.atomic.AtomicLong();
  private static final LongAdder roots=new LongAdder();
  static {
    if (timed) Runtime.getRuntime().addShutdownHook(new Thread(()->{
      try {
        long[] data=Coverage.replace?FullHost.processStats():null;
        String wb=data==null?"null":java.util.Arrays.toString(java.util.Arrays.copyOfRange(data,6,16));
        Files.writeString(Path.of(path),"{\"frames\":"+frames.sum()+",\"evmcFrames\":"+
            evmcFrames.sum()+Coverage.stats(data==null?null:java.util.Arrays.copyOf(data,6))+",\"writeback\":"+wb+",\"keccakCache\":"+Coverage.replace+",\"cacheState\":"+cache.get()+",\"roots\":"+roots.sum()+"}\n",StandardOpenOption.CREATE_NEW);
      } catch (IOException e) { throw new IllegalStateException(e); }
    }));
  }
  static void add(Coverage c) {
    roots.increment();
    if (c.cacheState>cache.get()) cache.set(c.cacheState);
    frames.add(c.frames);
    evmcFrames.add(c.evmcFrames);
  }
}
