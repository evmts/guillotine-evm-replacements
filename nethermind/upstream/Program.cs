using BenchmarkDotNet.Configs;
using BenchmarkDotNet.Jobs;
using BenchmarkDotNet.Running;
using BenchmarkDotNet.Toolchains.InProcess.Emit;
using Nethermind.Evm.Benchmark;

if (args is ["--verify"])
{
    foreach (string chain in new[] { "Arithmetic", "Bitwise", "Stack" })
    {
        string? expected = null;
        foreach (string engine in new[] { "Nethermind", "Guillotine" })
        {
            OpcodeChainBenchmarks benchmark = new() { Chain = chain, Engine = engine };
            try
            {
                benchmark.Setup();
                if (expected is null)
                    expected = benchmark.ParityReceipt;
                else if (benchmark.ParityReceipt != expected)
                    throw new InvalidOperationException($"{chain} differs between engines");
            }
            finally
            {
                benchmark.Cleanup();
            }
        }
        Console.WriteLine($"Verified {chain}: {expected}");
    }
}
else
{
    var summaries = BenchmarkSwitcher.FromAssembly(typeof(Program).Assembly).Run(args);
    if (!summaries.SelectMany(item => item.Reports).Any() ||
        summaries.SelectMany(item => item.Reports).Any(report => !report.Success))
        Environment.ExitCode = 1;
}

public sealed class OfficialBenchmarkJob : ManualConfig
{
    // BenchmarkDotNet 0.15.8's generated-project validator predates .NET 11.
    public OfficialBenchmarkJob() => AddJob(Job.Default.WithToolchain(InProcessEmitToolchain.Instance));
}
