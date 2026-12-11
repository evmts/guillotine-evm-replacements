using BenchmarkDotNet.Attributes;
using BenchmarkDotNet.Configs;
using BenchmarkDotNet.Jobs;
using BenchmarkDotNet.Toolchains.InProcess.Emit;
using BenchmarkDotNet.Running;
using Nethermind.Blockchain;
using Nethermind.Core;
using Nethermind.Core.Crypto;
using Nethermind.Core.Specs;
using Nethermind.Db;
using Nethermind.Evm;
using Nethermind.Evm.CodeAnalysis;
using Nethermind.Evm.GasPolicy;
using Nethermind.Evm.State;
using Nethermind.Evm.Tracing;
using Nethermind.Int256;
using Nethermind.Logging;
using Nethermind.Specs;
using Nethermind.Specs.Forks;
using Nethermind.State;
using Nethermind.Trie;
using Nethermind.Trie.Pruning;

if (args is ["--verify"])
{
    using EvmBenchmarks example = new();
    example.Setup();
    Console.WriteLine("Parity verified for Osaka loop-1024 at the Nethermind frame boundary.");
}
else
{
    BenchmarkSwitcher.FromAssembly(typeof(EvmBenchmarks).Assembly).Run(args);
}

[Config(typeof(EvmBenchmarkJob))]
[MemoryDiagnoser]
public class EvmBenchmarks : IDisposable
{
    private const ulong GasLimit = 1_000_000;
    private static readonly byte[] Input = Convert.FromHexString(
        "0000000000000000000000000000000000000000000000000000000000000029");
    private static readonly byte[] Expected = Convert.FromHexString(
        "0000000000000000000000000000000000000000000000000000000000000429");
    private static readonly FixtureBlockhashProvider BlockHashes = new();
    private readonly GuillotineRunner _runner = new();
    private readonly EthereumVirtualMachine _stock =
        new(BlockHashes, MainnetSpecProvider.Instance, NullLogManager.Instance);
    private readonly EthereumVirtualMachine _guillotine;
    private readonly CodeInfo _code = new(GuillotineRunner.Code.ToArray());
    private readonly MemDb _stateDb = new();
    private readonly MemDb _codeDb = new();
    private ITrieStore _trie = null!;
    private IWorldState _state = null!;
    private IDisposable _scope = null!;

    public EvmBenchmarks()
    {
#pragma warning disable NMEVM0001
        _guillotine = new(BlockHashes, MainnetSpecProvider.Instance, NullLogManager.Instance, _runner);
#pragma warning restore NMEVM0001
    }

    [GlobalSetup]
    public void Setup()
    {
        _trie = new OverlayTrieStore(_stateDb, new RawTrieStore(_stateDb));
        _state = new WorldState(
            new TrieStoreScopeProvider(_trie, _codeDb, UnavailableStateHeaderProvider.Instance, NullLogManager.Instance),
            NullLogManager.Instance);
        _scope = _state.BeginScope(IWorldState.PreGenesis);
        _state.CreateAccount(Address.Zero, UInt256.One);
        _state.Commit(Osaka.Instance);
        _state.RecalculateStateRoot();

        BlockHeader header = new(Keccak.Zero, Keccak.Zero, Address.Zero, UInt256.Zero,
            MainnetSpecProvider.OsakaActivation.BlockNumber, (long)GasLimit,
            MainnetSpecProvider.OsakaActivation.Timestamp!.Value, []);
        BlockExecutionContext block = new(header, Osaka.Instance);
        TxExecutionContext transaction =
            new(Address.Zero, new EthereumCodeInfoRepository(_state), null, 0);
        _stock.SetBlockExecutionContext(block);
        _stock.SetTxExecutionContext(transaction);
        _guillotine.SetBlockExecutionContext(block);
        _guillotine.SetTxExecutionContext(transaction);

        Verify(_stock);
        Verify(_guillotine);
        if (_runner.Completed != 1)
            throw new InvalidOperationException("Guillotine did not execute the test frame");
    }

    [Benchmark(Baseline = true)]
    public ulong Nethermind() => Execute(_stock, verify: false);

    [Benchmark]
    public ulong Guillotine() => Execute(_guillotine, verify: false);

    private void Verify(EthereumVirtualMachine vm)
    {
        Hash256 rootBefore = _state.StateRoot;
        Execute(vm, verify: true);
        if (_state.StateRoot != rootBefore || _state.GetBalance(Address.Zero) != UInt256.One)
            throw new InvalidOperationException("World state changed after the pure frame");
    }

    private ulong Execute(EthereumVirtualMachine vm, bool verify)
    {
        using ExecutionEnvironment environment = ExecutionEnvironment.Rent(_code, Address.Zero,
            Address.Zero, Address.Zero, 0, UInt256.Zero, Input);
        using VmState<EthereumGasPolicy> state = VmState<EthereumGasPolicy>.RentTopLevel(
            EthereumGasPolicy.FromULong(GasLimit), ExecutionType.TRANSACTION, environment,
            new StackAccessTracker(), _state.TakeSnapshot());
        TransactionSubstate result = vm.ExecuteTransaction<OffFlag>(state, _state, NullTxTracer.Instance);
        ulong used = GasLimit - state.Gas.Value;
        if (verify && (result.IsError || result.ShouldRevert || result.Refund != 0 ||
            result.Logs is { Count: > 0 } || !result.Output.Span.SequenceEqual(Expected) ||
            used != GuillotineRunner.GasUsed || vm.OpCodeCount != GuillotineRunner.Instructions ||
            _state.GetBalance(Address.Zero) != UInt256.One || _state.GetNonce(Address.Zero) != UInt256.Zero))
        {
            throw new InvalidOperationException(
                $"Parity failed: gas={used}, opcodes={vm.OpCodeCount}, result={result.Error}, output={Convert.ToHexString(result.Output.Span)}");
        }
        _state.Reset();
        return used;
    }

    [GlobalCleanup]
    public void Dispose()
    {
        _scope?.Dispose();
        _trie?.Dispose();
        _stateDb.Dispose();
        _codeDb.Dispose();
        _stock.Dispose();
        _guillotine.Dispose();
        _runner.Dispose();
    }
}

public sealed class EvmBenchmarkJob : ManualConfig
{
    public EvmBenchmarkJob()
    {
        // Nethermind's BenchmarkDotNet version predates the .NET 11 SDK validator.
        AddJob(Job.Default.WithToolchain(InProcessEmitToolchain.Instance)
            .WithLaunchCount(1).WithWarmupCount(6).WithIterationCount(12));
    }
}

internal sealed class FixtureBlockhashProvider : IBlockhashProvider
{
    public Hash256? GetBlockhash(BlockHeader currentBlock, ulong number, IReleaseSpec spec) => null;

    public Task Prefetch(BlockHeader currentBlock, CancellationToken token) => Task.CompletedTask;
}
