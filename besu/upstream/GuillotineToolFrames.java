package org.hyperledger.besu.evm.processor;

import java.lang.foreign.Arena;
import java.lang.foreign.FunctionDescriptor;
import java.lang.foreign.Linker;
import java.lang.foreign.MemorySegment;
import java.lang.foreign.SymbolLookup;
import java.lang.invoke.MethodHandle;
import java.nio.file.Files;
import java.nio.file.Path;

import org.apache.tuweni.bytes.Bytes;
import org.hyperledger.besu.datatypes.Address;
import org.hyperledger.besu.datatypes.Wei;
import org.hyperledger.besu.evm.EVM;
import org.hyperledger.besu.evm.EvmSpecVersion;
import org.hyperledger.besu.evm.frame.MessageFrame;
import org.hyperledger.besu.evm.tracing.OperationTracer;

import static java.lang.foreign.ValueLayout.ADDRESS;
import static java.lang.foreign.ValueLayout.JAVA_BYTE;
import static java.lang.foreign.ValueLayout.JAVA_LONG;

/** The bench-loop.sh runner starts one JVM per upstream case. */
final class GuillotineToolFrames {
    private static final Backend BACKEND = open();

    private GuillotineToolFrames() {}

    static void run(EVM evm, MessageFrame frame, OperationTracer tracer) {
        if (BACKEND == null) {
            evm.runToHalt(frame, tracer);
            return;
        }
        if (evm.getEvmVersion() != EvmSpecVersion.ISTANBUL ||
            frame.getState() != MessageFrame.State.CODE_EXECUTING ||
            frame.getType() != MessageFrame.Type.MESSAGE_CALL ||
            frame.getDepth() != 0 || frame.getPC() != 0 ||
            frame.isStatic() || !frame.getValue().equals(Wei.ZERO) ||
            tracer != OperationTracer.NO_TRACING ||
            frame.memoryByteSize() != 0 ||
            (frame.runsOnEvmV2() ? frame.stackTopV2() : frame.stackSize()) != 0 ||
            !BACKEND.sender.equals(frame.getSenderAddress()) ||
            !BACKEND.receiver.equals(frame.getRecipientAddress()) ||
            !BACKEND.code.equals(frame.getCode().getBytes()) ||
            !BACKEND.input.equals(frame.getInputData()) ||
            BACKEND.gas != frame.getRemainingGas()) {
            throw new IllegalStateException("Unexpected frame in official Besu benchmark");
        }
        BACKEND.run(frame);
    }

    private static Backend open() {
        String library = System.getenv("BESU_OFFICIAL_EVMC_LIBRARY");
        if (library == null)
            return null;
        try {
            Backend backend = new Backend(Path.of(library),
                Path.of(System.getenv("BESU_OFFICIAL_FIXTURE")));
            Runtime.getRuntime().addShutdownHook(new Thread(() -> {
                System.err.println("guillotine frames=" + backend.frames);
                backend.close();
            }));
            return backend;
        } catch (Throwable error) {
            throw new IllegalStateException("Failed to open Guillotine benchmark bridge", error);
        }
    }

    private static final class Backend {
        final Arena arena = Arena.ofShared();
        final Bytes code;
        final Bytes input;
        final Address sender;
        final Address receiver;
        final long gas;
        final MemorySegment codeBytes;
        final MemorySegment inputBytes;
        final MemorySegment output;
        final MemorySegment vm;
        final MethodHandle execute;
        final MethodHandle release;
        long frames;

        Backend(Path library, Path fixture) throws Throwable {
            try {
                var fields = Files.readAllLines(fixture);
                if (fields.size() != 5)
                    throw new IllegalArgumentException("Malformed upstream benchmark fixture");
                code = Bytes.fromHexString(fields.get(0));
                input = Bytes.fromHexString(fields.get(1));
                sender = Address.fromHexString(fields.get(2));
                receiver = Address.fromHexString(fields.get(3));
                gas = Long.parseLong(fields.get(4));

                SymbolLookup symbols = SymbolLookup.libraryLookup(library, arena);
                Linker linker = Linker.nativeLinker();
                MethodHandle create = linker.downcallHandle(symbols.findOrThrow("istanbul_vm_create"),
                    FunctionDescriptor.of(ADDRESS));
                release = linker.downcallHandle(symbols.findOrThrow("istanbul_vm_destroy"),
                    FunctionDescriptor.ofVoid(ADDRESS));
                execute = linker.downcallHandle(symbols.findOrThrow("istanbul_vm_run"),
                    FunctionDescriptor.of(JAVA_LONG, ADDRESS, ADDRESS, JAVA_LONG, ADDRESS,
                        JAVA_LONG, JAVA_LONG, ADDRESS));
                codeBytes = arena.allocateFrom(JAVA_BYTE, code.toArrayUnsafe());
                inputBytes = arena.allocateFrom(JAVA_BYTE, input.toArrayUnsafe());
                output = arena.allocate(32);
                vm = (MemorySegment) create.invokeExact();
                if (vm.equals(MemorySegment.NULL))
                    throw new IllegalStateException("Failed to initialize Guillotine EVMC");
            } catch (Throwable error) {
                arena.close();
                throw error;
            }
        }

        void run(MessageFrame frame) {
            long left;
            try {
                left = (long) execute.invokeExact(vm, codeBytes, codeBytes.byteSize(),
                    inputBytes, inputBytes.byteSize(), gas, output);
            } catch (Throwable error) {
                throw new IllegalStateException("Guillotine bridge failed", error);
            }
            if (left < 0)
                throw new IllegalStateException("Guillotine failed the selected upstream frame");
            frame.decrementRemainingGas(gas - left);
            frame.setOutputData(Bytes.wrap(output.toArray(JAVA_BYTE)));
            frame.setState(MessageFrame.State.CODE_SUCCESS);
            frames++;
        }

        void close() {
            try {
                release.invokeExact(vm);
            } catch (Throwable error) {
                throw new IllegalStateException("Guillotine EVMC release failed", error);
            } finally {
                arena.close();
            }
        }
    }
}
