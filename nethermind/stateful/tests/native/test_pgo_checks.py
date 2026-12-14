"""Exercise the Linux build's ELF gates with long and interrupted tool output."""
from pathlib import Path
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[2] / "build-linux-pgo-bolt.sh"


class PgoChecks(unittest.TestCase):
    def check_gate(self, mode, marker, status, accepted):
        # Run just the shell gate. Neither LLVM nor a profile is needed.
        script = SCRIPT.read_text()
        gate = script.split('# 3. Compile PGO-instrumented', 1)[1]
        if mode == "-SW":
            gate = gate[gate.index('        sections='):gate.index('        echo "Stage 1 complete:')]
        else:
            gate = gate[gate.index('        dynamic='):gate.index('        python3 - "$work/final')]
        with tempfile.TemporaryDirectory() as tmp:
            tool = Path(tmp) / "llvm-readelf"
            tool.write_text(f"""#!/bin/bash
test "$1" = "{mode}" || exit 2
echo '{marker}'
printf '%1048576s\\n' x
exit {status}
""")
            tool.chmod(0o700)
            result = subprocess.run(
                ["bash", "-euo", "pipefail", "-c", 'LLVM_BIN=$1; work=$1;\n' + gate, "_", tmp],
                capture_output=True, text=True,
            )
            self.assertEqual(result.returncode == 0, accepted, result.stderr)

    def test_profile_sections(self):
        self.check_gate("-SW", "__llvm_prf_cnts", 0, True)
        self.check_gate("-SW", ".text", 0, False)
        self.check_gate("-SW", "__llvm_prf_cnts", 7, False)

    def test_dynamic_dependencies(self):
        self.check_gate("-d", "libc.so", 0, True)
        self.check_gate("-d", "libLLVM.so", 0, False)
        self.check_gate("-d", "libc.so", 7, False)


if __name__ == "__main__":
    unittest.main()
