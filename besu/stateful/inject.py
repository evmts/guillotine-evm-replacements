#!/usr/bin/env python3
"""Inject Guillotine stateful EVMC dispatch hooks into Besu 26.11.3 EVM/processor sources."""
from pathlib import Path
import sys

out = Path(sys.argv[1])
p = out / "EVM.java"
s = p.read_text()
entry = "  public void runToHalt(final MessageFrame frame, @NonNull final OperationTracer operationTracer) {"
assert s.count(entry) == 1, "Expected exact single runToHalt entry in EVM.java"
p.write_text(
    s.replace(
        entry,
        """  public boolean delegatedFrame(MessageFrame frame) {
    if (frame.getDepth() == 0) return false;
    Coverage c=Coverage.current.get();
    return c!=null && c.active && c.isDelegated(frame);
  }
  Code peekCachedCode(final Hash codeHash) {
    if (Hash.EMPTY.getBytes().equals(codeHash.getBytes())) {
      return Code.EMPTY_CODE;
    }
    return jumpDestOnlyCodeCache.getIfPresent(codeHash);
  }
  private int cachedEvmcRev;
  private byte[] cachedChainId32;
  int evmcRev() {
    int r = cachedEvmcRev;
    if (r == 0) cachedEvmcRev = r = evmcRevision(evmSpecVersion);
    return r;
  }
  byte[] chainId32() {
    byte[] id = cachedChainId32;
    if (id == null) {
      Bytes b = getChainId().orElseThrow();
      byte[] raw = b.toArrayUnsafe();
      if (raw.length != b.size()) raw = b.toArray();
      if (raw.length > 32) throw new IllegalStateException("ChainId exceeds 32 bytes: " + raw.length);
      byte[] out = new byte[32];
      System.arraycopy(raw, 0, out, 32 - raw.length, raw.length);
      cachedChainId32 = id = out;
    }
    return id;
  }
  private static int evmcRevision(final EvmSpecVersion fork) {
    return switch (fork.name()) {
      case "CANCUN" -> 12;
      case "PRAGUE" -> 13;
      case "OSAKA" -> 14;
      default -> throw new IllegalStateException("Unsupported fork "+fork);
    };
  }
  public volatile org.hyperledger.besu.evm.processor.MessageCallProcessor fullMessage;
  public volatile org.hyperledger.besu.evm.processor.ContractCreationProcessor fullCreation;
"""
        + entry
        + """
    if (Coverage.replace && Totals.timed) {
      FullHost.runTimed(this,frame,operationTracer);
      return;
    }
    runToHaltSlow(frame,operationTracer);
  }

  private void runToHaltSlow(final MessageFrame frame, @NonNull final OperationTracer operationTracer) {
    Coverage c=Coverage.enter(frame);
    try {
      if (Coverage.replace) {
        new FullHost(this,frame,operationTracer,c,evmcRev()).run();
      } else {
        runStock(frame,operationTracer);
      }
      c.exit(frame,evmSpecVersion);
    } catch (Throwable failure) {
      Coverage.clearCurrent();
      Coverage.write("{\\"engine\\":\\"failed\\"}");
      throw failure;
    }
  }

  private void runStock(final MessageFrame frame, @NonNull final OperationTracer operationTracer) {""",
    )
)

for name, field in [("MessageCallProcessor", "fullMessage"), ("ContractCreationProcessor", "fullCreation")]:
    p = out / (name + ".java")
    s = p.read_text()
    if name == "MessageCallProcessor":
        original = "final PrecompiledContract precompile = precompiles.get(frame.getContractAddress());"
        assert s.count(original) == 1, f"Expected precompile lookup in {name}.java"
        s = s.replace(
            original,
            "final PrecompiledContract precompile = (frame.getDepth() > 0 && evm.delegatedFrame(frame)) ? null : precompiles.get(frame.getContractAddress());",
        )
    key = "    this.transferLogEmitter = transferLogEmitter;"
    assert s.count(key) == 1, f"Expected transferLogEmitter assignment in {name}.java"
    p.write_text(s.replace(key, key + "\n    if (evm." + field + " == null) evm." + field + " = this;"))
