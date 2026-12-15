#!/usr/bin/env python3
"""Select supported cases and add a FrameCodeRunner to upstream's benchmark copy."""
import re
import sys
from pathlib import Path


def replace(text, old, new):
    if text.count(old) != 1:
        raise ValueError(f"Expected one upstream site for {old!r}")
    return text.replace(old, new, 1)


source, target = map(Path, sys.argv[1:])
text = source.read_text()
pattern = r'\[Params\("BalanceColdExistingPair", "[^\n]+\)\]'
text, count = re.subn(pattern, '[Params("Arithmetic", "Bitwise", "Stack")]', text)
if count != 1:
    raise ValueError("Upstream benchmark case list changed")
text = replace(text, "[Params(false, true)]", "[Params(false)]")
text = replace(text, "[MemoryDiagnoser]", "[MemoryDiagnoser]\n[Config(typeof(OfficialBenchmarkJob))]")
text = replace(text, "    [GlobalSetup]", """    private GuillotineRunner _runner;
    private int _expectedNativeFrames;
    private bool _setupComplete;
    private bool _captureParity;
    public string ParityReceipt { get; private set; }

    [Params("Nethermind", "Guillotine")]
    public string Engine { get; set; } = "Nethermind";

    [GlobalSetup]""")
text = replace(text, """        _container = new ContainerBuilder()
            .AddModule(new TestNethermindModule(Osaka.Instance))
            .Build();""", """        ContainerBuilder registration = new ContainerBuilder()
            .AddModule(new TestNethermindModule(Osaka.Instance));
        if (Engine == "Guillotine")
        {
            _runner = new GuillotineRunner();
            registration.AddSingleton<FrameCodeRunner<EthereumGasPolicy>>(_runner);
        }
        _container = registration.Build();""")
text = replace(text, "        _code = BuildCode();", """        _code = BuildCode();
        _runner?.SelectOfficialCode(_code, Chain == "Stack" ? 10_256UL : 11_536UL, ExecutedOpcodeCount);""")
text = replace(text, "        ReadOnlyMemory<byte> output = ExecuteContract();", """        _captureParity = true;
        ReadOnlyMemory<byte> output = ExecuteContract();
        _captureParity = false;""")
# Check the last warmup execution too, after any JIT transition.
text = replace(text, "        for (int i = 0; i < 100_000; i++) ExecuteContract();", """
        string firstReceipt = ParityReceipt;
        for (int i = 0; i < 99_999; i++) ExecuteContract();
        _captureParity = true;
        ExecuteContract();
        _captureParity = false;
        if (ParityReceipt != firstReceipt)
            throw new InvalidOperationException($"Warm execution differs for {Engine} {Chain}");""")
text = replace(text, "        _codePool = codePool;", "        _codePool = codePool;\n        _setupComplete = true;")
text = replace(text, "        _state.Reset();", """        if (_captureParity)
        {
            _state.RecalculateStateRoot();
            ParityReceipt = System.Text.Json.JsonSerializer.Serialize(new
            {
                gas = 10_000_000 - state.Gas.Value,
                output = Convert.ToHexString(result.Output.Span),
                opcodes = _vm.OpCodeCount,
                refund = result.Refund,
                logs = result.Logs?.Count ?? 0,
                stateRoot = _state.StateRoot.ToString(),
                balance = _state.GetBalance(Address.Zero).ToString(),
                nonce = _state.GetNonce(Address.Zero).ToString(),
            });
        }
        if (_runner?.IsSelected(code) == true) _expectedNativeFrames++;
        _state.Reset();""")
text = replace(text, "        _container?.Dispose();", """        _container?.Dispose();
        if (_runner is not null)
        {
            _runner.Dispose();
            if (_setupComplete)
            {
                if (_expectedNativeFrames < 100_001 || _runner.Completed != _expectedNativeFrames)
                    throw new InvalidOperationException($"Expected {_expectedNativeFrames} native frames, got {_runner.Completed}");
                Console.WriteLine($"Guillotine coverage {Chain}: {_runner.Completed}/{_expectedNativeFrames} selected frames");
            }
        }""")
target.write_text(text)
