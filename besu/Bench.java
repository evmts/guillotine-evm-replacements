import java.math.BigInteger;
import java.nio.file.Path;
import java.util.Arrays;
import java.util.Locale;

import org.apache.tuweni.bytes.Bytes;
import org.apache.tuweni.bytes.Bytes32;
import org.hyperledger.besu.datatypes.Address;
import org.hyperledger.besu.datatypes.Wei;
import org.hyperledger.besu.evm.Code;
import org.hyperledger.besu.evm.EVM;
import org.hyperledger.besu.evm.MainnetEVMs;
import org.hyperledger.besu.evm.fluent.SimpleWorld;
import org.hyperledger.besu.evm.frame.BlockValues;
import org.hyperledger.besu.evm.frame.MessageFrame;
import org.hyperledger.besu.evm.internal.EvmConfiguration;
import org.hyperledger.besu.evm.precompile.PrecompileContractRegistry;
import org.hyperledger.besu.evm.processor.MessageCallProcessor;
import org.hyperledger.besu.evm.tracing.OperationTracer;

public final class Bench {
    private static final long GAS_LIMIT = 1_000_000;
    private static final int BATCH = 2_000;
    private static final int WARMUP = 20;
    private static final int SAMPLES = 15;
    private static final Code CODE = new Code(GuillotineEvm.CODE);
    private static final Bytes INPUT = Bytes32.fromHexStringLenient("0x29");
    private static final Bytes EXPECTED = Bytes32.fromHexStringLenient("0x429");
    private static final Address ACCOUNT = Address.fromHexString("0x1000");
    private static final BlockValues BLOCK = new BlockValues() {};
    private static volatile long consumed;

    private final SimpleWorld world = new SimpleWorld();
    private final MessageCallProcessor processor;

    private Bench(EVM engine) {
        world.createAccount(ACCOUNT, 0, Wei.ONE).setCode(CODE.getBytes());
        processor = new MessageCallProcessor(engine, new PrecompileContractRegistry());
    }

    private MessageFrame execute() {
        MessageFrame frame = MessageFrame.builder()
            .type(MessageFrame.Type.MESSAGE_CALL)
            .worldUpdater(world.updater())
            .initialGas(GAS_LIMIT)
            .address(ACCOUNT)
            .contract(ACCOUNT)
            .originator(ACCOUNT)
            .sender(ACCOUNT)
            .gasPrice(Wei.ZERO)
            .blobGasPrice(Wei.ZERO)
            .value(Wei.ZERO)
            .apparentValue(Wei.ZERO)
            .inputData(INPUT)
            .code(CODE)
            .blockValues(BLOCK)
            .miningBeneficiary(ACCOUNT)
            .blockHashLookup((current, number) -> null)
            .completer(completed -> {})
            .enableEvmV2(true)
            .build();
        while (!frame.getMessageFrameStack().isEmpty()) {
            processor.process(frame.getMessageFrameStack().peek(), OperationTracer.NO_TRACING);
        }
        return frame;
    }

    private void verify() {
        MessageFrame frame = execute();
        if (frame.getState() != MessageFrame.State.COMPLETED_SUCCESS ||
            GAS_LIMIT - frame.getRemainingGas() != GuillotineEvm.GAS_USED ||
            !frame.getOutputData().equals(EXPECTED) || frame.getGasRefund() != 0 ||
            !frame.getLogs().isEmpty() || world.get(ACCOUNT).getBalance().compareTo(Wei.ONE) != 0 ||
            world.get(ACCOUNT).getNonce() != 0 || !world.get(ACCOUNT).getCode().equals(CODE.getBytes())) {
            throw new IllegalStateException("Result, gas, or state did not match the fixture");
        }
    }

    private double time() {
        long observed = 0;
        long start = System.nanoTime();
        for (int i = 0; i < BATCH; i++) {
            MessageFrame frame = execute();
            observed += frame.getRemainingGas() + frame.getOutputData().size();
        }
        long elapsed = System.nanoTime() - start;
        consumed = observed;
        return elapsed / (double) BATCH;
    }

    public static void main(String[] args) throws Throwable {
        if (args.length == 0 || args.length > 2 || (args.length == 2 && !args[1].equals("--verify"))) {
            throw new IllegalArgumentException("usage: Bench /absolute/path/to/libpure_evm.so [--verify]");
        }
        EvmConfiguration configuration = new EvmConfiguration(
            32_000L, EvmConfiguration.WorldUpdaterMode.STACKED, true, true);
        EVM stock = MainnetEVMs.osaka(BigInteger.ONE, configuration);
        try (GuillotineEvm guillotine = new GuillotineEvm(stock, Path.of(args[0]))) {
            Bench baseline = new Bench(stock);
            Bench replacement = new Bench(guillotine);
            baseline.verify();
            replacement.verify();
            if (guillotine.completed() != 1) {
                throw new IllegalStateException("Guillotine did not execute the test frame");
            }
            System.out.println("parity: status=success gas=38935 output=1065 logs=0 refund=0");
            if (args.length == 2) {
                return;
            }
            for (int i = 0; i < WARMUP; i++) {
                baseline.time();
                replacement.time();
            }
            double[] stockTimes = new double[SAMPLES];
            double[] replacementTimes = new double[SAMPLES];
            System.out.println("sample,besu_ns_per_call,guillotine_ns_per_call");
            for (int i = 0; i < SAMPLES; i++) {
                if ((i & 1) == 0) {
                    stockTimes[i] = baseline.time();
                    replacementTimes[i] = replacement.time();
                } else {
                    replacementTimes[i] = replacement.time();
                    stockTimes[i] = baseline.time();
                }
                System.out.printf(Locale.ROOT, "%d,%.2f,%.2f%n", i + 1, stockTimes[i], replacementTimes[i]);
            }
            if (guillotine.completed() != 1L + (WARMUP + SAMPLES) * BATCH) {
                throw new IllegalStateException("The benchmark did not execute every replacement frame");
            }
            Arrays.sort(stockTimes);
            Arrays.sort(replacementTimes);
            System.out.printf(Locale.ROOT, "median,%.2f,%.2f%n",
                stockTimes[SAMPLES / 2], replacementTimes[SAMPLES / 2]);
        }
    }
}
