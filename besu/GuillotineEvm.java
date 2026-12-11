import java.lang.foreign.Arena;
import java.lang.foreign.FunctionDescriptor;
import java.lang.foreign.Linker;
import java.lang.foreign.MemorySegment;
import java.lang.foreign.SymbolLookup;
import java.lang.invoke.MethodHandle;
import java.nio.file.Path;

import org.apache.tuweni.bytes.Bytes;
import org.hyperledger.besu.evm.EVM;
import org.hyperledger.besu.evm.EvmSpecVersion;
import org.hyperledger.besu.evm.frame.MessageFrame;
import org.hyperledger.besu.evm.operation.OperationRegistry;
import org.hyperledger.besu.evm.tracing.OperationTracer;

import static java.lang.foreign.ValueLayout.ADDRESS;
import static java.lang.foreign.ValueLayout.JAVA_BYTE;
import static java.lang.foreign.ValueLayout.JAVA_LONG;

/** A single-threaded Osaka EVM for the benchmark, embedded inside Besu's message processor. */
final class GuillotineEvm extends EVM implements AutoCloseable {
    static final Bytes CODE = Bytes.fromHexString("0x5f356104005b90600101906001900380600557505f5260205ff3");
    static final long GAS_USED = 38_935;
    private final Arena arena = Arena.ofConfined();
    private final MethodHandle release;
    private final MethodHandle execute;
    private final MemorySegment vm;
    private final MemorySegment code;
    private final MemorySegment input;
    private final MemorySegment output;
    private long completed;

    GuillotineEvm(EVM stock, Path bridge) throws Throwable {
        super(registry(stock), stock.getGasCalculator(), stock.getEvmConfiguration(), EvmSpecVersion.OSAKA);
        try {
            SymbolLookup symbols = SymbolLookup.libraryLookup(bridge, arena);
            Linker linker = Linker.nativeLinker();
            MethodHandle create = linker.downcallHandle(symbols.findOrThrow("pure_evm_new"),
                FunctionDescriptor.of(ADDRESS));
            release = linker.downcallHandle(symbols.findOrThrow("pure_evm_free"),
                FunctionDescriptor.ofVoid(ADDRESS));
            execute = linker.downcallHandle(symbols.findOrThrow("pure_evm_run"),
                FunctionDescriptor.of(JAVA_LONG, ADDRESS, ADDRESS, JAVA_LONG, ADDRESS, JAVA_LONG,
                    JAVA_LONG, ADDRESS));
            code = arena.allocateFrom(JAVA_BYTE, CODE.toArrayUnsafe());
            input = arena.allocate(32);
            output = arena.allocate(32);
            vm = (MemorySegment) create.invokeExact();
            if (vm.equals(MemorySegment.NULL)) {
                throw new IllegalStateException("Guillotine EVMC initialization failed");
            }
        } catch (Throwable error) {
            arena.close();
            throw error;
        }
    }

    private static OperationRegistry registry(EVM stock) {
        OperationRegistry registry = new OperationRegistry();
        System.arraycopy(stock.getOperationsUnsafe(), 0, registry.getOperations(), 0,
            registry.getOperations().length);
        return registry;
    }

    @Override
    public void runToHalt(MessageFrame frame, OperationTracer tracer) {
        long gas = frame.getRemainingGas();
        if (tracer != OperationTracer.NO_TRACING || frame.getType() != MessageFrame.Type.MESSAGE_CALL ||
            frame.getState() != MessageFrame.State.CODE_EXECUTING || frame.getDepth() != 0 ||
            frame.getPC() != 0 || frame.stackTopV2() != 0 || frame.memoryByteSize() != 0 ||
            gas < GAS_USED || frame.getInputData().size() != 32 ||
            !CODE.equals(frame.getCode().getBytes())) {
            super.runToHalt(frame, tracer);
            return;
        }

        MemorySegment.copy(MemorySegment.ofArray(frame.getInputData().toArrayUnsafe()), 0,
            input, 0, input.byteSize());
        long left;
        try {
            left = (long) execute.invokeExact(vm, code, code.byteSize(), input, input.byteSize(), gas, output);
        } catch (Throwable error) {
            throw new IllegalStateException("Guillotine EVMC invocation failed", error);
        }
        if (left < 0 || gas - left != GAS_USED) {
            throw new IllegalStateException("Unexpected Guillotine result for this frame shape");
        }
        Bytes bytes = Bytes.wrap(output.toArray(JAVA_BYTE));
        frame.decrementRemainingGas(gas - left);
        frame.setPC(CODE.size() - 1);
        frame.writeMemory(0, bytes.size(), bytes);
        frame.setOutputData(bytes);
        frame.setState(MessageFrame.State.CODE_SUCCESS);
        completed++;
    }

    long completed() {
        return completed;
    }

    @Override
    public void close() {
        try {
            release.invokeExact(vm);
        } catch (Throwable error) {
            throw new IllegalStateException("Guillotine EVMC release failed", error);
        } finally {
            arena.close();
        }
    }
}
