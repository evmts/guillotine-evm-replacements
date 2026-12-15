package org.hyperledger.besu.evm;

import java.io.IOException;
import java.lang.invoke.MethodHandles;
import java.lang.invoke.VarHandle;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardOpenOption;
import java.util.concurrent.ConcurrentLinkedQueue;

/** Only aggregate counters in timed mode. Persist after the last measured request. */
final class Totals {
  static final String path = System.getenv("BESU_TOTALS");
  static final boolean timed = path != null;

  static final class ThreadTotals {
    private static final VarHandle ROOTS_VH;
    static {
      try {
        ROOTS_VH = MethodHandles.lookup().findVarHandle(ThreadTotals.class, "roots", long.class);
      } catch (ReflectiveOperationException e) {
        throw new ExceptionInInitializerError(e);
      }
    }
    long frames;
    long evmcFrames;
    long cache;
    long roots;

    void record(long f, long ef, long cs) {
      frames += f;
      evmcFrames += ef;
      if (cs > cache) cache = cs;
      ROOTS_VH.setRelease(this, roots + 1L);
    }

    long readRootsAcquire() {
      return (long) ROOTS_VH.getAcquire(this);
    }
  }

  private static final ConcurrentLinkedQueue<ThreadTotals> ALL = new ConcurrentLinkedQueue<>();

  static ThreadTotals registerThread() {
    ThreadTotals t = new ThreadTotals();
    ALL.add(t);
    return t;
  }

  static {
    if (timed) Runtime.getRuntime().addShutdownHook(new Thread(() -> {
      try {
        long sumFrames = 0;
        long sumEvmc = 0;
        long sumRoots = 0;
        long maxCache = 0;
        for (ThreadTotals t : ALL) {
          long r = t.readRootsAcquire();
          sumRoots += r;
          sumFrames += t.frames;
          sumEvmc += t.evmcFrames;
          if (t.cache > maxCache) maxCache = t.cache;
        }
        long[] data = Coverage.replace ? FullHost.processStats() : null;
        String wb = data == null ? "null" : java.util.Arrays.toString(java.util.Arrays.copyOfRange(data, 6, 16));
        Files.writeString(Path.of(path), "{\"frames\":" + sumFrames + ",\"evmcFrames\":" +
            sumEvmc + Coverage.stats(data == null ? null : java.util.Arrays.copyOf(data, 6)) + ",\"writeback\":" + wb +
            ",\"keccakCache\":" + Coverage.replace + ",\"cacheState\":" + maxCache + ",\"roots\":" + sumRoots + "}\n",
            StandardOpenOption.CREATE_NEW);
      } catch (IOException e) { throw new IllegalStateException(e); }
    }));
  }

  static void add(Coverage c) {
    if (c.totals == null) c.totals = registerThread();
    c.totals.record(c.frames, c.evmcFrames, c.cacheState);
  }
}
