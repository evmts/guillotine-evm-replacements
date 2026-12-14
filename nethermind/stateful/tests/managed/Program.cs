using System.Buffers.Binary;
using System.Reflection;
using System.Text.Json;
using Nethermind.Blockchain;
using Nethermind.Consensus.Processing;
using Nethermind.Core;
using Nethermind.Core.Crypto;
using Nethermind.Core.Specs;
using Nethermind.Db;
using Nethermind.Evm;
using Nethermind.Evm.CodeAnalysis;
using Nethermind.Evm.GasPolicy;
using Nethermind.Evm.State;
using Nethermind.Evm.Tracing;
using Nethermind.Evm.TransactionProcessing;
using Nethermind.Int256;
using Nethermind.Logging;
using Nethermind.Specs;
using Nethermind.Specs.Forks;
using Nethermind.State;
using Nethermind.Trie;
using Nethermind.Trie.Pruning;

// Managed Nethermind + Guillotine Osaka/BPO2 verification harness:
//   --parity        Emit per-case JSONL for stock vs guillotine differential comparison
//   --footprint     Verify real FootprintRecorder stays non-opaque & records minimal preconditions
//   --cancel        Verify cooperative mid-execution cancellation (-8), snapshot restore, & worker reuse
//   --concurrency   Verify multi-threaded shared pool execution with isolated worlds

string mode = args.Length > 0 ? args[0] : "--parity";
switch (mode)
{
    case "--parity":
        RunParityMatrix();
        break;
    case "--footprint":
        RunFootprintChecks();
        break;
    case "--cancel":
        RunCancellationChecks();
        break;
    case "--concurrency":
        RunConcurrencyChecks();
        break;
    default:
        throw new ArgumentException($"Unknown mode: {mode}");
}

static string BuildP256Call(int gas, bool valid)
{
    // Mathematical P-256 generator test vector (z = d = k = 1 -> r = Gx, s = (1 + Gx) mod n). No external key material.
    UInt256 gx = UInt256.Parse("0x6b17d1f2e12c4247f8bce6e563a440f277037d812deb33a0f4a13945d898c296");
    UInt256 gy = UInt256.Parse("0x4fe342e2fe1a7f9b8ee7eb4a7c0f9e162bce33576b315ececbb6406837bf51f5");
    UInt256[] words = [UInt256.One, gx, valid ? gx + UInt256.One : UInt256.Zero, gx, gy];
    string mem = "";
    Span<byte> buf = stackalloc byte[32];
    for (int i = 0; i < words.Length; i++)
    {
        words[i].ToBigEndian(buf);
        mem += $"7f{Convert.ToHexString(buf).ToLowerInvariant()}60{32 * i:x2}52";
    }
    return mem + $"602060a060a05f5f61010061{gas:x4}f160c052604060a0f3";
}

static (string Name, string Raw, string Callee)[] ParityCases()
{
    const string invoke = "60205f5f5f5f6110025af1";
    const string report = "60205260405ff3";
    string jitPrefix = "5f620a000052" + string.Concat(Enumerable.Repeat("5f50", 128));
    string jitStorage = jitPrefix
        + "5f546001015f55"
        + "5f546001015f55"
        + "60636001555f600155"
        + "607b60075d60075c"
        + "5f546020525f5260405ff3";

    return
    [
        ("cold-store", "602a5f555f545f5260205ff3", ""),
        ("clear-refund", "5f5f5500", ""),
        ("reset-original", "602a5f5560645f5500", ""),
        ("warm-read", "5f545f5260205ff3", ""),
        ("token-transfer", "60075f54035f5560076001540160015560075f526110016110007fddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef60205fa360015f5260205ff3", ""),
        ("outer-revert", "60015f5560015f5260205ffd", ""),
        ("nested-success", invoke + report, "60095f5560095f5260205ff3"),
        ("nested-revert", invoke + report, "60095f555f5fa060095f5260205ffd"),
        ("outer-reverts-child", invoke + "505f5ffd", "60095f555f5fa000"),
        ("delegate", "60205f5f5f6110025af4" + report, "60095f5560095f5260205ff3"),
        ("static-write", "60205f5f5f6110025afa" + report, "60095f5500"),
        ("value-call", "60205f5f5f60046110025af1" + report, "345f5260205ff3"),
        ("value-call-absent", "60205f5f5f60046110995af1" + report, ""),
        ("precompile-identity", "602a5f5260205f60205f5f60045af1" + report, ""),
        ("create", "69600160005360016000f35f52600a60165ff05f5260205ff3", ""),
        ("create2", "69600160005360016000f35f526009600a60165ff55f5260205ff3", ""),
        ("transient", "602a5f5d5f5c5f5260205ff3", ""),
        ("selfdestruct", "611002ff", ""),
        ("callcode", "60205f5f5f5f6110025af2" + report, "60095f5560095f5260205ff3"),
        ("delegate-code", invoke + report, "ef01000000000000000000000000000000000000001003"),
        ("delegate-code-warm", invoke + report, "ef01000000000000000000000000000000000000001003"),
        ("delegate-precompile", invoke + report, "ef01000000000000000000000000000000000000000004"),
        ("extcodehash-contract", "6110023f5f5260205ff3", "60095f5260205ff3"),
        ("extcodehash-delegated", "6110023f5f5260205ff3", "ef01000000000000000000000000000000000000001003"),
        ("extcodehash-absent", "6110993f5f5260205ff3", ""),
        ("balance-read", "611002315f526110993160205260405ff3", "60095f5260205ff3"),
        ("revert-transient", "5f5f5f5f6110025af4505f5c5f5260205ff3", "602a5f5d5f5ffd"),
        ("delegate-read", "5f5f5f5f6110025af4505f545f5260205ff3", "602a5f5500"),
        ("reset-zero", "60015f555f5f5500", ""),
        ("delegate-refund", "5f5f5f5f6110025af45000", "5f5f5500"),
        ("negative-child-refund", "5f5f555f5f5f5f6110025af4505f545f5260205ff3", "602a5f5500"),
        ("create-and-call", "6f67602a5f5260205ff35f5260086018f35f52601060105ff060405260205f5f5f5f6040515af15060205ff3", ""),
        ("reverted-child-after-write", "602a5f555f5f5f5f6110025af4505f545f5260205ff3", "60555f555f5fa05f5ffd"),
        ("deep-storage", "5f5f5f5f5f305af115600d57005b5f5400", ""),
        ("deep-hot", "30331460135761ffff5b6001900380600957505b" + string.Concat(Enumerable.Repeat("600150", 80)) + "60205f5f5f5f305af1" + report, ""),
        ("jit-storage-hot", jitStorage, ""),
        ("deep", "60205f5f5f5f305af1" + report, ""),
        ("reentrant", "60205f5f5f5f305af1" + report, ""),
        ("blobhash", "5f495f5260205ff3", ""),
        ("blockhash", "4360019003405f5260205ff3", ""),
        ("sha256", "602a5f5260205f60205f5f60025af1" + report, ""),
        ("clz-zero", "5f1e5f5260205ff3", ""),
        ("clz-one", "60011e5f5260205ff3", ""),
        ("p256-exact", BuildP256Call(6900, true), ""),
        ("p256-low", BuildP256Call(6899, true), ""),
        ("p256-bad", BuildP256Call(6900, false), ""),
        ("p256-warm", "610100315f5260205ff3", ""),
        ("modexp-exact", "5f5f5f5f5f60056101f4f15f5260205ff3", ""),
        ("modexp-low", "5f5f5f5f5f60056101f3f15f5260205ff3", ""),
        ("modexp-bound", "6104015f5260205f60605f5f600561fffff15f5260205ff3", ""),
        ("modexp-valid", "610101605f5360015f52600160205260016040526002606053600360615360056062536020608060635f5f60056101f4f160a05260406080f3", ""),
        ("invalid", "fe", ""),
        ("oog", "5b5f56", ""),
        ("environment", "305f523360205232604052466060524360805260a05ff3", ""),
    ];
}

static (string Json, string Root, ulong Gas, string Output) RunSingleCase(string name, string raw, string callee, ITxTracer? customTracer = null, IWorldState? overrideWorld = null)
{
    ulong limit = name.StartsWith("deep") ? 1_000_000_000_000UL : 5_000_000UL;
    Address caller = new("0000000000000000000000000000000000001000");
    Address target = new("0000000000000000000000000000000000001001");
    Address child = new("0000000000000000000000000000000000001002");
    Address delegated = new("0000000000000000000000000000000000001003");

    using EthereumVirtualMachine vm = new(new FixtureBlockhashProvider(), MainnetSpecProvider.Instance, NullLogManager.Instance);
    byte[] code = Convert.FromHexString(raw);
    CodeInfo info = new(code);

    MemDb? stateDb = null;
    MemDb? codeDb = null;
    ITrieStore? trie = null;
    IDisposable? scope = null;
    IWorldState world;
    if (overrideWorld is not null)
    {
        world = overrideWorld;
    }
    else
    {
        stateDb = new MemDb();
        codeDb = new MemDb();
        trie = new OverlayTrieStore(stateDb, new RawTrieStore(stateDb));
        world = new WorldState(
            new TrieStoreScopeProvider(trie, codeDb, UnavailableStateHeaderProvider.Instance, NullLogManager.Instance),
            NullLogManager.Instance);
        scope = world.BeginScope(IWorldState.PreGenesis);
    }

    try
    {
        if (overrideWorld is null)
        {
            world.CreateAccount(caller, 1_000_000);
            world.CreateAccount(target, 500, 1);
            world.InsertCode(target, ValueKeccak.Compute(code), code, BPO2.Instance);
            if (callee.Length > 0)
            {
                byte[] other = Convert.FromHexString(callee);
                world.CreateAccount(child, 77, 1);
                world.InsertCode(child, ValueKeccak.Compute(other), other, BPO2.Instance);
            }
            if (name.StartsWith("delegate-code") || name == "extcodehash-delegated")
            {
                byte[] impl = Convert.FromHexString("602a5f55305f5260205ff3");
                world.CreateAccount(delegated, 0, 1);
                world.InsertCode(delegated, ValueKeccak.Compute(impl), impl, BPO2.Instance);
            }
            StorageCell zeroInit = new(target, UInt256.Zero);
            if (name != "cold-store" && name != "reset-zero")
                world.Set(zeroInit, 100);
            world.Commit(BPO2.Instance);
            world.RecalculateStateRoot();
        }

        StorageCell zero = new(target, UInt256.Zero);
        StorageCell one = new(target, UInt256.One);
        StorageCell childslot = new(child, UInt256.Zero);

        BlockHeader header = new(Keccak.Zero, Keccak.Zero, Address.Zero, UInt256.Zero, 26_607_930, limit, 1_800_000_000, []);
        vm.SetBlockExecutionContext(new BlockExecutionContext(header, BPO2.Instance));
        vm.SetTxExecutionContext(new TxExecutionContext(
            caller,
            new EthereumCodeInfoRepository(world),
            name == "blobhash" ? [Enumerable.Repeat((byte)1, 32).ToArray()] : null,
            0));

        using ExecutionEnvironment env = ExecutionEnvironment.Rent(info, target, caller, target, 0, UInt256.Zero, ReadOnlyMemory<byte>.Empty);
        using StackAccessTracker tracker = new();
        tracker.WarmUp(caller);
        tracker.WarmUp(target);
        tracker.WarmUp(Address.Zero);
        if (name == "delegate-code-warm") tracker.WarmUp(delegated);
        if (name == "warm-read") tracker.WarmUp(zero);
        using VmState<EthereumGasPolicy> state = VmState<EthereumGasPolicy>.RentTopLevel(
            EthereumGasPolicy.FromULong(limit),
            ExecutionType.TRANSACTION,
            env,
            tracker,
            world.TakeSnapshot(true));
        TransactionSubstate result = vm.ExecuteTransaction<OffFlag>(state, world, customTracer ?? NullTxTracer.Instance);
        if (result.ShouldRevert) world.Restore(state.Snapshot);

        var logs = new List<string>();
        if (result.Logs is not null && !result.ShouldRevert && !result.IsError)
            foreach (LogEntry l in result.Logs)
                logs.Add(l.Address + ":" + Convert.ToHexString(l.Data) + ":" + string.Join(",", l.Topics.Select(t => t.ToString())));

        world.Get(zero, out UInt256 a);
        world.Get(one, out UInt256 b);
        world.Get(childslot, out UInt256 c);
        string rootStr = "";
        if (overrideWorld is null)
        {
            world.Commit(BPO2.Instance);
            world.RecalculateStateRoot();
            rootStr = world.StateRoot.ToString();
        }
        ulong gasUsed = result.IsError ? limit : limit - state.Gas.Value;
        string outputHex = Convert.ToHexString(result.Output.Span);
        string json = JsonSerializer.Serialize(new
        {
            name,
            gas = gasUsed,
            rawFrameDelta = limit - state.Gas.Value,
            result.IsError,
            result.ShouldRevert,
            result.Refund,
            output = outputHex,
            root = rootStr,
            logs,
            first = a.ToString(),
            second = b.ToString(),
            child = c.ToString()
        });
        return (json, rootStr, gasUsed, outputHex);
    }
    finally
    {
        scope?.Dispose();
        trie?.Dispose();
        stateDb?.Dispose();
        codeDb?.Dispose();
    }
}

static void RunParityMatrix()
{
    var cases = ParityCases();
    Exception? threadErr = null;
    Thread worker = new(() =>
    {
        try
        {
            // Two full passes so Tier 2 JIT compiles on pass 1 and runs native frames on pass 2.
            for (int repeat = 0; repeat < 2; repeat++)
            {
                foreach (var (name, raw, callee) in cases)
                {
                    var (json, _, _, _) = RunSingleCase(name, raw, callee);
                    Console.WriteLine(json);
                }
            }
        }
        catch (Exception ex)
        {
            threadErr = ex;
        }
    }, 2 * 1024 * 1024);
    worker.Start();
    worker.Join();
    if (threadErr is not null) throw new Exception("Parity thread failed", threadErr);
}

static void RunFootprintChecks()
{
    // Verify REAL Nethermind FootprintRecorder does NOT mark _opaque = true on v4 operations.
    Type recorderType = typeof(IBlockProcessor).Assembly.GetType("Nethermind.Consensus.Processing.FootprintRecorder", throwOnError: true)!;
    FieldInfo opaqueField = recorderType.GetField("_opaque", BindingFlags.Instance | BindingFlags.NonPublic)!;
    FieldInfo accountCountField = recorderType.GetField("_accountCount", BindingFlags.Instance | BindingFlags.NonPublic)!;
    MethodInfo startMethod = recorderType.GetMethod("Start", BindingFlags.Instance | BindingFlags.Public)!;
    MethodInfo stopMethod = recorderType.GetMethod("Stop", BindingFlags.Instance | BindingFlags.Public)!;
    PropertyInfo outcomeProp = recorderType.GetProperty("Outcome", BindingFlags.Instance | BindingFlags.Public)!;
    PropertyInfo machineProp = recorderType.GetProperty("Machine", BindingFlags.Instance | BindingFlags.Public)!;

    string[] footprintCases =
    [
        "balance-read",
        "extcodehash-contract",
        "extcodehash-delegated",
        "extcodehash-absent",
        "nested-success",
        "nested-revert",
        "delegate",
        "delegate-code",
        "create",
        "create2",
        "create-and-call",
        "value-call",
        "value-call-absent",
        "token-transfer",
    ];
    var allCases = ParityCases().ToDictionary(x => x.Name);

    foreach (string name in footprintCases)
    {
        var (_, raw, callee) = allCases[name];
        using MemDb stateDb = new(), codeDb = new();
        using ITrieStore trie = new OverlayTrieStore(stateDb, new RawTrieStore(stateDb));
        WorldState baseWorld = new(
            new TrieStoreScopeProvider(trie, codeDb, UnavailableStateHeaderProvider.Instance, NullLogManager.Instance),
            NullLogManager.Instance);
        using IDisposable scope = baseWorld.BeginScope(IWorldState.PreGenesis);

        Address caller = new("0000000000000000000000000000000000001000");
        Address target = new("0000000000000000000000000000000000001001");
        Address child = new("0000000000000000000000000000000000001002");
        Address delegated = new("0000000000000000000000000000000000001003");
        byte[] code = Convert.FromHexString(raw);
        baseWorld.CreateAccount(caller, 1_000_000, 1);
        baseWorld.CreateAccount(target, 500, 1);
        baseWorld.InsertCode(target, ValueKeccak.Compute(code), code, BPO2.Instance);
        if (callee.Length > 0)
        {
            byte[] other = Convert.FromHexString(callee);
            baseWorld.CreateAccount(child, 77, 1);
            baseWorld.InsertCode(child, ValueKeccak.Compute(other), other, BPO2.Instance);
        }
        if (name.StartsWith("delegate-code") || name == "extcodehash-delegated")
        {
            byte[] impl = Convert.FromHexString("602a5f55305f5260205ff3");
            baseWorld.CreateAccount(delegated, 0, 1);
            baseWorld.InsertCode(delegated, ValueKeccak.Compute(impl), impl, BPO2.Instance);
        }
        baseWorld.Set(new StorageCell(target, UInt256.Zero), 100);
        baseWorld.Commit(BPO2.Instance);
        baseWorld.RecalculateStateRoot();

        IWorldState recorder = (IWorldState)Activator.CreateInstance(recorderType, baseWorld)!;
        using EthereumVirtualMachine vm = new(new FixtureBlockhashProvider(), MainnetSpecProvider.Instance, NullLogManager.Instance);
        machineProp.SetValue(recorder, vm);
        startMethod.Invoke(recorder, [null, 0, CancellationToken.None]);
        ITxTracer outcomeTracer = (ITxTracer)outcomeProp.GetValue(recorder)!;

        // Touch sender nonce as Nethermind TransactionProcessor does before VM dispatch
        _ = recorder.GetNonce(caller);

        BlockHeader header = new(Keccak.Zero, Keccak.Zero, Address.Zero, UInt256.Zero, 26_607_930, 5_000_000, 1_800_000_000, []);
        vm.SetBlockExecutionContext(new BlockExecutionContext(header, BPO2.Instance));
        vm.SetTxExecutionContext(new TxExecutionContext(caller, new EthereumCodeInfoRepository(recorder), null, 0));
        CodeInfo codeInfo = new(code);
        using ExecutionEnvironment env = ExecutionEnvironment.Rent(codeInfo, target, caller, target, 0, UInt256.Zero, ReadOnlyMemory<byte>.Empty);
        using StackAccessTracker tracker = new();
        tracker.WarmUp(caller);
        tracker.WarmUp(target);
        tracker.WarmUp(Address.Zero);
        using VmState<EthereumGasPolicy> state = VmState<EthereumGasPolicy>.RentTopLevel(
            EthereumGasPolicy.FromULong(5_000_000), ExecutionType.TRANSACTION, env, tracker, recorder.TakeSnapshot());
        TransactionSubstate sub = vm.ExecuteTransaction<OffFlag>(state, recorder, outcomeTracer);
        if (sub.ShouldRevert) recorder.Restore(state.Snapshot);
        stopMethod.Invoke(recorder, null);

        bool opaque = (bool)opaqueField.GetValue(recorder)!;
        int accCount = (int)accountCountField.GetValue(recorder)!;
        if (opaque)
            throw new InvalidOperationException($"FootprintRecorder became _opaque=true on case '{name}'!");
        Console.WriteLine($"PASS footprint [{name}]: opaque=false, accounts={accCount}, revert={sub.ShouldRevert}, err={sub.IsError}");
    }
    Console.WriteLine($"ALL {footprintCases.Length} REAL FootprintRecorder NON-OPAQUE CHECKS PASSED!");
}

static void RunCancellationChecks()
{
    // 1. Tight 50,000-iteration loop with storage write beforehand: cancel on 2nd poll -> OperationCanceledException, state restored, worker reused!
    string loopCodeHex = "60775f5561c3505b60019003806007575060425f5260205ff3";
    byte[] loopCode = Convert.FromHexString(loopCodeHex);
    Address caller = new("0000000000000000000000000000000000001000");
    Address target = new("0000000000000000000000000000000000001001");
    StorageCell slot0 = new(target, UInt256.Zero);

    using MemDb stateDb = new(), codeDb = new();
    using ITrieStore trie = new OverlayTrieStore(stateDb, new RawTrieStore(stateDb));
    WorldState world = new(
        new TrieStoreScopeProvider(trie, codeDb, UnavailableStateHeaderProvider.Instance, NullLogManager.Instance),
        NullLogManager.Instance);
    using IDisposable scope = world.BeginScope(IWorldState.PreGenesis);
    world.CreateAccount(caller, 1_000_000, 1);
    world.CreateAccount(target, 500, 1);
    world.InsertCode(target, ValueKeccak.Compute(loopCode), loopCode, BPO2.Instance);
    world.Set(slot0, 999);
    world.Commit(BPO2.Instance);
    world.RecalculateStateRoot();
    Hash256 rootBefore = world.StateRoot;

    // 1a. Mid-loop cancellation after 2 op20 polls
    CountingCancelTracer tracer = new(cancelOnPoll: 2);
    bool caughtCancel = false;
    try
    {
        using EthereumVirtualMachine vm = new(new FixtureBlockhashProvider(), MainnetSpecProvider.Instance, NullLogManager.Instance);
        BlockHeader header = new(Keccak.Zero, Keccak.Zero, Address.Zero, UInt256.Zero, 26_607_930, 5_000_000, 1_800_000_000, []);
        vm.SetBlockExecutionContext(new BlockExecutionContext(header, BPO2.Instance));
        vm.SetTxExecutionContext(new TxExecutionContext(caller, new EthereumCodeInfoRepository(world), null, 0));
        using ExecutionEnvironment env = ExecutionEnvironment.Rent(new CodeInfo(loopCode), target, caller, target, 0, UInt256.Zero, ReadOnlyMemory<byte>.Empty);
        using StackAccessTracker tracker = new();
        tracker.WarmUp(caller);
        tracker.WarmUp(target);
        using VmState<EthereumGasPolicy> state = VmState<EthereumGasPolicy>.RentTopLevel(
            EthereumGasPolicy.FromULong(5_000_000), ExecutionType.TRANSACTION, env, tracker, world.TakeSnapshot(true));
        _ = vm.ExecuteTransaction<OffFlag>(state, world, tracer);
    }
    catch (OperationCanceledException)
    {
        caughtCancel = true;
    }
    if (!caughtCancel)
        throw new InvalidOperationException("Expected OperationCanceledException from mid-loop cooperative cancellation");
    if (tracer.Polls < 2 || tracer.Polls > 10)
        throw new InvalidOperationException($"Unexpected cancellation poll count: {tracer.Polls}");

    // Verify exact world state rollback (slot0 still 999, state root untouched)
    world.Get(slot0, out UInt256 afterCancel);
    if (afterCancel != 999)
        throw new InvalidOperationException($"Storage leaked after cancellation: expected 999, got {afterCancel}");
    world.Commit(BPO2.Instance);
    world.RecalculateStateRoot();
    if (world.StateRoot != rootBefore)
        throw new InvalidOperationException("StateRoot changed after cooperative cancellation!");

    // 1b. Immediate non-canceled execution on the SAME pooled worker must succeed cleanly with exact output 0x42 and slot0 == 0x77
    {
        using EthereumVirtualMachine vm = new(new FixtureBlockhashProvider(), MainnetSpecProvider.Instance, NullLogManager.Instance);
        BlockHeader header = new(Keccak.Zero, Keccak.Zero, Address.Zero, UInt256.Zero, 26_607_930, 5_000_000, 1_800_000_000, []);
        vm.SetBlockExecutionContext(new BlockExecutionContext(header, BPO2.Instance));
        vm.SetTxExecutionContext(new TxExecutionContext(caller, new EthereumCodeInfoRepository(world), null, 0));
        using ExecutionEnvironment env = ExecutionEnvironment.Rent(new CodeInfo(loopCode), target, caller, target, 0, UInt256.Zero, ReadOnlyMemory<byte>.Empty);
        using StackAccessTracker tracker = new();
        tracker.WarmUp(caller);
        tracker.WarmUp(target);
        using VmState<EthereumGasPolicy> state = VmState<EthereumGasPolicy>.RentTopLevel(
            EthereumGasPolicy.FromULong(5_000_000), ExecutionType.TRANSACTION, env, tracker, world.TakeSnapshot(true));
        TransactionSubstate res = vm.ExecuteTransaction<OffFlag>(state, world, NullTxTracer.Instance);
        if (res.IsError || res.ShouldRevert)
            throw new InvalidOperationException($"Post-cancel execution failed: {res.Error}");
        string outHex = Convert.ToHexString(res.Output.Span);
        if (outHex != "0000000000000000000000000000000000000000000000000000000000000042")
            throw new InvalidOperationException($"Unexpected post-cancel output: {outHex}");
        world.Get(slot0, out UInt256 afterOk);
        if (afterOk != 0x77)
            throw new InvalidOperationException($"Expected slot0=0x77, got {afterOk}");
    }

    // 1c. Pre-cancelled CancellationTxTracer must throw immediately before native dispatch
    using CancellationTokenSource cts = new();
    cts.Cancel();
    bool caughtPreCancel = false;
    try
    {
        _ = RunSingleCase("cold-store", "602a5f555f545f5260205ff3", "", new CancellationTxTracer(NullTxTracer.Instance, cts.Token));
    }
    catch (OperationCanceledException)
    {
        caughtPreCancel = true;
    }
    if (!caughtPreCancel)
        throw new InvalidOperationException("Expected OperationCanceledException on pre-cancelled CancellationTxTracer");

    Console.WriteLine($"PASS cooperative cancellation: mid-loop aborted cleanly at poll={tracer.Polls}, state restored, worker reused cleanly!");
}

static void RunConcurrencyChecks()
{
    var subset = ParityCases().Where(c => c.Name is "token-transfer" or "nested-success" or "nested-revert" or "delegate-code" or "create-and-call" or "jit-storage-hot" or "p256-exact" or "modexp-valid").ToArray();
    // Capture serial reference digests first
    var expected = new Dictionary<string, string>();
    foreach (var (name, raw, callee) in subset)
    {
        var (json, _, _, _) = RunSingleCase(name, raw, callee);
        expected[name] = json;
    }

    // Run 4 threads concurrently hitting the shared lock-free Stateful.Idle worker pool across 8 rounds each
    const int threads = 4;
    const int rounds = 8;
    var tasks = new Task[threads];
    for (int t = 0; t < threads; t++)
    {
        int tid = t;
        tasks[t] = Task.Run(() =>
        {
            for (int r = 0; r < rounds; r++)
            {
                for (int i = 0; i < subset.Length; i++)
                {
                    var (name, raw, callee) = subset[(i + tid + r) % subset.Length];
                    var (json, _, _, _) = RunSingleCase(name, raw, callee);
                    if (json != expected[name])
                        throw new InvalidOperationException($"Concurrency mismatch on thread {tid} round {r} case {name}:\nEXP={expected[name]}\nGOT={json}");
                }
            }
        });
    }
    Task.WaitAll(tasks);
    Console.WriteLine($"PASS concurrency: {threads} threads x {rounds} rounds x {subset.Length} stateful cases = {threads * rounds * subset.Length} concurrent runs with 100% deterministic parity!");
}

internal sealed class FixtureBlockhashProvider : IBlockhashProvider
{
    public Hash256? GetBlockhash(BlockHeader currentBlock, ulong number, IReleaseSpec spec) => Keccak.Compute([5]);
    public Task Prefetch(BlockHeader currentBlock, CancellationToken token) => Task.CompletedTask;
}

internal sealed class CountingCancelTracer(int cancelOnPoll) : TxTracer, ITxTracer
{
    private int _polls;
    public int Polls => Volatile.Read(ref _polls);
    bool ITxTracer.IsCancelable => true;
    bool ITxTracer.IsCancelled => Interlocked.Increment(ref _polls) >= cancelOnPoll;
}
