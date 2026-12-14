#pragma warning disable IDE0008, IDE0018

using System;
using System.Buffers.Binary;
using System.Collections.Generic;
using System.IO;
using System.Runtime.CompilerServices;
using System.Runtime.InteropServices;
using System.Threading;
using Nethermind.Core;
using Nethermind.Core.Crypto;
using Nethermind.Core.Specs;
using Nethermind.Evm.GasPolicy;
using Nethermind.Evm.State;
using Nethermind.Evm.Tracing;
using Nethermind.Int256;

namespace Nethermind.Evm;

internal static unsafe class Stateful
{
    private const int MaxRetainedContextBytes = 65536;
    internal const ulong FlagStatic = 1UL;
    internal const ulong FlagCreate = 2UL;
    internal const ulong FlagHostV4Ops = 4UL;
    internal const ulong FlagCancelable = 8UL;
    internal const int CancelledRc = -8;

    internal static readonly bool Enabled =
        (Environment.GetEnvironmentVariable("NM_MAINNET_ARM"), Environment.GetEnvironmentVariable("NM_FULL")) switch
        {
            ("stock", "0") => false,
            ("guillotine", "1") when Environment.GetEnvironmentVariable("GUILLOTINE_NO_KECCAK_CACHE") is null => true,
            _ => throw new InvalidOperationException("Require explicit matching mainnet mode and Keccak cache")
        };
    internal static readonly string? Path = Environment.GetEnvironmentVariable("NM_TEST_COVERAGE");
    private static readonly object Gate = new();

    [DllImport("guillotine_stateful", EntryPoint = "nm_stats_v1")]
    private static extern void ReadStats(ulong* data);

    static Stateful()
    {
        if (Enabled && Environment.GetEnvironmentVariable("NM_DIRECT_STATS") is string path)
            AppDomain.CurrentDomain.ProcessExit += (_, _) =>
            {
                ulong[] data = new ulong[24];
                fixed (ulong* ptr = data) ReadStats(ptr);
                File.WriteAllText(path, "[" + string.Join(",", data) + "]");
            };
    }

    internal sealed class HostState
    {
        public byte[] Words = new byte[4096];
        public IWorldState? World;
        public IReleaseSpec? Spec;
        public IBlockhashProvider? BlockHashProvider;
        public BlockExecutionContext Block;
        public ITxTracer? Tracer;
        public StackAccessTracker AccessTracker;
        public Address ExecutingAccount = Address.Zero;
        public ExecutionType ExecutionType;
        private readonly Address?[] _addrCache = new Address?[16];
        public byte[] Output = [];
        public Exception? Failure;
        public List<Address>? NewCreates;
        public int Stores, Creates, Logs, Loads, Balances, Destroys;

        [MethodImpl(MethodImplOptions.AggressiveInlining)]
        public void SeedAddress(Address address)
        {
            ReadOnlySpan<byte> b = address.Bytes;
            _addrCache[(b[0] ^ b[9] ^ b[19]) & 15] = address;
        }

        [MethodImpl(MethodImplOptions.AggressiveInlining)]
        public Address ResolveAddress(ReadOnlySpan<byte> bytes)
        {
            int slot = (bytes[0] ^ bytes[9] ^ bytes[19]) & 15;
            Address? cached = _addrCache[slot];
            if (cached is not null && bytes.SequenceEqual(cached.Bytes)) return cached;
            Address created = new(bytes);
            _addrCache[slot] = created;
            return created;
        }

        public byte[] AcquireWords(int requiredBytes)
        {
            byte[] buf = Words;
            if (buf.Length < requiredBytes)
            {
                int next = Math.Max(requiredBytes, buf.Length * 2);
                buf = new byte[next];
                if (next <= MaxRetainedContextBytes) Words = buf;
                return buf;
            }
            return buf;
        }

        public void ResetRefs()
        {
            World = null;
            Spec = null;
            BlockHashProvider = null;
            Block = default;
            Tracer = null;
            AccessTracker = default;
            Output = [];
            Failure = null;
            NewCreates?.Clear();
            if (Words.Length > MaxRetainedContextBytes) Words = new byte[4096];
        }
    }

    internal sealed class Worker : SafeHandle
    {
        public readonly HostState Host = new();
        private GCHandle _hostHandle;
        public nint HostUserData => GCHandle.ToIntPtr(_hostHandle);

        public Worker() : base(IntPtr.Zero, true)
        {
            _hostHandle = GCHandle.Alloc(Host);
            IntPtr native = Create();
            if (native == IntPtr.Zero)
            {
                _hostHandle.Free();
                return;
            }
            SetHandle(native);
        }

        public override bool IsInvalid => handle == IntPtr.Zero;

        protected override bool ReleaseHandle()
        {
            Destroy(handle);
            if (_hostHandle.IsAllocated) _hostHandle.Free();
            return true;
        }
    }

    // Nethermind can migrate successive frames between managed threads, and Guillotine
    // can hop deep call stacks (>= native_stack_limit) onto its large_stack_worker thread.
    // Pass the worker's GCHandle via the ABI `user` pointer instead of [ThreadStatic].
    private static readonly Worker?[] Idle = new Worker?[Environment.ProcessorCount];

    internal static Worker Rent()
    {
        Worker?[] slots = Idle;
        int len = slots.Length;
        int start = Environment.CurrentManagedThreadId % len;
        if (start < 0) start += len;
        for (int i = 0; i < len; i++)
        {
            int idx = start + i;
            if (idx >= len) idx -= len;
            if (Volatile.Read(ref slots[idx]) is not null)
            {
                Worker? value = Interlocked.Exchange(ref slots[idx], null);
                if (value is not null) return value;
            }
        }
        return new Worker();
    }

    private static void Return(Worker value)
    {
        Worker?[] slots = Idle;
        int len = slots.Length;
        int start = Environment.CurrentManagedThreadId % len;
        if (start < 0) start += len;
        for (int i = 0; i < len; i++)
        {
            int idx = start + i;
            if (idx >= len) idx -= len;
            if (Volatile.Read(ref slots[idx]) is null &&
                Interlocked.CompareExchange(ref slots[idx], value, null) is null)
            {
                return;
            }
        }
        value.Dispose();
    }

    [DllImport("guillotine_stateful", EntryPoint = "nm_new")]
    private static extern IntPtr Create();
    [DllImport("guillotine_stateful", EntryPoint = "nm_free")]
    private static extern void Destroy(IntPtr handle);

    [StructLayout(LayoutKind.Sequential)]
    internal struct Info
    {
        public ulong Gas, Left, Refund, Frames, Flags, Warms, Slots, Blobs, Calls, Hits, Jit, Native, Compiles, Attempts, Failures, Evictions;
    }

    [DllImport("guillotine_stateful", EntryPoint = "nm_execute_osaka_v4")]
    private static extern int RunV4(
        Worker handle,
        delegate* unmanaged[Cdecl]<nint, uint, byte*, byte*, byte*, nuint, nint> cb,
        nint user,
        ref Info info,
        byte* context,
        byte* code,
        nuint size,
        byte* input,
        nuint length,
        byte* codeHash);

    // Copy live values before any mutation. Never retain a byref to state.
    // Avoid TryGetAccount (which marks FootprintRecorder opaque); AccountExists preserves
    // the exact dead-vs-absent distinction while recording only AccountFields.Existence.
    internal static bool TryReadNativeAccount(IWorldState world, Address address, out UInt256 balance, out ulong nonce)
    {
        balance = world.GetBalance(address);
        nonce = world.GetNonce(address);
        if (!balance.IsZero || nonce != 0 || !world.IsDeadAccount(address)) return true;
        return world.AccountExists(address);
    }

    [UnmanagedCallersOnly(CallConvs = [typeof(CallConvCdecl)])]
    private static nint NativeHostCallback(nint user, uint op, byte* addr, byte* key, byte* data, nuint len)
    {
        if (user == 0) return -1;
        HostState? host = Unsafe.As<HostState?>(GCHandle.FromIntPtr(user).Target);
        if (host is null || host.Failure is not null) return -1;
        try
        {
            if (op == 20)
            {
                return host.Tracer!.IsCancelled ? 1 : 0;
            }
            if (op == 4)
            {
                if (!host.BlockHashProvider!.TryGetBlockhash(host.Block.Header, (ulong)len, host.Block.Spec, out var hash))
                    throw new InvalidDataException("Missing ancestor");
                hash.CopyTo(new Span<byte>(data, 32));
                return 1;
            }
            if (op == 15)
            {
                host.Output = len == 0 ? [] : new ReadOnlySpan<byte>(data, checked((int)len)).ToArray();
                return 1;
            }
            Address a = host.ResolveAddress(new ReadOnlySpan<byte>(addr, 20));
            IWorldState world = host.World!;
            switch (op)
            {
                case 16:
                {
                    ref readonly ValueHash256 codeHash = ref world.GetCodeHash(a);
                    if (codeHash == ValueKeccak.OfAnEmptyString || codeHash == default) return 0;
                    codeHash.Bytes.CopyTo(new Span<byte>(data, 32));
                    return 1;
                }
                case 17:
                {
                    ReadOnlySpan<byte> code = world.GetCode(a).Span;
                    if (data != null && (nuint)code.Length <= len && code.Length > 0)
                        code.CopyTo(new Span<byte>(data, code.Length));
                    return code.Length;
                }
                case 18:
                {
                    world.GetBalance(a).ToBigEndian(new Span<byte>(data, 32));
                    return 1;
                }
                case 19:
                    return world.IsDeadAccount(a) ? 1 : 0;
                case 21:
                {
                    if (len != 41) return -1;
                    ReadOnlySpan<byte> buf = new(data, 41);
                    byte flags = buf[0];
                    if ((flags & 0xC0) != 0) return -1;
                    bool balAdd = (flags & 0x01) != 0;
                    bool balSub = (flags & 0x02) != 0;
                    bool nonceSet = (flags & 0x04) != 0;
                    bool nonceInc = (flags & 0x08) != 0;
                    bool createIfAbsent = (flags & 0x10) != 0;
                    bool origAbsent = (flags & 0x20) != 0;
                    if ((balAdd && balSub) || (nonceSet && nonceInc)) return -1;

                    UInt256 balDelta = new(buf[1..33], true);
                    ulong nonceVal = BinaryPrimitives.ReadUInt64BigEndian(buf[33..41]);
                    if (origAbsent)
                    {
                        if (balSub || nonceInc) return -1;
                        if (!balDelta.IsZero || nonceVal != 0)
                        {
                            world.CreateAccount(a, in balDelta, nonceVal);
                            if (!balDelta.IsZero) host.Balances++;
                        }
                        return 1;
                    }
                    if (nonceInc) world.IncrementNonce(a, nonceVal, out _);
                    else if (nonceSet) world.SetNonce(a, nonceVal);
                    if (balAdd && !balDelta.IsZero)
                    {
                        host.Balances++;
                        if (createIfAbsent) world.AddToBalanceAndCreateIfNotExists(a, in balDelta, host.Spec!, out _);
                        else world.AddToBalance(a, in balDelta, host.Spec!, out _);
                    }
                    else if (balSub && !balDelta.IsZero)
                    {
                        host.Balances++;
                        world.SubtractFromBalance(a, in balDelta, host.Spec!, out _);
                    }
                    return 1;
                }
                case 22:
                {
                    if (len < 32) return -1;
                    Span<byte> buf = new(data, 32);
                    UInt256 min = new(buf, true);
                    UInt256 bal = world.GetBalance(a);
                    bool ok = bal >= min;
                    if (ok) world.NoteMinimumBalance(a, in min);
                    bal.ToBigEndian(buf);
                    return ok ? 1 : 0;
                }
                case 1:
                {
                    if (!TryReadNativeAccount(world, a, out var readBalance, out var readNonce)) return 0;
                    Span<byte> buf = new(data, 40);
                    readBalance.ToBigEndian(buf[..32]);
                    BinaryPrimitives.WriteUInt64BigEndian(buf[32..], readNonce);
                    return 1;
                }
                case 2:
                {
                    StorageCell cell = new(a, new UInt256(new ReadOnlySpan<byte>(key, 32), true));
                    world.Get(in cell, out var val);
                    host.Loads++;
                    val.ToBigEndian(new Span<byte>(data, 32));
                    return 1;
                }
                case 8:
                {
                    Span<byte> buf = new(data, checked((int)len));
                    if (buf.Length is 0 or > 6144 || buf.Length % 96 != 0) return -1;
                    while (!buf.IsEmpty)
                    {
                        StorageCell cell = new(a, new UInt256(buf[..32], true));
                        UInt256 val = new(buf[32..64], true), next = new(buf[64..96], true);
                        world.Set(in cell, in next, in val);
                        host.Stores++;
                        buf = buf[96..];
                    }
                    return 1;
                }
                case 3:
                {
                    ReadOnlySpan<byte> code = world.GetCode(a).Span;
                    if (data != null) code.CopyTo(new Span<byte>(data, checked((int)len)));
                    return code.Length;
                }
                case 5:
                    return world.TryGetAccount(a, out var record) && record.HasStorage ? 1 : 0;
                case 6:
                {
                    ReadOnlySpan<byte> buf = new(data, 40);
                    UInt256 balance = new(buf[..32], true);
                    ulong nonce = BinaryPrimitives.ReadUInt64BigEndian(buf[32..]);
                    if (!TryReadNativeAccount(world, a, out var currentBalance, out var currentNonce))
                    {
                        if (!balance.IsZero || nonce != 0) world.CreateAccount(a, balance, nonce);
                    }
                    else
                    {
                        if (currentNonce != nonce) world.SetNonce(a, nonce);
                        if (balance != currentBalance) host.Balances++;
                        if (balance > currentBalance) world.AddToBalance(a, balance - currentBalance, host.Spec!, out _);
                        if (balance < currentBalance) world.SubtractFromBalance(a, currentBalance - balance, host.Spec!, out _);
                    }
                    return 1;
                }
                case 7:
                {
                    if (host.ExecutionType.IsAnyCreate() && a == host.ExecutingAccount) return 1;
                    if (!host.AccessTracker.CreateList.Contains(a))
                    {
                        (host.NewCreates ??= []).Add(a);
                        host.AccessTracker.WasCreated(a);
                    }
                    host.Creates++;
                    if (len > 0)
                    {
                        ReadOnlySpan<byte> buf = new(data, checked((int)len));
                        world.InsertCode(a, ValueKeccak.Compute(buf), buf.ToArray(), host.Spec!);
                    }
                    return 1;
                }
                case 9:
                    host.AccessTracker.ToBeDestroyed(a);
                    host.Destroys++;
                    return 1;
                case >= 10 and <= 14:
                {
                    int topicCount = (int)(op - 10);
                    Hash256[] topics = topicCount == 0 ? [] : new Hash256[topicCount];
                    for (int i = 0; i < topics.Length; i++)
                        topics[i] = new Hash256(new ReadOnlySpan<byte>(key + 32 * i, 32));
                    byte[] logData = len == 0 ? [] : new ReadOnlySpan<byte>(data, checked((int)len)).ToArray();
                    host.AccessTracker.Logs.Add(new LogEntry(a, logData, topics));
                    host.Logs++;
                    return 1;
                }
                default:
                    throw new InvalidDataException("Unknown native host request");
            }
        }
        catch (Exception error)
        {
            host.Failure = error;
            return -1;
        }
    }

    internal static int Execute(
        Worker worker,
        byte[] words,
        IWorldState world,
        IReleaseSpec spec,
        IBlockhashProvider blockHashProvider,
        in BlockExecutionContext block,
        ITxTracer tracer,
        StackAccessTracker tracker,
        Address executingAccount,
        ExecutionType executionType,
        ref Info info,
        ReadOnlySpan<byte> codeSpan,
        ReadOnlySpan<byte> inputSpan,
        in ValueHash256 codeHash,
        out byte[] output,
        out Exception? failure,
        out List<Address>? newCreates,
        out int stores,
        out int creates,
        out int logs,
        out int loads,
        out int balances,
        out int destroys)
    {
        HostState host = worker.Host;
        int rc = -1;
        bool returned = false;
        try
        {
            host.World = world;
            host.Spec = spec;
            host.BlockHashProvider = blockHashProvider;
            host.Block = block;
            host.Tracer = tracer;
            host.AccessTracker = tracker;
            host.ExecutingAccount = executingAccount;
            host.ExecutionType = executionType;
            host.SeedAddress(executingAccount);
            host.Output = [];
            host.Failure = null;
            host.NewCreates?.Clear();
            host.Stores = host.Creates = host.Logs = host.Loads = host.Balances = host.Destroys = 0;

            byte* hashPtr = null;
            byte* hashBuf = stackalloc byte[32];
            if (codeHash != default)
            {
                codeHash.Bytes.CopyTo(new Span<byte>(hashBuf, 32));
                hashPtr = hashBuf;
            }
            if (!worker.IsInvalid)
            {
                fixed (byte* w = words, code = codeSpan, input = inputSpan)
                {
                    rc = RunV4(worker, &NativeHostCallback, worker.HostUserData, ref info, w, code, (nuint)codeSpan.Length, input, (nuint)inputSpan.Length, hashPtr);
                }
            }

            output = host.Output;
            failure = host.Failure;
            newCreates = host.NewCreates is { Count: > 0 } list ? [.. list] : null;
            stores = host.Stores;
            creates = host.Creates;
            logs = host.Logs;
            loads = host.Loads;
            balances = host.Balances;
            destroys = host.Destroys;
            return rc;
        }
        finally
        {
            host.ResetRefs();
            if (rc >= 0 || rc == CancelledRc)
            {
                Return(worker);
                returned = true;
            }
            if (!returned) worker.Dispose();
        }
    }

    public static void Log(string row)
    {
        if (Path is not null) lock (Gate) File.AppendAllText(Path, row + "\n");
    }
}

public unsafe partial class VirtualMachine<TGasPolicy>
{
    private CallResult RunNativeOsaka(bool tracing)
    {
        VmState<TGasPolicy> state = VmState;
        var env = state.Env;
        bool speculative = _tracerFlags.IsCancelable;
        if (speculative && _txTracer.IsCancelled) throw new OperationCanceledException();
        if (tracing || !state.IsTopLevel || state.IsContinuation ||
            typeof(TGasPolicy) != typeof(EthereumGasPolicy) || !Spec.IsEip7702Enabled || !Spec.IsEip7623Enabled ||
            !Spec.IsEip7594Enabled || !Spec.IsEip7823Enabled || !Spec.IsEip7825Enabled ||
            !Spec.IsEip7883Enabled || !Spec.IsEip7918Enabled || !Spec.IsEip7934Enabled ||
            !Spec.IsEip7939Enabled || !Spec.IsEip7951Enabled || Spec.IsEip7928Enabled ||
            Spec.MaxBlobCount != 21 || Spec.TargetBlobCount != 14 || Spec.BlobBaseFeeUpdateFraction != 11684671 ||
            ChainId != 1 || env.CallDepth != 0)
            throw new NotSupportedException("No stock fallback in native Ethereum Osaka/BPO2 execution");
        var tracker = state.AccessTracker;
        var tx = TxExecutionContext;
        var block = BlockExecutionContext;
        var info = new Stateful.Info
        {
            Gas = TGasPolicy.GetRemainingGas(in state.Gas),
            Flags = (state.IsStatic ? Stateful.FlagStatic : 0UL) |
                    (state.ExecutionType.IsAnyCreate() ? Stateful.FlagCreate : 0UL) |
                    Stateful.FlagHostV4Ops |
                    (speculative ? Stateful.FlagCancelable : 0UL),
            Warms = (ulong)tracker.AccessedAddresses.Count,
            Slots = (ulong)tracker.AccessedStorageCells.Count,
            Blobs = (ulong)(tx.BlobVersionedHashes?.Length ?? 0)
        };
        int wordsLength = checked((int)(32 * (13 + info.Warms + 2 * info.Slots + info.Blobs)));
        IWorldState world = WorldState;
        byte[] output;
        Exception? failure;
        List<Address>? newCreates = null;
        int stores, creates, logs, loads, balances, destroys;
        int rc;
        // The native view only publishes a successful root. Restore any partial
        // host publication (including logs) if a callback, cancellation or ABI fails.
        var checkpoint = world.TakeSnapshot();
        tracker.TakeSnapshot();
        try
        {
            Stateful.Worker worker = Stateful.Rent();
            byte[] words;
            try
            {
                words = worker.Host.AcquireWords(wordsLength);
                static void Put(byte[] dst, int i, ReadOnlySpan<byte> b)
                {
                    Span<byte> slot = dst.AsSpan(i * 32, 32);
                    int pad = 32 - b.Length;
                    if (pad > 0) slot[..pad].Clear();
                    b.CopyTo(slot[pad..]);
                }
                static void Num(byte[] dst, int i, UInt256 value) => value.ToBigEndian(dst.AsSpan(i * 32, 32));
                Num(words, 0, ChainId); Num(words, 1, block.Number); Num(words, 2, block.Header.Timestamp); Num(words, 3, block.GasLimit);
                Put(words, 4, block.Coinbase.Bytes); Put(words, 5, block.PrevRandao.Bytes); Num(words, 6, block.Header.BaseFeePerGas);
                Put(words, 7, block.BlobBaseFee.Bytes); Num(words, 8, tx.GasPrice); Put(words, 9, tx.Origin.Bytes);
                Put(words, 10, env.ExecutingAccount.Bytes); Put(words, 11, env.Caller.Bytes); Num(words, 12, env.Value);
                int pos = 13;
                if (tx.BlobVersionedHashes is { } blobs) foreach (var hash in blobs) Put(words, pos++, hash ?? throw new InvalidDataException());
                foreach (var a in tracker.AccessedAddresses) Put(words, pos++, a.Value.Bytes);
                foreach (var cell in tracker.AccessedStorageCells) { Put(words, pos++, cell.Address.Bytes); Num(words, pos++, cell.Index); }
            }
            catch
            {
                worker.Dispose();
                throw;
            }
            ValueHash256 topCodeHash = !state.ExecutionType.IsAnyCreate() ? env.CodeInfo.CodeHash : default;
            rc = Stateful.Execute(
                worker,
                words,
                world,
                Spec,
                BlockHashProvider,
                in block,
                _txTracer,
                tracker,
                env.ExecutingAccount,
                state.ExecutionType,
                ref info,
                env.CodeInfo.CodeSpan,
                env.InputData.Span,
                in topCodeHash,
                out output,
                out failure,
                out newCreates,
                out stores,
                out creates,
                out logs,
                out loads,
                out balances,
                out destroys);
            if (rc == Stateful.CancelledRc || (speculative && _txTracer.IsCancelled))
                throw new OperationCanceledException();
            if (failure is not null || rc < 0 || info.Frames == 0 || info.Left > info.Gas ||
                info.Refund > long.MaxValue || !TGasPolicy.TryConsume(ref state.Gas, info.Gas - info.Left))
                throw new InvalidDataException($"Native Osaka failure {rc}", failure);
        }
        catch
        {
            world.Restore(checkpoint);
            tracker.Restore();
            if (newCreates is not null)
                foreach (Address created in newCreates) tracker.CreateList.Remove(created);
            throw;
        }
        var status = (EvmExceptionType)rc;
        BlockContextReads |= (BlockContextReads)((info.Flags >> 32) & 0x1F);
        state.Refund += checked((long)info.Refund);
        if (Stateful.Path is not null)
        {
            string halt = status == EvmExceptionType.OutOfGas ? "out_of_gas" : status.ToString();
            string system = env.Caller == Address.SystemUser ? "true" : "false";
            Stateful.Log($$"""{"height":{{block.Number}},"tracer":"{{_txTracer.GetType().Name}}","speculative":{{(_tracerFlags.IsCancelable ? "true" : "false")}},"engine":"guillotine","fork":"Osaka-BPO2","gas":{{info.Gas}},"left":{{info.Left}},"status":"{{halt}}","output":"0x{{Convert.ToHexString(output)}}","workerCalls":{{info.Calls}},"codeHits":{{info.Hits}},"frames":{{info.Frames}},"jit":{{info.Jit}},"native":{{info.Native}},"compiles":{{info.Compiles}},"attempts":{{info.Attempts}},"failures":{{info.Failures}},"evictions":{{info.Evictions}},"refund":{{info.Refund}},"system":{{system}},"kind":"{{state.ExecutionType}}","address":"{{env.ExecutingAccount}}","stores":{{stores}},"creates":{{creates}},"logs":{{logs}},"loads":{{loads}},"balances":{{balances}},"destroys":{{destroys}}}""");
        }
        if (status is EvmExceptionType.None or EvmExceptionType.Revert)
            return new CallResult(output, null, status == EvmExceptionType.Revert, status);
        if (status == EvmExceptionType.OutOfGas) BlockContextReads |= BlockContextReads.OutOfGas;
        return GetFailureReturn(info.Left, status);
    }

    private ulong _auditGas;
    private int _auditFrames;
    private void RecordStock(scoped in CallResult result)
    {
        var state = VmState;
        var env = state.Env;
        string halt = result.ExceptionType == EvmExceptionType.OutOfGas ? "out_of_gas" : result.ExceptionType.ToString();
        string system = env.Caller == Address.SystemUser ? "true" : "false";
        ulong left = result.IsException ? 0 : TGasPolicy.GetRemainingGas(in state.Gas);
        string output = result.IsException ? "" : Convert.ToHexString(result.Output.Span);
        long refund = result.IsException || result.ShouldRevert ? 0 : state.Refund;
        Stateful.Log($$"""{"height":{{BlockExecutionContext.Number}},"tracer":"{{_txTracer.GetType().Name}}","speculative":{{(_tracerFlags.IsCancelable ? "true" : "false")}},"engine":"stock","gas":{{_auditGas}},"left":{{left}},"status":"{{halt}}","output":"0x{{output}}","frames":{{_auditFrames}},"refund":{{refund}},"system":{{system}},"kind":"{{state.ExecutionType}}","address":"{{env.ExecutingAccount}}"}""");
    }
}
