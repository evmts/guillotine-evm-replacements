#!/usr/bin/env python3
"""Inject the stateful Guillotine bridge into a disposable Nethermind 2.3.0 (8b187c8c) tree."""
import argparse
from pathlib import Path


def patch_virtual_machine(root: Path) -> None:
    vm_path = root / "src/Nethermind/Nethermind.Evm/VirtualMachine.cs"
    stateful_dst = root / "src/Nethermind/Nethermind.Evm/Stateful.cs"
    stateful_src = Path(__file__).with_name("Stateful.cs")

    s = vm_path.read_text()
    if "RunNativeOsaka(" in s:
        # Refresh Stateful.cs cleanly on idempotent re-runs
        stateful_dst.write_bytes(stateful_src.read_bytes())
        return

    mark_init = "        // Initialize the internal stacks for the current call frame."
    if s.count(mark_init) != 1:
        raise RuntimeError(f"Expected 1 init marker in {vm_path}")
    s = s.replace(
        mark_init,
        """        if (Stateful.Enabled) return RunNativeOsaka(TTracingInst.IsActive);
        if (Stateful.Path is not null && !vmState.IsContinuation)
        {
            if (vmState.IsTopLevel)
            {
                _auditGas = TGasPolicy.GetRemainingGas(in vmState.Gas);
                _auditFrames = 0;
            }
            _auditFrames++;
        }
"""
        + mark_init,
        1,
    )

    mark_run = "        ReturnData = null;\n        _returnDataScratch.ResetStaged();"
    if s.count(mark_run) != 1:
        raise RuntimeError(f"Expected 1 RunByteCode marker in {vm_path}")
    s = s.replace(
        mark_run,
        '        if (Stateful.Enabled) throw new InvalidOperationException("Stock bytecode forbidden");\n'
        + mark_run,
        1,
    )

    mark_return = "                            _previousCallOutputDestination);"
    if s.count(mark_return) != 1:
        raise RuntimeError(f"Expected 1 top-level return marker in {vm_path}")
    s = s.replace(
        mark_return,
        mark_return
        + """
                        if (!Stateful.Enabled && Stateful.Path is not null && _currentState.IsTopLevel &&
                            _currentState.Env.CodeInfo.CodeLength > 0 && callResult.IsReturn)
                            RecordStock(in callResult);""",
        1,
    )

    vm_path.write_text(s)
    stateful_dst.write_bytes(stateful_src.read_bytes())


def pin_bcl_cryptography(root: Path) -> None:
    props = root / "Directory.Packages.props"
    original = props.read_text()
    if 'Include="Microsoft.Bcl.Cryptography" Version="10.0.16"' in original:
        return
    addition = """
  <PropertyGroup>
    <CentralPackageTransitivePinningEnabled>true</CentralPackageTransitivePinningEnabled>
  </PropertyGroup>
  <ItemGroup>
    <PackageVersion Include="Microsoft.Bcl.Cryptography" Version="10.0.16" />
  </ItemGroup>"""
    if original.count("<Project>") != 1:
        raise RuntimeError(f"Unexpected central package file: {props}")
    props.write_text(original.replace("<Project>", "<Project>" + addition, 1))


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("nethermind_root", type=Path, help="Path to disposable Nethermind 8b187c8c checkout")
    parser.add_argument(
        "--pin-crypto",
        action="store_true",
        help="Pin Microsoft.Bcl.Cryptography 10.0.16 in Directory.Packages.props (for online NuGet audit)",
    )
    args = parser.parse_args()
    patch_virtual_machine(args.nethermind_root)
    if args.pin_crypto:
        pin_bcl_cryptography(args.nethermind_root)
    print(f"Injected stateful Guillotine adapter into {args.nethermind_root}")


if __name__ == "__main__":
    main()
