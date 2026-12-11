using System.Runtime.InteropServices;
using Nethermind.Core;
using Nethermind.Evm;
using Nethermind.Evm.CodeAnalysis;
using Nethermind.Evm.GasPolicy;
using Nethermind.Int256;
using Nethermind.Specs.Forks;

// Only explicitly selected pure frame shapes are admitted because EVMC does
// not expose terminal stack, memory, PC, or opcode counts for arbitrary code.
#pragma warning disable NMEVM0001
internal sealed class GuillotineRunner : FrameCodeRunner<EthereumGasPolicy>, IDisposable
{
    private static readonly byte[] Loop = Convert.FromHexString("5f356104005b90600101906001900380600557505f5260205ff3");
    public static ReadOnlyMemory<byte> Code => Loop;
    public const ulong GasUsed = 38_935;
    public const int Instructions = 3 + 11 * 1024 + 6;
    private readonly NativeVm _native = new();
    private CodeInfo? _selectedCode;
    private ulong _gasUsed = GasUsed;
    private int _instructions = Instructions;

    public void SelectOfficialCode(CodeInfo code, ulong gasUsed, int instructions)
    {
        _selectedCode = code;
        _gasUsed = gasUsed;
        _instructions = instructions;
    }

    public bool IsSelected(CodeInfo code) => ReferenceEquals(code, _selectedCode);
    public int Completed { get; private set; }

    protected override unsafe EvmExceptionType Run(
        VirtualMachine<EthereumGasPolicy> vm,
        CodeInfo codeInfo,
        OpcodeBodySet bodies,
        scoped ref EvmStack stack,
        scoped ref EthereumGasPolicy gas,
        ref nint programCounter,
        ref int opCodesSincePoll,
        FrameRunFlags flags)
    {
        if (ContractVersion != 1 || flags != FrameRunFlags.None || programCounter != 0 ||
            !vm.VmState.IsTopLevel || stack.Head != 0 || vm.VmState.Memory.Size != 0 ||
            !ReferenceEquals(vm.BlockExecutionContext.Spec, Osaka.Instance) ||
            gas.Value < _gasUsed || gas.Value > long.MaxValue ||
            (_selectedCode is null ? !codeInfo.CodeSpan.SequenceEqual(Loop) : !IsSelected(codeInfo)))
        {
            return Declined;
        }

        ReadOnlySpan<byte> bytecode = _selectedCode is null ? Loop : codeInfo.CodeSpan;
        ReadOnlySpan<byte> input = vm.VmState.Env.InputData.Span;
        Span<byte> output = stackalloc byte[32];
        long left;
        fixed (byte* code = bytecode, data = input, result = output)
            left = Native.Run(_native, code, (nuint)bytecode.Length, data, (nuint)input.Length, (long)gas.Value, result);

        // The no-host EVMC call has no side effects. Declining is still safe if
        // its result fails the shape check, and the harness checks acceptance.
        if (left < 0 || gas.Value - (ulong)left != _gasUsed)
            return Declined;

        if (!vm.VmState.Memory.TrySaveWord(UInt256.Zero, output))
            return EvmExceptionType.OutOfGas;

        gas.Value = (ulong)left;
        programCounter = bytecode.Length;
        vm.AddOpCodes(_instructions);
        EvmExceptionType push = stack.PushUInt256<OffFlag>(new UInt256(32));
        if (push != EvmExceptionType.None)
            return push;
        push = stack.PushUInt256<OffFlag>(UInt256.Zero);
        if (push != EvmExceptionType.None)
            return push;

        EvmExceptionType resultState =
            EvmInstructions.InstructionReturn<EthereumGasPolicy, OffFlag>(ref stack, ref gas, vm);
        if (resultState == EvmExceptionType.Stop)
            Completed++;
        return resultState;
    }

    public void Dispose() => _native.Dispose();

    private sealed class NativeVm : SafeHandle
    {
        public NativeVm() : base(0, ownsHandle: true)
        {
            SetHandle(Native.New());
            if (IsInvalid)
                throw new InvalidOperationException("Guillotine EVMC initialization failed");
        }

        public override bool IsInvalid => handle == 0;

        protected override bool ReleaseHandle()
        {
            Native.Free(handle);
            return true;
        }
    }

    private static class Native
    {
        [DllImport("pure_evm", EntryPoint = "pure_evm_new")]
        public static extern nint New();

        [DllImport("pure_evm", EntryPoint = "pure_evm_free")]
        public static extern void Free(nint vm);

        [DllImport("pure_evm", EntryPoint = "pure_evm_run")]
        public static extern unsafe long Run(NativeVm vm, byte* code, nuint codeSize,
            byte* input, nuint inputSize, long gas, byte* output);
    }
}
