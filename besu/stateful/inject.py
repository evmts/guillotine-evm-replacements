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
    Coverage c=Coverage.current.get();
    return c!=null && c.active && c.isDelegated(frame);
  }
  Code peekCachedCode(final Hash codeHash) {
    if (Hash.EMPTY.getBytes().equals(codeHash.getBytes())) {
      return Code.EMPTY_CODE;
    }
    return jumpDestOnlyCodeCache.getIfPresent(codeHash);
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
    Coverage c=Coverage.enter(frame);
    try {
      if (Coverage.replace) {
        new FullHost(this,frame,operationTracer,c,evmcRevision(evmSpecVersion)).run();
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
            "final PrecompiledContract precompile = evm.delegatedFrame(frame) ? null : precompiles.get(frame.getContractAddress());",
        )
    key = "    this.transferLogEmitter = transferLogEmitter;"
    assert s.count(key) == 1, f"Expected transferLogEmitter assignment in {name}.java"
    p.write_text(s.replace(key, key + "\n    if (evm." + field + " == null) evm." + field + " = this;"))
