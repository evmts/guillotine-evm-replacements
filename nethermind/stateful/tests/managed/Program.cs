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
        ("value-call-insufficient", "60205f5f5f6103e76110025af1" + report, "345f5260205ff3"),
        ("value-call-then-balance", "5f5f5f5f60046110025af150475f526110023160205260405ff3", "00"),
        ("callcode-value", "60205f5f5f60046110025af2" + report, "345f5260205ff3"),
        ("precompile-identity", "602a5f5260205f60205f5f60045af1" + report, ""),
        ("create", "69600160005360016000f35f52600a60165ff05f5260205ff3", ""),
        ("create2", "69600160005360016000f35f526009600a60165ff55f5260205ff3", ""),
        ("transient", "602a5f5d5f5c5f5260205ff3", ""),
        ("selfdestruct", "611002ff", ""),
        ("selfdestruct-absent", "611099ff", ""),
        ("selfdestruct-self", "611001ff", ""),
        ("create-selfdestruct", "63611002ff5f526004601c600af05f5260205ff3", "00"),
        ("create-selfdestruct-self", "6130ff5f526002601e600af05f5260205ff3", ""),
        ("create-selfdestruct-revert", invoke + report, "63611001ff5f526004601c600af0505f5ffd"),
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
            if (callee.Length > 0 || name == "selfdestruct")
            {
                world.CreateAccount(child, 77, 1);
                if (callee.Length > 0)
                {
                    byte[] other = Convert.FromHexString(callee);
                    world.InsertCode(child, ValueKeccak.Compute(other), other, BPO2.Instance);
                }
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
        else if (!result.IsError && result.DestroyList is not null)
        {
            foreach (Address destroyed in result.DestroyList)
            {
                world.ClearStorage(destroyed);
                world.DeleteAccount(destroyed);
            }
        }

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
                    var (json, _, gas, _) = RunSingleCase(name, raw, callee);
                    Console.WriteLine(json);
                    // Only an absent beneficiary pays the 25,000 new-account charge.
                    ulong? expectedGas = name switch
                    {
                        "selfdestruct" => 7_603UL,
                        "selfdestruct-absent" => 32_603UL,
                        _ => null
                    };
                    if (expectedGas is not null && gas != expectedGas)
                        throw new InvalidOperationException($"Parity [{name}]: expected gas {expectedGas}, got {gas}");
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
    // Verify REAL Nethermind FootprintRecorder does NOT mark _opaque = true on v4 operations,
    // records minimal stock-equivalent preconditions, and passes end-to-end TransactionFootprint.Matches/Replay handoff.
    Type recorderType = typeof(IBlockProcessor).Assembly.GetType("Nethermind.Consensus.Processing.FootprintRecorder", throwOnError: true)!;
    FieldInfo opaqueField = recorderType.GetField("_opaque", BindingFlags.Instance | BindingFlags.NonPublic)!;
    FieldInfo accountCountField = recorderType.GetField("_accountCount", BindingFlags.Instance | BindingFlags.NonPublic)!;
    FieldInfo accountsArrField = recorderType.GetField("_accounts", BindingFlags.Instance | BindingFlags.NonPublic)!;
    MethodInfo startMethod = recorderType.GetMethod("Start", BindingFlags.Instance | BindingFlags.Public)!;
    MethodInfo stopMethod = recorderType.GetMethod("Stop", BindingFlags.Instance | BindingFlags.Public)!;
    MethodInfo finishMethod = recorderType.GetMethod("Finish", BindingFlags.Instance | BindingFlags.Public)!;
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
        "value-call-insufficient",
        "value-call-then-balance",
        "callcode-value",
        "selfdestruct",
        "selfdestruct-absent",
        "selfdestruct-self",
        "create-selfdestruct",
        "create-selfdestruct-self",
        "create-selfdestruct-revert",
        "token-transfer",
    ];
    var allCases = ParityCases().ToDictionary(x => x.Name);

    static (WorldState World, IDisposable Scope, MemDb StateDb, MemDb CodeDb, ITrieStore Trie) CreateFixtureWorld(string name, string raw, string callee)
    {
        MemDb stateDb = new(), codeDb = new();
        ITrieStore trie = new OverlayTrieStore(stateDb, new RawTrieStore(stateDb));
        WorldState world = new(
            new TrieStoreScopeProvider(trie, codeDb, UnavailableStateHeaderProvider.Instance, NullLogManager.Instance),
            NullLogManager.Instance);
        IDisposable scope = world.BeginScope(IWorldState.PreGenesis);

        Address caller = new("0000000000000000000000000000000000001000");
        Address target = new("0000000000000000000000000000000000001001");
        Address child = new("0000000000000000000000000000000000001002");
        Address delegated = new("0000000000000000000000000000000000001003");
        byte[] code = Convert.FromHexString(raw);
        world.CreateAccount(caller, 1_000_000, 1);
        world.CreateAccount(target, 500, 1);
        world.InsertCode(target, ValueKeccak.Compute(code), code, BPO2.Instance);
        if (callee.Length > 0 || name is "selfdestruct" or "selfdestruct-self")
        {
            world.CreateAccount(child, 77, 1);
            if (callee.Length > 0)
            {
                byte[] other = Convert.FromHexString(callee);
                world.InsertCode(child, ValueKeccak.Compute(other), other, BPO2.Instance);
            }
        }
        if (name.StartsWith("delegate-code") || name == "extcodehash-delegated")
        {
            byte[] impl = Convert.FromHexString("602a5f55305f5260205ff3");
            world.CreateAccount(delegated, 0, 1);
            world.InsertCode(delegated, ValueKeccak.Compute(impl), impl, BPO2.Instance);
        }
        world.Set(new StorageCell(target, UInt256.Zero), 100);
        world.Commit(BPO2.Instance);
        world.RecalculateStateRoot();
        return (world, scope, stateDb, codeDb, trie);
    }

    static TransactionSubstate ExecuteFixtureOnWorld(IWorldState world, byte[] code, ITxTracer tracer, EthereumVirtualMachine vm)
    {
        Address caller = new("0000000000000000000000000000000000001000");
        Address target = new("0000000000000000000000000000000000001001");
        BlockHeader header = new(Keccak.Zero, Keccak.Zero, Address.Zero, UInt256.Zero, 26_607_930, 5_000_000, 1_800_000_000, []);
        vm.SetBlockExecutionContext(new BlockExecutionContext(header, BPO2.Instance));
        vm.SetTxExecutionContext(new TxExecutionContext(caller, new EthereumCodeInfoRepository(world), null, 0));
        CodeInfo codeInfo = new(code);
        using ExecutionEnvironment env = ExecutionEnvironment.Rent(codeInfo, target, caller, target, 0, UInt256.Zero, ReadOnlyMemory<byte>.Empty);
        using StackAccessTracker tracker = new();
        tracker.WarmUp(caller);
        tracker.WarmUp(target);
        tracker.WarmUp(Address.Zero);
        using VmState<EthereumGasPolicy> state = VmState<EthereumGasPolicy>.RentTopLevel(
            EthereumGasPolicy.FromULong(5_000_000), ExecutionType.TRANSACTION, env, tracker, world.TakeSnapshot());
        TransactionSubstate sub = vm.ExecuteTransaction<OffFlag>(state, world, tracer);
        if (sub.ShouldRevert) world.Restore(state.Snapshot);
        else if (!sub.IsError && sub.DestroyList is not null)
        {
            foreach (Address destroyed in sub.DestroyList)
            {
                world.ClearStorage(destroyed);
                world.DeleteAccount(destroyed);
            }
        }
        return sub;
    }

    foreach (string name in footprintCases)
    {
        var (_, raw, callee) = allCases[name];
        var (baseWorld, scope, stateDb, codeDb, trie) = CreateFixtureWorld(name, raw, callee);
        try
        {
            Address caller = new("0000000000000000000000000000000000001000");
            byte[] code = Convert.FromHexString(raw);

            IWorldState recorder = (IWorldState)Activator.CreateInstance(recorderType, baseWorld)!;
            using EthereumVirtualMachine vm = new(new FixtureBlockhashProvider(), MainnetSpecProvider.Instance, NullLogManager.Instance);
            machineProp.SetValue(recorder, vm);
            startMethod.Invoke(recorder, [null, 0, CancellationToken.None]);
            ITxTracer outcomeTracer = (ITxTracer)outcomeProp.GetValue(recorder)!;

            // Touch sender nonce as Nethermind TransactionProcessor does before VM dispatch
            _ = recorder.GetNonce(caller);
            _ = ExecuteFixtureOnWorld(recorder, code, outcomeTracer, vm);
            stopMethod.Invoke(recorder, null);

            bool opaque = (bool)opaqueField.GetValue(recorder)!;
            int accCount = (int)accountCountField.GetValue(recorder)!;
            if (opaque)
                throw new InvalidOperationException($"FootprintRecorder became _opaque=true on case '{name}'!");

            Array accArr = (Array)accountsArrField.GetValue(recorder)!;
            var byTail = new Dictionary<string, (string Fields, int Bvr, UInt256 MinBal)>();
            var summary = new List<string>();
            for (int i = 0; i < accCount; i++)
            {
                object entry = accArr.GetValue(i)!;
                Type et = entry.GetType();
                string tail = et.GetField("Address")!.GetValue(entry)!.ToString()![^4..];
                string fields = et.GetField("Fields")!.GetValue(entry)!.ToString()!;
                int bvr = (int)et.GetField("BalanceValueReads")!.GetValue(entry)!;
                UInt256 minBal = (UInt256)et.GetField("MinimumBalance")!.GetValue(entry)!;
                byTail[tail] = (fields, bvr, minBal);
                summary.Add($"{tail}[{fields},bvr={bvr},min={minBal}]");
            }
            summary.Sort();

            // Strict precondition checks matching stock Nethermind FootprintRecorder
            if (name is "value-call" or "value-call-absent")
            {
                if (!byTail.TryGetValue("1001", out var s1) || s1.Bvr != 0 || s1.MinBal != 4 || s1.Fields.Contains("Nonce"))
                    throw new InvalidOperationException($"[{name}] Expected 1001 bvr=0, min=4, no Nonce; got {s1}");
                string recip = name == "value-call" ? "1002" : "1099";
                if (!byTail.TryGetValue(recip, out var r1) || r1.Bvr != 0 || r1.Fields.Contains("Balance") || r1.Fields.Contains("Nonce") || r1.Fields.Contains("Existence"))
                    throw new InvalidOperationException($"[{name}] Expected {recip} without Balance/Nonce/Existence; got {r1}");
            }
            if (name == "callcode-value")
            {
                if (!byTail.TryGetValue("1001", out var s1) || s1.Bvr != 0 || s1.MinBal != 4 || s1.Fields.Contains("Nonce"))
                    throw new InvalidOperationException($"[{name}] Expected 1001 bvr=0, min=4, no Nonce; got {s1}");
            }
            if (name is "selfdestruct" or "selfdestruct-absent")
            {
                string recip = name == "selfdestruct" ? "1002" : "1099";
                if (!byTail.TryGetValue(recip, out var r1) || r1.Bvr != 0 || r1.Fields.Contains("Balance") || r1.Fields.Contains("Nonce"))
                    throw new InvalidOperationException($"[{name}] Expected {recip} without Balance/Nonce; got {r1}");
            }
            Console.WriteLine($"PASS footprint [{name}]: opaque=false, accounts={accCount} ({string.Join(" ", summary)})");
        }
        finally
        {
            scope.Dispose();
            trie.Dispose();
            stateDb.Dispose();
            codeDb.Dispose();
        }
    }

    // End-to-end TransactionFootprint.Matches + Replay handoff verification
    object RecordFootprint(string caseName)
    {
        var (_, raw, callee) = allCases[caseName];
        var (baseWorld, scope, stateDb, codeDb, trie) = CreateFixtureWorld(caseName, raw, callee);
        try
        {
            Address caller = new("0000000000000000000000000000000000001000");
            Address target = new("0000000000000000000000000000000000001001");
            byte[] code = Convert.FromHexString(raw);
            IWorldState recorder = (IWorldState)Activator.CreateInstance(recorderType, baseWorld)!;
            using EthereumVirtualMachine vm = new(new FixtureBlockhashProvider(), MainnetSpecProvider.Instance, NullLogManager.Instance);
            machineProp.SetValue(recorder, vm);
            startMethod.Invoke(recorder, [null, 0, CancellationToken.None]);
            ITxTracer outcomeTracer = (ITxTracer)outcomeProp.GetValue(recorder)!;
            _ = recorder.GetNonce(caller);
            TransactionSubstate sub = ExecuteFixtureOnWorld(recorder, code, outcomeTracer, vm);
            outcomeTracer.MarkAsSuccess(target, default, sub.Output.ToArray(), sub.Logs?.ToArray() ?? []);
            stopMethod.Invoke(recorder, null);
            Transaction tx = new() { SenderAddress = caller, To = target, Nonce = 1, GasLimit = 5_000_000 };
            object? fp = finishMethod.Invoke(recorder, [tx, TransactionResult.Ok, false]);
            if (fp is null) throw new InvalidOperationException($"FootprintRecorder.Finish returned null for '{caseName}'!");
            return fp;
        }
        finally
        {
            scope.Dispose();
            trie.Dispose();
            stateDb.Dispose();
            codeDb.Dispose();
        }
    }

    void VerifyHandoff(string caseName, string scenario, Action<WorldState> priorTxMutation, bool expectMatch)
    {
        var (_, raw, callee) = allCases[caseName];
        object fp = RecordFootprint(caseName);
        Type fpType = fp.GetType();
        MethodInfo matchesMethod = fpType.GetMethod("Matches", BindingFlags.Instance | BindingFlags.Public)!;
        MethodInfo replayMethod = fpType.GetMethod("Replay", BindingFlags.Instance | BindingFlags.Public)!;

        var (replayWorld, scope1, sdb1, cdb1, trie1) = CreateFixtureWorld(caseName, raw, callee);
        var (canonWorld, scope2, sdb2, cdb2, trie2) = CreateFixtureWorld(caseName, raw, callee);
        try
        {
            priorTxMutation(replayWorld);
            replayWorld.Commit(BPO2.Instance);
            replayWorld.RecalculateStateRoot();

            bool matched = (bool)matchesMethod.Invoke(fp, [replayWorld])!;
            if (matched != expectMatch)
                throw new InvalidOperationException($"Handoff [{caseName}/{scenario}]: expected Matches={expectMatch}, got {matched}!");

            if (expectMatch)
            {
                replayMethod.Invoke(fp, [replayWorld, BPO2.Instance]);
                replayWorld.Commit(BPO2.Instance);
                replayWorld.RecalculateStateRoot();

                priorTxMutation(canonWorld);
                canonWorld.Commit(BPO2.Instance);
                canonWorld.RecalculateStateRoot();
                using EthereumVirtualMachine vm = new(new FixtureBlockhashProvider(), MainnetSpecProvider.Instance, NullLogManager.Instance);
                _ = ExecuteFixtureOnWorld(canonWorld, Convert.FromHexString(raw), NullTxTracer.Instance, vm);
                canonWorld.Commit(BPO2.Instance);
                canonWorld.RecalculateStateRoot();

                if (replayWorld.StateRoot != canonWorld.StateRoot)
                    throw new InvalidOperationException($"Handoff [{caseName}/{scenario}]: Replay StateRoot {replayWorld.StateRoot} != canonical {canonWorld.StateRoot}!");
            }
            Console.WriteLine($"PASS handoff [{caseName} / {scenario}]: Matches={matched}" + (expectMatch ? " & Replay StateRoot == canonical" : " (soundly rejected)"));
        }
        finally
        {
            scope1.Dispose(); trie1.Dispose(); sdb1.Dispose(); cdb1.Dispose();
            scope2.Dispose(); trie2.Dispose(); sdb2.Dispose(); cdb2.Dispose();
        }
    }

    Address a1001 = new("0000000000000000000000000000000000001001");
    Address a1002 = new("0000000000000000000000000000000000001002");
    Address a1099 = new("0000000000000000000000000000000000001099");

    // 1. Concurrent credits to BOTH sender (+50) and recipient (+100) -> Matches=true & Replay == canonical!
    VerifyHandoff("value-call", "concurrent-sender+recipient-credits", w => { w.AddToBalance(a1001, 50, BPO2.Instance); w.AddToBalance(a1002, 100, BPO2.Instance); }, expectMatch: true);
    // 2. Sender drained below MinimumBalance (500 - 497 = 3 < 4) -> Matches=false!
    VerifyHandoff("value-call", "sender-drained-below-min", w => w.SubtractFromBalance(a1001, 497, BPO2.Instance), expectMatch: false);
    // 3. Failed value call (500 < 999) when prior tx funds sender (+600 -> 1100 >= 999) -> Matches=false!
    VerifyHandoff("value-call-insufficient", "sender-funded-above-value", w => w.AddToBalance(a1001, 600, BPO2.Instance), expectMatch: false);
    // 4. Value call followed by SELFBALANCE/BALANCE read -> prior tx credit to sender invalidates exact Balance -> Matches=false!
    VerifyHandoff("value-call-then-balance", "exact-balance-read-after-op22", w => w.AddToBalance(a1001, 50, BPO2.Instance), expectMatch: false);
    // 5. Explicit BALANCE(1002) read -> prior tx credit to 1002 invalidates -> Matches=false!
    VerifyHandoff("balance-read", "exact-balance-read", w => w.AddToBalance(a1002, 100, BPO2.Instance), expectMatch: false);
    // 6. Value call to absent 1099 -> prior tx makes 1099 alive -> Matches=false (25k new-account gas changes)!
    VerifyHandoff("value-call-absent", "absent-recipient-made-alive", w => w.CreateAccount(a1099, 10), expectMatch: false);
    // 7. EIP-6780 SELFDESTRUCT(1002): prior tx credits recipient 1002 (+100) -> Matches=true & Replay == canonical!
    VerifyHandoff("selfdestruct", "recipient-credit", w => w.AddToBalance(a1002, 100, BPO2.Instance), expectMatch: true);
    // 8. EIP-6780 SELFDESTRUCT(1002): prior tx credits sender 1001 (+10) -> Matches=false (swept amount changed)!
    VerifyHandoff("selfdestruct", "sender-credit-invalidates", w => w.AddToBalance(a1001, 10, BPO2.Instance), expectMatch: false);

    // End-to-end MempoolFootprints (BlockContextReads) handoff verification
    Type mempoolType = typeof(IBlockProcessor).Assembly.GetType("Nethermind.Consensus.Processing.MempoolFootprints", throwOnError: true)!;
    Type blockFpType = typeof(IBlockProcessor).Assembly.GetType("Nethermind.Consensus.Processing.BlockFootprints", throwOnError: true)!;
    PropertyInfo mpCoinbaseProp = mempoolType.GetProperty("Coinbase", BindingFlags.Instance | BindingFlags.Public)!;
    MethodInfo mpRecordMethod = mempoolType.GetMethod("Record", BindingFlags.Instance | BindingFlags.Public)!;
    MethodInfo mpSeedMethod = mempoolType.GetMethod("SeedWhereEmpty", BindingFlags.Instance | BindingFlags.Public)!;
    MethodInfo bfGetMethod = blockFpType.GetMethod("Get", BindingFlags.Instance | BindingFlags.Public)!;

    void VerifyMempoolHandoff(string label, string rawHex, string calleeHex, ulong blockTimestamp, ulong blockGasLimit, int expectedSeeded, int warmupRuns = 1)
    {
        Hash256 parentHash = new(Enumerable.Repeat((byte)0xAB, 32).ToArray());
        BlockHeader head = new(Keccak.Zero, Keccak.Zero, Address.Zero, UInt256.Zero, 26_607_929, 30_000_000, 1_799_999_988, []) { Hash = parentHash };
        object mempool = Activator.CreateInstance(mempoolType, head)!;
        Address predictedCoinbase = (Address)mpCoinbaseProp.GetValue(mempool)!;
        Address realCoinbase = new("000000000000000000000000000000000000c01b");
        Address caller = new("0000000000000000000000000000000000001000");
        Address target = new("0000000000000000000000000000000000001001");
        byte[] code = Convert.FromHexString(rawHex);

        BlockHeader predicted = new(parentHash, Keccak.Zero, predictedCoinbase, UInt256.Zero, 26_607_930, 30_000_000, 1_800_000_000, [])
        {
            BaseFeePerGas = 0,
            ExcessBlobGas = 0,
        };
        Transaction tx = new()
        {
            SenderAddress = caller,
            To = target,
            Nonce = 1,
            GasLimit = 5_000_000,
            Hash = new Hash256(ValueKeccak.Compute(System.Text.Encoding.UTF8.GetBytes(label)).Bytes.ToArray()),
        };

        object? recordedFp = null;
        for (int run = 0; run < warmupRuns; run++)
        {
            var (baseWorld, scope, sdb, cdb, trie) = CreateFixtureWorld(label, rawHex, calleeHex);
            try
            {
                IWorldState recorder = (IWorldState)Activator.CreateInstance(recorderType, baseWorld)!;
                using EthereumVirtualMachine vm = new(new FixtureBlockhashProvider(), MainnetSpecProvider.Instance, NullLogManager.Instance);
                machineProp.SetValue(recorder, vm);
                startMethod.Invoke(recorder, [null, 0, CancellationToken.None]);
                ITxTracer outcomeTracer = (ITxTracer)outcomeProp.GetValue(recorder)!;
                _ = recorder.GetNonce(caller);
                vm.SetBlockExecutionContext(new BlockExecutionContext(predicted, BPO2.Instance));
                vm.SetTxExecutionContext(new TxExecutionContext(caller, new EthereumCodeInfoRepository(recorder), null, 0));
                using ExecutionEnvironment env = ExecutionEnvironment.Rent(new CodeInfo(code), target, caller, target, 0, UInt256.Zero, ReadOnlyMemory<byte>.Empty);
                using StackAccessTracker tracker = new();
                tracker.WarmUp(caller);
                tracker.WarmUp(target);
                tracker.WarmUp(predictedCoinbase);
                using VmState<EthereumGasPolicy> state = VmState<EthereumGasPolicy>.RentTopLevel(
                    EthereumGasPolicy.FromULong(5_000_000), ExecutionType.TRANSACTION, env, tracker, recorder.TakeSnapshot());
                TransactionSubstate sub = vm.ExecuteTransaction<OffFlag>(state, recorder, outcomeTracer);
                if (sub.ShouldRevert) recorder.Restore(state.Snapshot);
                // Pay priority fee to predicted coinbase just like TransactionProcessor
                recorder.AddToBalanceAndCreateIfNotExists(predictedCoinbase, 1_000, BPO2.Instance);
                outcomeTracer.MarkAsSuccess(target, default, sub.Output.ToArray(), sub.Logs?.ToArray() ?? []);
                stopMethod.Invoke(recorder, null);
                recordedFp = finishMethod.Invoke(recorder, [tx, TransactionResult.Ok, false]);
                if (recordedFp is null)
                    throw new InvalidOperationException($"Mempool [{label}]: Finish returned null!");
            }
            finally
            {
                scope.Dispose(); trie.Dispose(); sdb.Dispose(); cdb.Dispose();
            }
        }

        mpRecordMethod.Invoke(mempool, [recordedFp!, predicted, BPO2.Instance]);
        BlockHeader actualHeader = new(parentHash, Keccak.Zero, realCoinbase, UInt256.Zero, 26_607_930, blockGasLimit, blockTimestamp, [])
        {
            BaseFeePerGas = 0,
            ExcessBlobGas = 0,
            Hash = new Hash256(Enumerable.Repeat((byte)0xCD, 32).ToArray()),
        };
        Block actualBlock = new(actualHeader, [tx], []);
        object blockFootprints = Activator.CreateInstance(blockFpType, actualBlock)!;
        int seeded = (int)mpSeedMethod.Invoke(mempool, [actualBlock, BPO2.Instance, blockFootprints, CancellationToken.None])!;
        if (seeded != expectedSeeded)
            throw new InvalidOperationException($"Mempool [{label}]: expected SeedWhereEmpty={expectedSeeded}, got {seeded}!");

        if (expectedSeeded == 1)
        {
            object seededFp = bfGetMethod.Invoke(blockFootprints, [0])
                ?? throw new InvalidOperationException($"Mempool [{label}]: BlockFootprints.Get(0) was null!");
            Type fpType = seededFp.GetType();
            MethodInfo matchesMethod = fpType.GetMethod("Matches", BindingFlags.Instance | BindingFlags.Public)!;
            MethodInfo replayMethod = fpType.GetMethod("Replay", BindingFlags.Instance | BindingFlags.Public)!;
            var (replayWorld, scope, sdb, cdb, trie) = CreateFixtureWorld(label, rawHex, calleeHex);
            try
            {
                if (!(bool)matchesMethod.Invoke(seededFp, [replayWorld])!)
                    throw new InvalidOperationException($"Mempool [{label}]: seeded footprint did not match!");
                replayMethod.Invoke(seededFp, [replayWorld, BPO2.Instance]);
                if (replayWorld.GetBalance(realCoinbase) != 1_000)
                    throw new InvalidOperationException($"Mempool [{label}]: fee was not remapped to realCoinbase!");
                if (label == "token-transfer-diff-ts")
                {
                    StorageCell slot0 = new(target, UInt256.Zero);
                    StorageCell slot1 = new(target, UInt256.One);
                    replayWorld.Get(slot0, out UInt256 replayed0);
                    replayWorld.Get(slot1, out UInt256 replayed1);
                    if (replayed0 != 93 || replayed1 != 7)
                        throw new InvalidOperationException($"Mempool [{label}]: replayed slots {replayed0}/{replayed1}, expected 93/7");
                }
            }
            finally
            {
                scope.Dispose(); trie.Dispose(); sdb.Dispose(); cdb.Dispose();
            }
        }
        Console.WriteLine($"PASS mempool [{label}]: seeded={seeded} (expected={expectedSeeded})");
    }

    // Non-context tx (token-transfer) -> seeded even when Timestamp, GasLimit, and Coinbase change!
    VerifyMempoolHandoff("token-transfer-diff-ts", allCases["token-transfer"].Raw, "", 1_800_000_012, 36_000_000, expectedSeeded: 1);
    // Value-call -> seeded even when Timestamp, GasLimit, and Coinbase change!
    VerifyMempoolHandoff("value-call-diff-ts", allCases["value-call"].Raw, allCases["value-call"].Callee, 1_800_000_012, 36_000_000, expectedSeeded: 1);
    // TIMESTAMP read -> accepted on matching timestamp, rejected on mismatched timestamp!
    VerifyMempoolHandoff("timestamp-match", "425f5260205ff3", "", 1_800_000_000, 36_000_000, expectedSeeded: 1);
    VerifyMempoolHandoff("timestamp-mismatch", "425f5260205ff3", "", 1_800_000_012, 30_000_000, expectedSeeded: 0);
    // COINBASE, PREVRANDAO, GASLIMIT mismatch -> soundly rejected!
    VerifyMempoolHandoff("coinbase-reject", "415f5260205ff3", "", 1_800_000_000, 30_000_000, expectedSeeded: 0);
    VerifyMempoolHandoff("prevrandao-reject", "445f5260205ff3", "", 1_800_000_000, 30_000_000, expectedSeeded: 0);
    VerifyMempoolHandoff("gaslimit-mismatch", "455f5260205ff3", "", 1_800_000_000, 36_000_000, expectedSeeded: 0);
    // Nested child OutOfGas caught by succeeding parent -> OutOfGas bit set -> rejected!
    VerifyMempoolHandoff("nested-oog-reject", "5f5f5f5f5f611002610100f15f5260205ff3", "5b5f56", 1_800_000_000, 30_000_000, expectedSeeded: 0);
    // Tier 2 JIT compiled contract reading TIMESTAMP (3 runs to trigger JIT compilation) -> still rejected on timestamp mismatch!
    string jitTsHex = "61ffff5b600190038060035750" + string.Concat(Enumerable.Repeat("600150", 82)) + "425f5260205ff3";
    VerifyMempoolHandoff("jit-timestamp-mismatch", jitTsHex, "", 1_800_000_012, 30_000_000, expectedSeeded: 0, warmupRuns: 3);
    VerifyMempoolHandoff("jit-timestamp-match", jitTsHex, "", 1_800_000_000, 36_000_000, expectedSeeded: 1, warmupRuns: 3);

    Console.WriteLine($"ALL {footprintCases.Length} REAL FootprintRecorder NON-OPAQUE + 8 HANDOFF + 10 MEMPOOL CHECKS PASSED!");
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
